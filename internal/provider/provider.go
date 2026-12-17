// Copyright © 2026 Cisco Systems Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/devicecoordination"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	"github.com/cisco/virtual-kubelet-cisco/internal/provider/maintenance"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/correlation"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/emit"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/state"
	"github.com/cisco/virtual-kubelet-cisco/internal/topology"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/virtual-kubelet/virtual-kubelet/errdefs"
	"github.com/virtual-kubelet/virtual-kubelet/log"
	"github.com/virtual-kubelet/virtual-kubelet/node/api"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	oteltrace "go.opentelemetry.io/otel/trace"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/record"
	statsv1alpha1 "k8s.io/kubelet/pkg/apis/stats/v1alpha1"
)

const defaultPodNotifierCapacity = 1024
const maxUIDInventoryPods = 1024
const podStatusNotificationSuppressedReasonUnchanged = "unchanged"
const detachedPodOperationTimeout = 30 * time.Minute
const envKubeletInternalIP = "CISCO_VK_KUBELET_INTERNAL_IP"

type queuedAppEvent struct {
	event       state.AppEvent
	correlation correlation.AsyncCorrelation
}

type rememberedUIDPod struct {
	pod      *v1.Pod
	sequence uint64
}

type AppHostingProvider struct {
	ctx             context.Context
	deviceSpec      *v1alpha1.DeviceSpec
	driver          drivers.CiscoKubernetesDeviceDriver
	podsLister      corev1listers.PodLister
	configMapLister corev1listers.ConfigMapLister
	secretLister    corev1listers.SecretLister
	serviceLister   corev1listers.ServiceLister
	nodeProvider    *AppHostingNode
	maintenance     *maintenance.Coordinator

	notifyMu        sync.Mutex
	notifyFn        func(*v1.Pod)
	notifyQueue     chan queuedAppEvent
	notifyStarted   bool
	notifyDropped   int64
	traceDevice     string
	traceCache      *correlation.Cache
	podPollInterval time.Duration

	lastNotifiedMu sync.Mutex
	lastNotified   map[types.UID]string

	deleteRecoveryMu       sync.Mutex
	deleteRecoveryInFlight map[types.UID]struct{}

	uidInventoryMu       sync.Mutex
	uidInventoryPods     map[types.NamespacedName]rememberedUIDPod
	uidInventorySequence uint64
	uidMutationOnce      sync.Once
	uidMutationGate      chan struct{}
}

// SetMaintenance connects app mutations and node scheduling to the same
// per-device barrier used by configuration and gNOI lifecycle operations.
// Configure it before starting the provider's callbacks.
func (p *AppHostingProvider) SetMaintenance(coordinator *maintenance.Coordinator) {
	p.maintenance = coordinator
	if setter, ok := p.driver.(interface {
		SetMaintenanceMutationGuard(func(context.Context) (context.Context, func(error), error))
	}); ok {
		if coordinator.GuardRecovery(p.ctx) {
			setter.SetMaintenanceMutationGuard(coordinator.AcquireWrite)
		} else {
			setter.SetMaintenanceMutationGuard(nil)
		}
	}
}

func NewAppHostingProvider(
	ctx context.Context,
	deviceSpec *v1alpha1.DeviceSpec,
	vkCfg nodeutil.ProviderConfig,
	driver drivers.CiscoKubernetesDeviceDriver,
	nodeProvider *AppHostingNode,
	eventRecorder record.EventRecorder,
) (*AppHostingProvider, error) {
	if err := common.CheckAppArtifactSupport(deviceSpec, driver); err != nil {
		return nil, err
	}
	// Wire the event recorder into the driver if it supports it.
	if eventRecorder != nil {
		type eventRecorderSetter interface {
			SetEventRecorder(record.EventRecorder)
		}
		if setter, ok := driver.(eventRecorderSetter); ok {
			setter.SetEventRecorder(eventRecorder)
		}
	}
	if setter, ok := driver.(drivers.PodResourceListerSetter); ok {
		setter.SetPodResourceListers(vkCfg.Secrets, vkCfg.ConfigMaps)
	}
	p := &AppHostingProvider{
		ctx:                    ctx,
		deviceSpec:             deviceSpec,
		driver:                 driver,
		podsLister:             vkCfg.Pods,
		configMapLister:        vkCfg.ConfigMaps,
		secretLister:           vkCfg.Secrets,
		serviceLister:          vkCfg.Services,
		nodeProvider:           nodeProvider,
		notifyQueue:            make(chan queuedAppEvent, defaultPodNotifierCapacity),
		podPollInterval:        defaultPodPollInterval,
		lastNotified:           make(map[types.UID]string),
		deleteRecoveryInFlight: make(map[types.UID]struct{}),
	}
	if setter, ok := driver.(interface {
		SetRecoveryPodCheck(corev1listers.PodLister, func(*v1.Pod) error)
	}); ok && p.podsLister != nil {
		setter.SetRecoveryPodCheck(p.podsLister, p.checkRecoveryPod)
	}
	return p, nil
}

func (p *AppHostingProvider) checkRecoveryPod(pod *v1.Pod) error {
	p.deleteRecoveryMu.Lock()
	_, deleting := p.deleteRecoveryInFlight[pod.UID]
	p.deleteRecoveryMu.Unlock()
	current, err := p.podsLister.Pods(pod.Namespace).Get(pod.Name)
	if deleting || apierrors.IsNotFound(err) || (err == nil && (current.UID != pod.UID || current.DeletionTimestamp != nil)) {
		return drivers.ErrPodTerminating
	}
	if err != nil {
		return fmt.Errorf("check live Pod before device write: %w", err)
	}
	if current.Generation != pod.Generation || recoveryMetadataChanged(pod, current) {
		return fmt.Errorf("Pod changed before device write")
	}
	// VK can resolve environment variables in its callback copy. Compare image
	// intent separately from the whole spec, including on clusters that leave
	// Pod generation unset.
	if len(current.Spec.Containers) != len(pod.Spec.Containers) {
		return fmt.Errorf("Pod containers changed before device write")
	}
	for i, container := range current.Spec.Containers {
		if stale := pod.Spec.Containers[i]; container.Name != stale.Name || container.Image != stale.Image || container.ImagePullPolicy != stale.ImagePullPolicy {
			return fmt.Errorf("Pod images changed before device write")
		}
	}
	return workloadidentity.RejectSelection(current)
}

// Only metadata that can change device inputs or lifecycle authority should
// interrupt replacement. VK may already have resolved FieldRefs in the callback
// copy, so read the selectors from the live spec.
func recoveryMetadataChanged(old, current *v1.Pod) bool {
	if slices.Contains(old.Finalizers, managedprotocol.DrainPodFinalizer) != slices.Contains(current.Finalizers, managedprotocol.DrainPodFinalizer) {
		return true
	}
	changed := func(before, after map[string]string, key string) bool {
		a, aok := before[key]
		b, bok := after[key]
		return aok != bok || a != b
	}
	for _, annotations := range []map[string]string{old.Annotations, current.Annotations} {
		for key := range annotations {
			if strings.HasPrefix(key, "cisco.io/apphost-") || strings.HasPrefix(key, "topology.cisco.vk/") || key == managedprotocol.AnnotationDrainSession {
				if changed(old.Annotations, current.Annotations, key) {
					return true
				}
			}
		}
	}
	for _, c := range current.Spec.Containers {
		for _, env := range c.Env {
			if env.ValueFrom == nil || env.ValueFrom.FieldRef == nil {
				continue
			}
			field := env.ValueFrom.FieldRef.FieldPath
			name, key, indexed := strings.Cut(field, "['")
			var before, after map[string]string
			switch name {
			case "metadata.annotations":
				before, after = old.Annotations, current.Annotations
			case "metadata.labels":
				before, after = old.Labels, current.Labels
			default:
				continue
			}
			if indexed {
				if changed(before, after, strings.TrimSuffix(key, "']")) {
					return true
				}
			} else if !maps.Equal(before, after) {
				return true
			}
		}
	}
	return false
}

// SetTraceCorrelation attaches the per-process pod/app trace correlation cache.
// CreatePod records the active VK span context by generated app ID; MDT recovery
// spans can then parent to the original admission trace while the cache entry is
// fresh.
func (p *AppHostingProvider) SetTraceCorrelation(deviceName string, cache *correlation.Cache) {
	if p == nil {
		return
	}
	p.notifyMu.Lock()
	p.traceDevice = deviceName
	p.traceCache = cache
	p.notifyMu.Unlock()
}

func (p *AppHostingProvider) GetCapacity(ctx context.Context) (v1.ResourceList, error) {
	resources, err := p.driver.GetDeviceResources(p.ctx)
	return *resources, err
}

// NotifyPods implements node.PodNotifier. Registration is intentionally cheap:
// the callback is stored and a single background consumer drains app-hosting
// state events at the callback's pace. The producer side never blocks telemetry
// goroutines; overflow is surfaced via DroppedNotifierEvents.
func (p *AppHostingProvider) NotifyPods(ctx context.Context, notify func(*v1.Pod)) {
	p.notifyMu.Lock()
	p.notifyFn = notify
	if !p.notifyStarted {
		p.notifyStarted = true
		go p.runPodNotifier(ctx)
	}
	p.notifyMu.Unlock()
}

// ObserveAppEvent receives MDT app-hosting state transitions from the telemetry
// subscriber. It is the producer half of the non-blocking PodNotifier bridge.
func (p *AppHostingProvider) ObserveAppEvent(ctx context.Context, event state.AppEvent) bool {
	if p == nil || event.AppID == "" {
		return true
	}
	queued := queuedAppEvent{
		event:       event,
		correlation: correlation.CaptureAsyncCorrelation(ctx),
	}
	select {
	case p.notifyQueue <- queued:
		return true
	default:
		p.notifyMu.Lock()
		p.notifyDropped++
		p.notifyMu.Unlock()
		return false
	}
}

// DroppedNotifierEvents returns the cumulative count of app-hosting events
// dropped before they could be queued to the PodNotifier consumer.
func (p *AppHostingProvider) DroppedNotifierEvents() int64 {
	if p == nil {
		return 0
	}
	p.notifyMu.Lock()
	defer p.notifyMu.Unlock()
	return p.notifyDropped
}

// defaultPodPollInterval matches upstream VK's syncProviderWrapper cadence
// (5s). Implementing PodNotifier disables upstream's poll fallback, so we run
// our own poll alongside the push-based MDT notifications. Without this,
// deployments without an IOSXETelemetry CR (e.g. lab CI scenarios that don't
// configure MDT) would never see pod status flip from Pending — driver state
// changes would only reach the upstream pod controller via MDT events that
// never arrive.
const defaultPodPollInterval = 5 * time.Second

// SetPodPollIntervalForTest overrides the PodNotifier poll cadence in tests.
func (p *AppHostingProvider) SetPodPollIntervalForTest(d time.Duration) {
	if p == nil {
		return
	}
	if d <= 0 {
		d = defaultPodPollInterval
	}
	p.notifyMu.Lock()
	p.podPollInterval = d
	p.notifyMu.Unlock()
}

func (p *AppHostingProvider) currentPodPollInterval() time.Duration {
	if p == nil {
		return defaultPodPollInterval
	}
	p.notifyMu.Lock()
	defer p.notifyMu.Unlock()
	if p.podPollInterval <= 0 {
		return defaultPodPollInterval
	}
	return p.podPollInterval
}

func (p *AppHostingProvider) runPodNotifier(ctx context.Context) {
	ticker := time.NewTicker(p.currentPodPollInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case queued := <-p.notifyQueue:
			p.notifyPodForAppEvent(queued.correlation.Context(ctx), queued.event)
		case <-ticker.C:
			p.pollAndNotifyAllPods(ctx)
		}
	}
}

// pollAndNotifyAllPods fetches live status for every pod the per-device VK
// pod's lister knows about and pushes each through the registered notifyFn.
// Mirrors the upstream syncProviderWrapper.syncPodStatuses path that
// PodNotifier-implementing providers opt out of.
func (p *AppHostingProvider) pollAndNotifyAllPods(ctx context.Context) {
	cb := p.currentNotifyFunc()
	if cb == nil || p.podsLister == nil || p.driver == nil {
		return
	}
	pods, err := p.podsLister.List(labels.Everything())
	if err != nil {
		log.G(ctx).WithError(err).Debug("PodNotifier poll: list pods")
		return
	}
	currentUIDs := make(map[types.UID]struct{}, len(pods))
	for _, pod := range pods {
		if pod != nil {
			currentUIDs[pod.UID] = struct{}{}
		}
	}
	p.gcLastNotified(currentUIDs)
	p.gcDeleteTracking(currentUIDs)

	for _, pod := range pods {
		if pod == nil {
			continue
		}
		if pod.DeletionTimestamp != nil {
			p.recoverDeletingPod(ctx, pod)
			continue
		}
		statusPod, err := p.statusOrReconcilePod(ctx, pod)
		if err != nil {
			log.G(ctx).WithError(err).WithFields(log.Fields{
				"pod":       pod.Name,
				"namespace": pod.Namespace,
			}).Debug("PodNotifier poll: status refresh skipped")
			continue
		}
		// A callback is not an acknowledgement: VK can reject its write or
		// overwrite it with ProviderFailed after a transient sync error. Retry
		// the authoritative phase until the informer observes it, even when
		// the device has not changed. Ignore timestamps/server bookkeeping.
		if statusPod != nil && (pod.Status.Phase != statusPod.Status.Phase ||
			pod.Status.Reason != statusPod.Status.Reason || pod.Status.Message != statusPod.Status.Message) {
			p.forgetLastNotified(pod.UID)
		}
		if p.shouldNotifyPodStatus(statusPod) {
			cb(statusPod.DeepCopy())
		}
	}
}

func (p *AppHostingProvider) recoverDeletingPod(ctx context.Context, pod *v1.Pod) {
	if p == nil || pod == nil || p.driver == nil || pod.UID == "" {
		return
	}
	if !p.beginDelete(pod) {
		return
	}

	detachedCtx := correlation.DetachedContext(ctx)
	go func(parentCtx context.Context, podCopy *v1.Pod) {
		boundedCtx, cancel := context.WithTimeout(parentCtx, detachedPodOperationTimeout)
		defer cancel()
		traceCtx, span := p.startPodSpan(boundedCtx, podCopy, "delete-recovery")
		defer span.End()
		p.rememberPodTrace(traceCtx, podCopy)
		if err := p.withDeleteMutation(traceCtx, podCopy, func(writeCtx context.Context) error {
			return p.driver.DeletePod(writeCtx, podCopy)
		}); err != nil {
			span.SetAttributes(attribute.String("cisco.vk.delete.outcome", "error"))
			span.RecordError(err)
			span.SetStatus(codes.Error, "recover deleting pod")
			p.finishDelete(podCopy)
			log.G(traceCtx).WithError(err).WithFields(log.Fields{
				"pod":       podCopy.Name,
				"namespace": podCopy.Namespace,
			}).Warn("PodNotifier poll: delete recovery failed")
			return
		}
		p.forgetUIDPod(podCopy)
		span.SetAttributes(attribute.String("cisco.vk.delete.outcome", "succeeded"))
		span.SetStatus(codes.Ok, "")
		log.G(traceCtx).WithFields(log.Fields{
			"pod":       podCopy.Name,
			"namespace": podCopy.Namespace,
		}).Info("PodNotifier poll: delete recovery completed")
		if p.nodeProvider != nil {
			p.nodeProvider.ForceStatusUpdate(traceCtx)
		}
	}(detachedCtx, pod.DeepCopy())
}

func (p *AppHostingProvider) beginDelete(pod *v1.Pod) bool {
	if p == nil || pod == nil || pod.UID == "" {
		return true
	}
	p.deleteRecoveryMu.Lock()
	defer p.deleteRecoveryMu.Unlock()
	if p.deleteRecoveryInFlight == nil {
		p.deleteRecoveryInFlight = make(map[types.UID]struct{})
	}
	if _, running := p.deleteRecoveryInFlight[pod.UID]; running {
		return false
	}
	p.deleteRecoveryInFlight[pod.UID] = struct{}{}
	return true
}

func (p *AppHostingProvider) finishDelete(pod *v1.Pod) {
	if p == nil || pod == nil || pod.UID == "" {
		return
	}
	p.deleteRecoveryMu.Lock()
	delete(p.deleteRecoveryInFlight, pod.UID)
	p.deleteRecoveryMu.Unlock()
}

func (p *AppHostingProvider) gcDeleteTracking(currentUIDs map[types.UID]struct{}) {
	if p == nil {
		return
	}
	p.deleteRecoveryMu.Lock()
	defer p.deleteRecoveryMu.Unlock()
	for uid := range p.deleteRecoveryInFlight {
		if _, ok := currentUIDs[uid]; !ok {
			delete(p.deleteRecoveryInFlight, uid)
		}
	}
}

func (p *AppHostingProvider) statusOrReconcilePod(ctx context.Context, pod *v1.Pod) (*v1.Pod, error) {
	p.rememberUIDPod(pod)
	ctx, span := p.startPodSpan(ctx, pod, "status-reconcile")
	defer span.End()
	statusPod, err := p.guardedPodStatus(ctx, pod)
	if err == nil {
		// A selection denial is authoritative NotReady, not a lifecycle state
		// from which a driver may request ordinary recovery.
		if statusPod != nil && statusPod.Status.Reason == workloadidentity.ReasonDisabled {
			return statusPod, nil
		}
		// Drivers whose status path is read-only can request recovery through
		// the same maintenance barrier as explicit Kubernetes updates.
		reconciler, ok := p.driver.(interface{ PodNeedsReconciliation(*v1.Pod) bool })
		if !ok || pod == nil || pod.DeletionTimestamp != nil || !reconciler.PodNeedsReconciliation(statusPod) {
			return statusPod, nil
		}
		reconciledPod := pod
		if updateErr := p.withMutation(ctx, func(writeCtx context.Context) error {
			current, err := p.currentPodForForwardMutation(pod)
			if err != nil {
				return err
			}
			reconciledPod = current
			return p.driver.UpdatePod(writeCtx, current)
		}); updateErr != nil {
			span.RecordError(updateErr)
			span.SetStatus(codes.Error, "reconcile pod state")
			return nil, updateErr
		}
		return p.guardedPodStatus(ctx, reconciledPod)
	}
	if pod == nil || pod.DeletionTimestamp != nil ||
		(!errdefs.IsNotFound(err) && !apierrors.IsNotFound(err)) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "get pod status")
		return nil, err
	}
	log.G(ctx).WithError(err).WithFields(log.Fields{
		"pod":       pod.Name,
		"namespace": pod.Namespace,
	}).Info("PodNotifier poll: pod missing from provider; reconciling desired state")
	reconciledPod := pod
	if deployErr := p.withMutation(ctx, func(writeCtx context.Context) error {
		current, err := p.currentPodForForwardMutation(pod)
		if err != nil {
			return err
		}
		reconciledPod = current
		return p.driver.DeployPod(writeCtx, current, p.secretNamespaceLister(current.Namespace), p.configMapNamespaceLister(current.Namespace))
	}); deployErr != nil {
		span.RecordError(deployErr)
		span.SetStatus(codes.Error, "deploy missing pod")
		return nil, deployErr
	}
	statusPod, err = p.guardedPodStatus(ctx, reconciledPod)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "get reconciled pod status")
	}
	return statusPod, err
}

func (p *AppHostingProvider) notifyPodForAppEvent(ctx context.Context, ev state.AppEvent) {
	cb := p.currentNotifyFunc()
	if cb == nil || ev.AppID == "" || p.podsLister == nil || p.driver == nil {
		return
	}
	pod := p.findPodByAppID(ctx, ev.AppID)
	if pod == nil {
		return
	}
	ctx, span := p.startPodSpan(ctx, pod, "telemetry-status")
	defer span.End()
	statusPod, err := p.guardedPodStatus(ctx, pod)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "get pod status")
		log.G(ctx).WithError(err).WithFields(log.Fields{
			"appID":     ev.AppID,
			"pod":       pod.Name,
			"namespace": pod.Namespace,
		}).Debug("PodNotifier: status refresh skipped")
		return
	}
	if p.shouldNotifyPodStatus(statusPod) {
		cb(statusPod.DeepCopy())
	}
}

func (p *AppHostingProvider) notifyPodStatusSoon(ctx context.Context, pod *v1.Pod) {
	if p == nil || pod == nil {
		return
	}
	detachedCtx := correlation.DetachedContext(ctx)
	go func(parentCtx context.Context, podCopy *v1.Pod) {
		boundedCtx, cancel := context.WithTimeout(parentCtx, detachedPodOperationTimeout)
		defer cancel()
		statusPod, err := p.statusOrReconcilePod(boundedCtx, podCopy)
		if err != nil {
			log.G(boundedCtx).WithError(err).WithFields(log.Fields{
				"pod":       podCopy.Name,
				"namespace": podCopy.Namespace,
			}).Debug("PodNotifier immediate refresh skipped")
			return
		}
		cb := p.currentNotifyFunc()
		if cb != nil && p.shouldNotifyPodStatus(statusPod) {
			cb(statusPod.DeepCopy())
		}
	}(detachedCtx, pod.DeepCopy())
}

func (p *AppHostingProvider) secretNamespaceLister(namespace string) corev1listers.SecretNamespaceLister {
	if p == nil || p.secretLister == nil {
		return nil
	}
	return p.secretLister.Secrets(namespace)
}

func (p *AppHostingProvider) configMapNamespaceLister(namespace string) corev1listers.ConfigMapNamespaceLister {
	if p == nil || p.configMapLister == nil {
		return nil
	}
	return p.configMapLister.ConfigMaps(namespace)
}

func (p *AppHostingProvider) shouldNotifyPodStatus(pod *v1.Pod) bool {
	if p == nil || pod == nil {
		return false
	}
	fingerprint := podStateFingerprint(pod)
	p.lastNotifiedMu.Lock()
	if p.lastNotified == nil {
		p.lastNotified = make(map[types.UID]string)
	}
	prev, ok := p.lastNotified[pod.UID]
	if ok && prev == fingerprint {
		p.lastNotifiedMu.Unlock()
		emit.IncPodStatusNotificationSuppressed(podStatusNotificationSuppressedReasonUnchanged)
		return false
	}
	p.lastNotified[pod.UID] = fingerprint
	p.lastNotifiedMu.Unlock()
	return true
}

func (p *AppHostingProvider) gcLastNotified(currentUIDs map[types.UID]struct{}) {
	if p == nil {
		return
	}
	p.lastNotifiedMu.Lock()
	defer p.lastNotifiedMu.Unlock()
	for uid := range p.lastNotified {
		if _, ok := currentUIDs[uid]; !ok {
			delete(p.lastNotified, uid)
		}
	}
}

func (p *AppHostingProvider) forgetLastNotified(uid types.UID) {
	if p == nil {
		return
	}
	p.lastNotifiedMu.Lock()
	delete(p.lastNotified, uid)
	p.lastNotifiedMu.Unlock()
}

func podStateFingerprint(pod *v1.Pod) string {
	if pod == nil {
		return ""
	}

	type stableContainerStatus struct {
		Name         string `json:"name"`
		ImageID      string `json:"imageID"`
		Ready        bool   `json:"ready"`
		Started      *bool  `json:"started"`
		RestartCount int32  `json:"restartCount"`
		State        string `json:"state"`
		StateReason  string `json:"stateReason"`
	}
	type stablePodCondition struct {
		Type   v1.PodConditionType `json:"type"`
		Status v1.ConditionStatus  `json:"status"`
		Reason string              `json:"reason"`
	}

	containers := make([]stableContainerStatus, 0, len(pod.Status.ContainerStatuses))
	for _, status := range pod.Status.ContainerStatuses {
		state := "None"
		reason := ""
		switch {
		case status.State.Running != nil:
			state = "Running"
		case status.State.Waiting != nil:
			state = "Waiting"
			reason = status.State.Waiting.Reason
		case status.State.Terminated != nil:
			state = "Terminated"
			reason = status.State.Terminated.Reason
		}
		var started *bool
		if status.Started != nil {
			value := *status.Started
			started = &value
		}
		containers = append(containers, stableContainerStatus{
			Name:         status.Name,
			ImageID:      status.ImageID,
			Ready:        status.Ready,
			Started:      started,
			RestartCount: status.RestartCount,
			State:        state,
			StateReason:  reason,
		})
	}
	sort.Slice(containers, func(i, j int) bool {
		return containers[i].Name < containers[j].Name
	})

	conditions := make([]stablePodCondition, 0, len(pod.Status.Conditions))
	for _, condition := range pod.Status.Conditions {
		conditions = append(conditions, stablePodCondition{
			Type:   condition.Type,
			Status: condition.Status,
			Reason: condition.Reason,
		})
	}
	sort.Slice(conditions, func(i, j int) bool {
		return conditions[i].Type < conditions[j].Type
	})

	podIPs := make([]string, 0, len(pod.Status.PodIPs))
	for _, ip := range pod.Status.PodIPs {
		podIPs = append(podIPs, ip.IP)
	}

	payload := struct {
		Labels            map[string]string       `json:"labels"`
		Annotations       map[string]string       `json:"annotations"`
		Finalizers        []string                `json:"finalizers"`
		OwnerReferences   []metav1.OwnerReference `json:"ownerReferences"`
		Phase             v1.PodPhase             `json:"phase"`
		Reason            string                  `json:"reason"`
		Message           string                  `json:"message"`
		ContainerStatuses []stableContainerStatus `json:"containerStatuses"`
		Conditions        []stablePodCondition    `json:"conditions"`
		PodIP             string                  `json:"podIP"`
		PodIPs            []string                `json:"podIPs"`
	}{
		// Upstream VK retains this entire Pod for UpdateStatus, not only its
		// status. Republish manager binding/drain metadata changes even when
		// device state is unchanged, or admission will reject its stale copy
		// forever. Exclude resourceVersion/managedFields to avoid write loops.
		Labels:            pod.Labels,
		Annotations:       pod.Annotations,
		Finalizers:        pod.Finalizers,
		OwnerReferences:   pod.OwnerReferences,
		Phase:             pod.Status.Phase,
		Reason:            pod.Status.Reason,
		Message:           pod.Status.Message,
		ContainerStatuses: containers,
		Conditions:        conditions,
		PodIP:             pod.Status.PodIP,
		PodIPs:            podIPs,
	}

	b, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (p *AppHostingProvider) currentNotifyFunc() func(*v1.Pod) {
	p.notifyMu.Lock()
	defer p.notifyMu.Unlock()
	return p.notifyFn
}

func (p *AppHostingProvider) findPodByAppID(ctx context.Context, appID string) *v1.Pod {
	_, cleanUID, ok := common.ParseCVKAppName(appID)
	if !ok || cleanUID == "" {
		return nil
	}
	pods, err := p.podsLister.List(labels.Everything())
	if err != nil {
		log.G(ctx).WithError(err).Debug("PodNotifier: list pods")
		return nil
	}
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil {
			continue
		}
		if strings.ReplaceAll(string(pod.UID), "-", "") == cleanUID {
			return pod.DeepCopy()
		}
	}
	return nil
}

func (p *AppHostingProvider) CreatePod(ctx context.Context, pod *v1.Pod) (outcome error) {
	if err := p.rejectWorkloadIdentitySelection(pod); err != nil {
		return errdefs.AsInvalidInput(err)
	}
	p.rememberUIDPod(pod)
	if err := common.CheckAppArtifactSupport(p.deviceSpec, p.driver); err != nil {
		return errdefs.AsInvalidInput(err)
	}
	ctx, span := p.startPodSpan(ctx, pod, "create")
	defer span.End()
	p.rememberPodTrace(ctx, pod)
	// Deploy the container. This MUST be idempotent
	// In future we can range over the pod.spec.containers
	writeCtx, finish, err := p.maintenance.AcquireWrite(ctx)
	if err != nil {
		return err
	}
	outcome = devicecoordination.ErrMutationIncomplete
	defer func() { finish(outcome) }()
	outcome = p.withUIDMutation(writeCtx, func(mutationCtx context.Context) error {
		current, err := p.currentPodForForwardMutation(pod)
		if err != nil {
			return err
		}
		return p.driver.DeployPod(mutationCtx, current, p.secretNamespaceLister(current.Namespace), p.configMapNamespaceLister(current.Namespace))
	})
	if outcome != nil {
		span.RecordError(outcome)
		span.SetStatus(codes.Error, "deploy pod")
		return errdefs.AsInvalidInput(outcome)
	}

	// Trigger node status update to reflect potentially changed resources
	if p.nodeProvider != nil {
		p.nodeProvider.ForceStatusUpdate(ctx)
	}
	p.notifyPodStatusSoon(ctx, pod)

	return nil
}

func (p *AppHostingProvider) rememberPodTrace(ctx context.Context, pod *v1.Pod) {
	if p == nil || pod == nil {
		return
	}
	sc := oteltrace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return
	}
	p.notifyMu.Lock()
	device := p.traceDevice
	cache := p.traceCache
	p.notifyMu.Unlock()
	if cache == nil || device == "" {
		return
	}
	lifecycleID := correlation.LifecycleIDFromContext(ctx)
	for _, appID := range common.GenerateContainerAppIDs(pod) {
		cache.Upsert(device, appID, sc, lifecycleID)
	}
}

func (p *AppHostingProvider) UpdatePod(ctx context.Context, pod *v1.Pod) error {
	if pod == nil || pod.DeletionTimestamp == nil {
		if err := p.rejectWorkloadIdentitySelection(pod); err != nil {
			return errdefs.AsInvalidInput(err)
		}
	}
	p.rememberUIDPod(pod)
	ctx, span := p.startPodSpan(ctx, pod, "update")
	defer span.End()
	p.rememberPodTrace(ctx, pod)
	// IOS-XE/XR may have limited "Update" support (e.g., changing resources requires a restart)
	mutate := func(writeCtx context.Context) error {
		current := pod
		if pod == nil || pod.DeletionTimestamp == nil {
			var err error
			current, err = p.currentPodForForwardMutation(pod)
			if err != nil {
				return err
			}
		}
		return p.driver.UpdatePod(writeCtx, current)
	}
	var err error
	if pod != nil && pod.DeletionTimestamp != nil {
		// IOS-XE UpdatePod performs deletion cleanup for terminating Pods. Route
		// that side effect through the same exact drain authorization and strict
		// post-delete inventory proof as DeletePod; recovery otherwise reopens
		// ordinary writes and could bypass the drain protocol through this path.
		err = p.withDeleteMutation(ctx, pod, mutate)
	} else {
		if err := common.CheckAppArtifactSupport(p.deviceSpec, p.driver); err != nil {
			return errdefs.AsInvalidInput(err)
		}
		err = p.withMutation(ctx, mutate)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "update pod")
		return err
	}
	if pod != nil && pod.DeletionTimestamp != nil {
		p.forgetUIDPod(pod)
	}
	p.notifyPodStatusSoon(ctx, pod)
	return nil
}

func (p *AppHostingProvider) DeletePod(ctx context.Context, pod *v1.Pod) error {
	ctx, span := p.startPodSpan(ctx, pod, "delete")
	defer span.End()
	p.rememberPodTrace(ctx, pod)
	deleteOwner := p.beginDelete(pod)
	err := p.withDeleteMutation(ctx, pod, func(writeCtx context.Context) error {
		return p.driver.DeletePod(writeCtx, pod)
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "delete pod")
	}
	if err == nil {
		p.forgetUIDPod(pod)
	}
	if deleteOwner && err != nil {
		p.finishDelete(pod)
	}
	if pod != nil {
		p.forgetLastNotified(pod.UID)
	}

	// Trigger node status update to reflect potentially freed resources
	if p.nodeProvider != nil {
		p.nodeProvider.ForceStatusUpdate(ctx)
	}

	return err
}

func (p *AppHostingProvider) withMutation(ctx context.Context, mutate func(context.Context) error) (outcome error) {
	writeCtx, finish, err := p.maintenance.AcquireWrite(ctx)
	if err != nil {
		return err
	}
	outcome = devicecoordination.ErrMutationIncomplete
	defer func() { finish(outcome) }()
	return p.withUIDMutation(writeCtx, mutate)
}

// Lock order is maintenance barrier, UID-driver mutation gate, then the driver's
// lifecycle lock. Hold the gate across the freshness check and device operation
// so a queued recovery cannot reinstall a workload after concurrent deletion.
// Other drivers retain their existing mutation behavior.
func (p *AppHostingProvider) withUIDMutation(ctx context.Context, mutate func(context.Context) error) error {
	if !p.podInventoryUsesUID() {
		return mutate(ctx)
	}
	p.uidMutationOnce.Do(func() { p.uidMutationGate = make(chan struct{}, 1) })
	select {
	case p.uidMutationGate <- struct{}{}:
		defer func() { <-p.uidMutationGate }()
		if err := ctx.Err(); err != nil {
			return err
		}
		return mutate(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *AppHostingProvider) currentPodForForwardMutation(pod *v1.Pod) (*v1.Pod, error) {
	if err := p.rejectWorkloadIdentitySelection(pod); err != nil {
		return nil, err
	}
	if !p.podInventoryUsesUID() {
		return pod, nil
	}
	if pod == nil || p.podsLister == nil {
		return nil, fmt.Errorf("UID inventory forward mutation requires a current Pod informer")
	}
	current, err := p.podsLister.Pods(pod.Namespace).Get(pod.Name)
	if err != nil {
		return nil, err
	}
	if current.UID == "" || current.UID != pod.UID || current.DeletionTimestamp != nil {
		return nil, errdefs.NotFound("Pod is no longer eligible for forward reconciliation")
	}
	if err := workloadidentity.RejectSelection(current); err != nil {
		return nil, err
	}
	p.rememberUIDPod(current)
	return current.DeepCopy(), nil
}

// withDeleteMutation preserves the ordinary mutation barrier unless the
// manager has marked this exact Pod for its identity-bound drain protocol.
// Either reserved marker selects the stricter path so partial or forged drain
// metadata fails closed instead of falling back to an ordinary delete.
func (p *AppHostingProvider) withDeleteMutation(
	ctx context.Context,
	pod *v1.Pod,
	mutate func(context.Context) error,
) (outcome error) {
	authorizationPod, disposition, err := p.maintenance.ResolveDrainDeletePod(ctx, pod)
	if err != nil {
		return err
	}
	return p.withResolvedDeleteMutation(ctx, authorizationPod, disposition, mutate)
}

func (p *AppHostingProvider) withResolvedDeleteMutation(
	ctx context.Context,
	authorizationPod *v1.Pod,
	disposition maintenance.PodDeleteDisposition,
	mutate func(context.Context) error,
) (outcome error) {
	switch disposition {
	case maintenance.PodDeleteOrdinary:
		return p.withMutation(ctx, mutate)
	case maintenance.PodDeleteReleasedCompletion:
		// Device teardown and complete inventory were already durably accepted
		// by the manager. Returning success lets upstream Virtual Kubelet perform
		// its own exact-UID, zero-grace Kubernetes deletion; do not touch the
		// device, Lease, inventory, or API objects from this acknowledgement.
		oteltrace.SpanFromContext(ctx).SetAttributes(
			attribute.String("cisco.vk.delete.disposition", "device-clean-completion"),
		)
		if authorizationPod != nil {
			log.G(ctx).WithFields(log.Fields{
				"pod": authorizationPod.Name, "namespace": authorizationPod.Namespace,
				"uid": authorizationPod.UID,
			}).Info("managed drain device-clean completion acknowledged without device mutation")
		}
		return nil
	case maintenance.PodDeleteDrainTeardown:
		// Continue through the strict device teardown path below.
	default:
		return fmt.Errorf("unknown Pod delete disposition %d", disposition)
	}
	strictInventory, ok := p.driver.(drivers.DrainPodInventoryProvider)
	if !ok {
		return fmt.Errorf("managed drain requires a driver with complete drain inventory support")
	}

	writeCtx, finish, err := p.maintenance.AcquireDrainDelete(ctx, authorizationPod)
	if err != nil {
		return err
	}
	outcome = devicecoordination.ErrMutationIncomplete
	defer func() {
		if finishErr := finish(outcome); finishErr != nil {
			outcome = errors.Join(outcome, finishErr)
		}
	}()
	if err := p.withUIDMutation(writeCtx, mutate); err != nil {
		return err
	}
	return p.maintenance.VerifyAndPublishDrainInventory(writeCtx, authorizationPod, strictInventory.ListPodsForDrain)
}

func (p *AppHostingProvider) GetPod(ctx context.Context, namespace, name string) (*v1.Pod, error) {

	log.G(p.ctx).WithFields(log.Fields{
		"name":      name,
		"namespace": namespace,
	}).Debug("Running GetPod:")

	// Fast path: fetch pod spec from informer cache (desired state)
	pod, err := p.podsLister.Pods(namespace).Get(name)
	if err == nil {
		p.rememberUIDPod(pod)
		if pod.DeletionTimestamp == nil {
			if err := workloadidentity.RejectSelection(pod); err != nil {
				return nil, err
			}
		}
		ctx, span := p.startPodSpan(ctx, pod, "get")
		defer span.End()
		devicePods, listErr := p.driver.ListPods(ctx)
		if listErr != nil {
			span.RecordError(listErr)
			span.SetStatus(codes.Error, "list device pods")
			log.G(p.ctx).WithError(listErr).WithFields(log.Fields{
				"name":      name,
				"namespace": namespace,
			}).Debug("GetPod: failed to list device pods while checking provider existence")
			if p.podInventoryUsesUID() {
				return nil, listErr
			}
			return nil, errdefs.NotFound(fmt.Sprintf("pod %s/%s not found on device", namespace, name))
		}
		for _, devicePod := range devicePods {
			if p.podInventoryUsesUID() && devicePod != nil && pod.UID != "" && devicePod.UID == pod.UID {
				statusPod, statusErr := p.guardedPodStatus(ctx, pod)
				if apierrors.IsNotFound(statusErr) {
					return nil, errdefs.AsNotFound(statusErr)
				}
				return statusPod, statusErr
			}
			if devicePod == nil || devicePod.Namespace != namespace || devicePod.Name != name {
				continue
			}
			if devicePod.UID != "" && pod.UID != "" && devicePod.UID != pod.UID {
				continue
			}
			return devicePod.DeepCopy(), nil
		}
		return nil, errdefs.NotFound(fmt.Sprintf("pod %s/%s not found on device", namespace, name))
	}

	if p.podInventoryUsesUID() && !apierrors.IsNotFound(err) {
		return nil, err
	}

	// Pod not in K8s — check if it still exists on the device.
	// This is the delete path: the upstream VK pod controller calls GetPod
	// after a pod is removed from the API server to determine whether the
	// provider still needs to clean up the app on the device (see
	// syncPodFromKubernetesHandler in podcontroller.go). Only CVK-managed
	// apps (identified by driver metadata or generated CVK IDs) are
	// discovered by ListPods; unrelated administrator apps are excluded.
	log.G(p.ctx).WithFields(log.Fields{
		"name":      name,
		"namespace": namespace,
	}).Debug("GetPod: pod not in K8s lister, checking device")

	ctx, span := p.startPodSpan(ctx, nil, "get-delete-discovery")
	defer span.End()
	span.SetAttributes(
		attribute.String("k8s.namespace.name", namespace),
		attribute.String("k8s.pod.name", name),
	)
	devicePods, listErr := p.driver.ListPods(ctx)
	if listErr != nil {
		span.RecordError(listErr)
		span.SetStatus(codes.Error, "list device pods for delete discovery")
		log.G(ctx).WithError(listErr).Warn("GetPod: failed to list pods from device")
		if p.podInventoryUsesUID() {
			return nil, listErr
		}
		return nil, errdefs.NotFound(fmt.Sprintf("pod %s/%s not found", namespace, name))
	}
	if p.podInventoryUsesUID() {
		if remembered := p.rememberedUIDPod(namespace, name); remembered != nil {
			for _, observed := range devicePods {
				if observed != nil && observed.UID == remembered.UID {
					return remembered, nil
				}
			}
			p.forgetUIDPod(remembered)
		}
		// CAF's synthetic UID names are not Kubernetes names. Without a
		// remembered identity, name equality must never authorize deletion.
		return nil, errdefs.NotFound(fmt.Sprintf("pod %s/%s not found", namespace, name))
	}
	for _, dp := range devicePods {
		if dp != nil && dp.Namespace == namespace && dp.Name == name {
			return dp, nil
		}
	}

	return nil, errdefs.NotFound(fmt.Sprintf("pod %s/%s not found on device", namespace, name))
}

func (p *AppHostingProvider) GetPodStatus(ctx context.Context, namespace, name string) (*v1.PodStatus, error) {

	log.G(p.ctx).WithFields(log.Fields{
		"name":      name,
		"namespace": namespace,
	}).Debug("Calling driver GetPodStatus:")

	// Fetch pod spec from informer cache (desired state)
	pod, err := p.podsLister.Pods(namespace).Get(name)
	if err != nil {
		if p.podInventoryUsesUID() && !apierrors.IsNotFound(err) {
			return nil, err
		}
		return nil, errdefs.NotFound(fmt.Sprintf("pod %s/%s not found: %v", namespace, name, err))
	}
	p.rememberUIDPod(pod)
	ctx, span := p.startPodSpan(ctx, pod, "status")
	defer span.End()

	// Get actual status from Cisco device
	statusPod, err := p.guardedPodStatus(ctx, pod)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "get pod status")
		if errors.Is(err, workloadidentity.ErrDisabled) || p.podInventoryUsesUID() && !apierrors.IsNotFound(err) && !errdefs.IsNotFound(err) {
			return nil, err
		}
		return nil, errdefs.AsNotFound(err)
	}

	return &statusPod.Status, nil
}

func (p *AppHostingProvider) startPodSpan(ctx context.Context, pod *v1.Pod, operation string) (context.Context, oteltrace.Span) {
	if pod != nil {
		ctx, _ = correlation.ApplyAnnotations(ctx, pod.Annotations, time.Now())
	}
	attrs := []attribute.KeyValue{attribute.String("cvk.pod.operation", operation)}
	if pod != nil {
		attrs = append(attrs,
			attribute.String("k8s.namespace.name", pod.Namespace),
			attribute.String("k8s.pod.name", pod.Name),
			attribute.String("k8s.pod.uid", string(pod.UID)),
		)
	}
	if p != nil {
		p.notifyMu.Lock()
		device := p.traceDevice
		p.notifyMu.Unlock()
		if device != "" {
			attrs = append(attrs, attribute.String("cisco.vk.device.name", device))
		}
	}
	return correlation.Start(ctx,
		otel.Tracer("cisco-virtual-kubelet/provider"),
		"cvk.pod."+operation,
		oteltrace.WithSpanKind(oteltrace.SpanKindInternal),
		oteltrace.WithAttributes(attrs...),
	)
}

func (p *AppHostingProvider) GetPods(ctx context.Context) ([]*v1.Pod, error) {
	ctx, span := p.startPodSpan(ctx, nil, "list")
	defer span.End()
	pods, err := p.driver.ListPods(ctx)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "list device pods")
		if p.podInventoryUsesUID() {
			return nil, err
		}
		return nil, errdefs.AsNotFound(err)
	}

	if p.podInventoryUsesUID() && p.podsLister != nil {
		desired, err := p.podsLister.List(labels.Everything())
		if err != nil {
			return nil, err
		}
		byUID := make(map[types.UID]*v1.Pod, len(desired))
		for _, pod := range desired {
			if pod != nil && pod.UID != "" {
				byUID[pod.UID] = pod
			}
		}
		resolved := make([]*v1.Pod, 0, len(pods))
		for _, observed := range pods {
			if observed == nil {
				continue
			}
			if pod := byUID[observed.UID]; pod != nil {
				p.rememberUIDPod(pod)
				if rejected := rejectedWorkloadIdentityPod(pod); rejected != nil {
					resolved = append(resolved, rejected)
					continue
				}
				statusPod, err := p.guardedPodStatus(ctx, pod)
				if apierrors.IsNotFound(err) || errdefs.IsNotFound(err) {
					continue // disappeared between inventory and detail reads
				}
				if err != nil {
					return nil, err
				}
				resolved = append(resolved, statusPod)
			} else {
				// Preserve unknown UIDs for VK's dangling-workload cleanup.
				resolved = append(resolved, observed.DeepCopy())
			}
		}
		return resolved, nil
	}
	filtered := pods
	copied := false
	for i, observed := range pods {
		if observed == nil {
			continue
		}
		candidate := observed
		if p.podsLister != nil {
			if current, err := p.podsLister.Pods(observed.Namespace).Get(observed.Name); err == nil &&
				(observed.UID == "" || current.UID == observed.UID) {
				candidate = current
			}
		}
		if rejected := rejectedWorkloadIdentityPod(candidate); rejected != nil {
			if !copied {
				filtered = append([]*v1.Pod(nil), pods...)
				copied = true
			}
			filtered[i] = rejected
		}
	}
	return filtered, nil
}

func (p *AppHostingProvider) podInventoryUsesUID() bool {
	inventory, ok := p.driver.(interface{ PodInventoryUsesUID() bool })
	return ok && inventory.PodInventoryUsesUID()
}

// Remember the Kubernetes identity while it is available. CAF inventory only
// contains UIDs; after a force deletion, VK asks GetPod by the original name
// before calling DeletePod. This bounded cache bridges that informer removal.
// Device inventory must still confirm the exact UID before deletion discovery.
func (p *AppHostingProvider) rememberUIDPod(pod *v1.Pod) {
	if !p.podInventoryUsesUID() || pod == nil || pod.UID == "" {
		return
	}
	key := types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}
	p.uidInventoryMu.Lock()
	defer p.uidInventoryMu.Unlock()
	currentMatches := false
	if p.podsLister != nil {
		current, err := p.podsLister.Pods(pod.Namespace).Get(pod.Name)
		if err == nil {
			if current.UID != pod.UID {
				return // a stale callback must not replace a newer Pod's identity
			}
			currentMatches = true
		}
		if err != nil && !apierrors.IsNotFound(err) {
			return
		}
	}
	if p.uidInventoryPods == nil {
		p.uidInventoryPods = make(map[types.NamespacedName]rememberedUIDPod)
	}
	if remembered, exists := p.uidInventoryPods[key]; exists && remembered.pod.UID != pod.UID && !currentMatches {
		return // an absent informer cannot authorize replacing a remembered UID
	}
	if _, exists := p.uidInventoryPods[key]; !exists && len(p.uidInventoryPods) >= maxUIDInventoryPods {
		var oldestKey types.NamespacedName
		oldestSequence := ^uint64(0)
		for candidate, remembered := range p.uidInventoryPods {
			if remembered.sequence < oldestSequence {
				oldestKey, oldestSequence = candidate, remembered.sequence
			}
		}
		delete(p.uidInventoryPods, oldestKey)
	}
	p.uidInventorySequence++
	p.uidInventoryPods[key] = rememberedUIDPod{pod: pod.DeepCopy(), sequence: p.uidInventorySequence}
}

func (p *AppHostingProvider) rememberedUIDPod(namespace, name string) *v1.Pod {
	p.uidInventoryMu.Lock()
	defer p.uidInventoryMu.Unlock()
	if remembered, ok := p.uidInventoryPods[types.NamespacedName{Namespace: namespace, Name: name}]; ok {
		return remembered.pod.DeepCopy()
	}
	return nil
}

func (p *AppHostingProvider) forgetUIDPod(pod *v1.Pod) {
	if pod == nil {
		return
	}
	key := types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}
	p.uidInventoryMu.Lock()
	defer p.uidInventoryMu.Unlock()
	if remembered, ok := p.uidInventoryPods[key]; ok && remembered.pod.UID == pod.UID {
		delete(p.uidInventoryPods, key)
	}
}

func (p *AppHostingProvider) AttachToContainer(ctx context.Context, namespace, podName, containerName string, attach api.AttachIO) error {
	return fmt.Errorf("AttachToContainer is not supported by the Cisco Virtual Kubelet")
}

// NOT YET IMPLEMENTED

// GetContainerLogs implements nodeutil.Provider.
func (p *AppHostingProvider) GetContainerLogs(ctx context.Context, namespace string, podName string, containerName string, opts api.ContainerLogOpts) (io.ReadCloser, error) {
	return nil, fmt.Errorf("GetContainerLogs is not supported by the Cisco Virtual Kubelet")
}

// GetMetricsResource implements nodeutil.Provider.
func (p *AppHostingProvider) GetMetricsResource(ctx context.Context) ([]*io_prometheus_client.MetricFamily, error) {
	return p.buildMetricsResource(ctx)
}

// GetStatsSummary implements nodeutil.Provider.
func (p *AppHostingProvider) GetStatsSummary(ctx context.Context) (*statsv1alpha1.Summary, error) {
	return p.buildStatsSummary(ctx)
}

// PortForward implements nodeutil.Provider.
func (p *AppHostingProvider) PortForward(ctx context.Context, namespace string, pod string, port int32, stream io.ReadWriteCloser) error {
	return fmt.Errorf("PortForward is not supported by the Cisco Virtual Kubelet")
}

// RunInContainer implements nodeutil.Provider.
func (p *AppHostingProvider) RunInContainer(ctx context.Context, namespace string, podName string, containerName string, cmd []string, attach api.AttachIO) error {
	return fmt.Errorf("RunInContainer is not supported by the Cisco Virtual Kubelet")
}

// AppHostingNode implements node.NodeProvider for proper heartbeat management.
// This follows the NaiveNodeProvider pattern from virtual-kubelet.
// The library's NodeController handles periodic heartbeat updates automatically.
type AppHostingNode struct {
	ctx             context.Context // long-lived app context for async operations
	nodeName        string
	deviceSpec      *v1alpha1.DeviceSpec
	driver          drivers.CiscoKubernetesDeviceDriver
	topologyMode    topology.ProjectionMode
	workerRevision  string
	statusCallback  func(*v1.Node)
	lastStatusSync  time.Time
	syncInFlight    bool
	statusSyncMutex sync.Mutex
	// Track previous condition statuses for correct LastTransitionTime handling
	prevReadyStatus            v1.ConditionStatus
	prevDiskPressureStatus     v1.ConditionStatus
	readyTransitionTime        metav1.Time
	diskPressureTransitionTime metav1.Time
	managedReadyTransitionTime metav1.Time
}

// SetManagedWorkerRevision binds the status heartbeat to the exact desired
// manager-rendered PodTemplate. Call it before the Node provider starts.
func (a *AppHostingNode) SetManagedWorkerRevision(revision string) {
	a.workerRevision = revision
}

// NewAppHostingNode creates a new AppHostingNode.
// The provided ctx should be the long-lived application context, not a request-scoped one.
func NewAppHostingNode(
	ctx context.Context,
	nodeName string,
	deviceSpec *v1alpha1.DeviceSpec,
	driver drivers.CiscoKubernetesDeviceDriver,
) *AppHostingNode {
	return NewAppHostingNodeWithTopologyMode(
		ctx,
		nodeName,
		deviceSpec,
		driver,
		topology.ProjectionModeStandaloneCompatibility,
	)
}

// NewAppHostingNodeWithTopologyMode creates a Node provider with an explicit
// topology compatibility mode. Managed workers use ProjectionModeManaged after
// the manager has taken ownership of stable Node metadata.
func NewAppHostingNodeWithTopologyMode(
	ctx context.Context,
	nodeName string,
	deviceSpec *v1alpha1.DeviceSpec,
	driver drivers.CiscoKubernetesDeviceDriver,
	mode topology.ProjectionMode,
) *AppHostingNode {
	return &AppHostingNode{
		ctx:          ctx,
		nodeName:     nodeName,
		deviceSpec:   deviceSpec,
		driver:       driver,
		topologyMode: mode,
	}
}

// Ping implements node.NodeProvider.
// Called periodically by the library's nodePingController.
// Returning nil indicates the node is healthy.
// Note: Ping reports process-level health, not device reachability.
// Device health is surfaced via NodeReady conditions in syncNodeStatus.
func (a *AppHostingNode) Ping(ctx context.Context) error {
	a.statusSyncMutex.Lock()
	defer a.statusSyncMutex.Unlock()

	// Throttle: only sync if >30s since last attempt and no sync already in-flight
	if !a.syncInFlight && time.Since(a.lastStatusSync) > 30*time.Second {
		if a.statusCallback != nil {
			a.syncInFlight = true
			go a.syncNodeStatus(a.ctx, a.statusCallback)
			a.lastStatusSync = time.Now()
		}
	}
	return nil
}

// NotifyNodeStatus implements node.NodeProvider.
// Called once at startup to allow async node status updates.
// We use this to update node info with device details and monitor operational status.
func (a *AppHostingNode) NotifyNodeStatus(ctx context.Context, cb func(*v1.Node)) {
	if a.deviceSpec == nil {
		return
	}

	a.statusSyncMutex.Lock()
	a.statusCallback = cb
	a.statusSyncMutex.Unlock()

	// Perform initial sync immediately using the long-lived app context,
	// not the NotifyNodeStatus ctx which may be short-lived.
	go a.syncNodeStatus(a.ctx, cb)
}

// ForceStatusUpdate triggers an immediate status update if a callback is registered.
// Skipped if a sync is already in-flight to avoid redundant device queries.
func (a *AppHostingNode) ForceStatusUpdate(ctx context.Context) {
	a.statusSyncMutex.Lock()
	cb := a.statusCallback
	inFlight := a.syncInFlight
	a.statusSyncMutex.Unlock()

	if cb != nil && !inFlight {
		log.G(a.ctx).Info("Forcing node status update due to pod lifecycle event")
		a.statusSyncMutex.Lock()
		a.syncInFlight = true
		a.statusSyncMutex.Unlock()
		go a.syncNodeStatus(a.ctx, cb)
	}
}

// syncNodeStatus fetches the latest device info and operational data, then calls the callback.
func (a *AppHostingNode) syncNodeStatus(ctx context.Context, cb func(*v1.Node)) {
	// Always clear syncInFlight when we're done
	defer func() {
		a.statusSyncMutex.Lock()
		a.syncInFlight = false
		a.statusSyncMutex.Unlock()
	}()

	// Record time of attempt
	a.statusSyncMutex.Lock()
	a.lastStatusSync = time.Now()
	a.statusSyncMutex.Unlock()

	deviceInfo, err := a.driver.GetDeviceInfo(ctx)
	if err != nil || deviceInfo == nil {
		log.G(ctx).Warn("Failed to get device info during node status sync")
		return // Skip update if we can't identify the device
	}

	// Fetch dynamic operational data (IOx status, resources)
	operData, err := a.driver.GetGlobalOperationalData(ctx)
	if err != nil {
		log.G(ctx).WithError(err).Warn("Failed to get operational data during node status sync")
		// We continue with basic device info, but conditions may be incomplete
	}

	// Determine node internal IP from device address. Controller-managed
	// workers may run the kubelet-compatible listener inside the per-device
	// worker pod, so they can publish a reachable serving address without
	// changing device identity.
	nodeInternalIP := a.deviceSpec.Address
	if servingIP := strings.TrimSpace(os.Getenv(envKubeletInternalIP)); servingIP != "" {
		nodeInternalIP = servingIP
	}

	log.G(ctx).Debugf("Updating node status with device info, InternalIP=%s", nodeInternalIP)

	now := metav1.Now()

	// --- Build Node Conditions with correct LastTransitionTime tracking ---
	conditions := []v1.NodeCondition{}

	// Condition: Ready
	newReadyStatus := v1.ConditionTrue
	readyReason := "KubeletReady"
	readyMessage := "Cisco IOx is enabled and reachable"

	managedMaxPods := rawMaxPods(a.deviceSpec)
	var managedCapacityErr error
	if a.topologyMode == topology.ProjectionModeManaged {
		managedCapacityErr = topology.ValidateManagedMaxPods(managedMaxPods)
	}
	if managedCapacityErr != nil {
		newReadyStatus = v1.ConditionUnknown
		readyReason = "ManagedCapacityInvalid"
		readyMessage = managedCapacityErr.Error()
	} else if operData == nil && (a.topologyMode == topology.ProjectionModeManaged || a.deviceSpec.Driver == v1alpha1.DeviceDriverAP) {
		// Managed rollout health needs live evidence. AP device identity is
		// configured locally, so AP readiness also requires a CAF observation.
		newReadyStatus = v1.ConditionUnknown
		readyReason = "OperationalDataUnavailable"
		readyMessage = "Cisco IOx health could not be verified"
	} else if operData != nil && !operData.IoxEnabled {
		newReadyStatus = v1.ConditionFalse
		readyReason = "IOxDisabled"
		readyMessage = "IOx hosting is disabled on device"
	}

	a.statusSyncMutex.Lock()
	if a.prevReadyStatus == "" || a.prevReadyStatus != newReadyStatus {
		// First report or actual transition — update transition time
		a.readyTransitionTime = now
		a.prevReadyStatus = newReadyStatus
	}
	readyTransitionTime := a.readyTransitionTime
	a.statusSyncMutex.Unlock()

	conditions = append(conditions, v1.NodeCondition{
		Type:               v1.NodeReady,
		Status:             newReadyStatus,
		LastHeartbeatTime:  now,
		LastTransitionTime: readyTransitionTime,
		Reason:             readyReason,
		Message:            readyMessage,
	})
	if a.topologyMode == topology.ProjectionModeManaged {
		a.statusSyncMutex.Lock()
		if a.managedReadyTransitionTime.IsZero() {
			a.managedReadyTransitionTime = now
		}
		managedTransitionTime := a.managedReadyTransitionTime
		a.statusSyncMutex.Unlock()
		managedStatus := v1.ConditionTrue
		managedReason := managedprotocol.ManagedWorkerReadyReason
		managedMessage := "worker is enforcing the rollout-v1 status-only Node writer contract"
		if a.workerRevision == "" {
			managedStatus = v1.ConditionUnknown
			managedReason = "WorkerRevisionMissing"
			managedMessage = "managed worker configuration revision is unavailable"
		}
		conditions = append(conditions, v1.NodeCondition{
			Type:               v1.NodeConditionType(managedprotocol.ManagedWorkerReadyCondition),
			Status:             managedStatus,
			LastHeartbeatTime:  now,
			LastTransitionTime: managedTransitionTime,
			Reason:             managedReason,
			Message:            managedMessage,
		})
	}

	// Condition: DiskPressure (IOx Storage)
	newDiskPressureStatus := v1.ConditionFalse
	diskReason := "StorageAvailable"
	diskMessage := "Sufficient storage available"

	if operData != nil && operData.Storage.Quota > 0 {
		if float64(operData.Storage.Available)/float64(operData.Storage.Quota) < 0.05 {
			newDiskPressureStatus = v1.ConditionTrue
			diskReason = "StorageLow"
			diskMessage = fmt.Sprintf("Available storage low: %d/%d %s", operData.Storage.Available, operData.Storage.Quota, operData.Storage.Unit)
		}
	}

	a.statusSyncMutex.Lock()
	if a.prevDiskPressureStatus == "" || a.prevDiskPressureStatus != newDiskPressureStatus {
		a.diskPressureTransitionTime = now
		a.prevDiskPressureStatus = newDiskPressureStatus
	}
	diskPressureTransitionTime := a.diskPressureTransitionTime
	a.statusSyncMutex.Unlock()

	conditions = append(conditions, v1.NodeCondition{
		Type:               v1.NodeDiskPressure,
		Status:             newDiskPressureStatus,
		LastHeartbeatTime:  now,
		LastTransitionTime: diskPressureTransitionTime,
		Reason:             diskReason,
		Message:            diskMessage,
	})

	// Capacity and Allocatable are the total quota offered to Kubernetes. The
	// scheduler accounts for requests of bound Pods against Allocatable itself;
	// publishing instantaneous free resources or subtracting ListPods here would
	// double-account usage. Available remains an operational metric below and in
	// metrics.go.
	var driverCapacity *v1.ResourceList
	allowDriverFallback := a.topologyMode != topology.ProjectionModeManaged
	if allowDriverFallback {
		var capacityErr error
		driverCapacity, capacityErr = a.driver.GetDeviceResources(ctx)
		if capacityErr != nil {
			log.G(ctx).WithError(capacityErr).Warn("Failed to read normalized device capacity; using safe operational-data fields")
			driverCapacity = nil
		}
	}
	maxPods := effectiveMaxPods(a.deviceSpec)
	if !allowDriverFallback {
		maxPods = managedMaxPods
	}
	capacity, allocatable := schedulerCapacity(operData, driverCapacity, maxPods, allowDriverFallback)

	// --- Fetch topology data for node annotations ---
	annotations := map[string]string{}
	if a.topologyMode == topology.ProjectionModeManaged && a.workerRevision != "" {
		annotations[managedprotocol.AnnotationWorkerObservedRevision] = a.workerRevision
	} else if a.topologyMode != topology.ProjectionModeManaged {
		if deviceInfo.RouterID != "" {
			annotations["cisco.io/router-id"] = deviceInfo.RouterID
		}
		if deviceInfo.Hostname != "" {
			annotations["cisco.io/hostname"] = deviceInfo.Hostname
		}

		// Topology neighbor counts are compatibility observations. In managed
		// mode the manager owns Node metadata, so the provider emits no
		// cisco.io/* annotations from its status callback.
		if topo, ok := a.driver.(drivers.TopologyProvider); ok {
			var activeProtocols []string

			cdpNeighbors, cdpErr := topo.GetCDPNeighbors(ctx)
			if cdpErr != nil {
				log.G(ctx).WithError(cdpErr).Debug("Failed to fetch CDP neighbors during node status sync")
			} else if len(cdpNeighbors) > 0 {
				activeProtocols = append(activeProtocols, "cdp")
				annotations["cisco.io/cdp-neighbor-count"] = fmt.Sprintf("%d", len(cdpNeighbors))
			}

			ospfNeighbors, ospfErr := topo.GetOSPFNeighbors(ctx)
			if ospfErr != nil {
				log.G(ctx).WithError(ospfErr).Debug("Failed to fetch OSPF neighbors during node status sync")
			} else if len(ospfNeighbors) > 0 {
				activeProtocols = append(activeProtocols, "ospf")
				annotations["cisco.io/ospf-neighbor-count"] = fmt.Sprintf("%d", len(ospfNeighbors))
			}

			// Re-read router ID after OSPF query may have populated it.
			if deviceInfo.RouterID != "" {
				annotations["cisco.io/router-id"] = deviceInfo.RouterID
			}

			if len(activeProtocols) > 0 {
				annotations["cisco.io/protocols"] = strings.Join(activeProtocols, ",")
			}
		}
	}

	nodePlatform := nodePlatformMetadata(a.deviceSpec.Driver)
	var labels map[string]string
	var taints []v1.Taint
	if a.topologyMode != topology.ProjectionModeManaged {
		var labelErr error
		labels, labelErr = normalizedNodeLabels(a.nodeName, a.deviceSpec, a.topologyMode)
		if labelErr != nil {
			log.G(ctx).WithError(labelErr).Warn("Invalid standalone Node label projection")
		}
		taints = append([]v1.Taint(nil), a.deviceSpec.Taints...)
	}

	// Create a node update with device info and addresses
	nodeUpdate := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: v1.NodeSpec{Taints: taints},
		Status: v1.NodeStatus{
			NodeInfo: v1.NodeSystemInfo{
				MachineID:       deviceInfo.SerialNumber,
				SystemUUID:      deviceInfo.SerialNumber,
				KernelVersion:   deviceInfo.SoftwareVersion,
				KubeletVersion:  getVirtualKubeletVersion(),
				OSImage:         nodePlatform.OSImage,
				Architecture:    deviceInfo.ProductID,
				OperatingSystem: "Cisco",
			},
			Addresses: []v1.NodeAddress{
				{
					Type:    v1.NodeInternalIP,
					Address: nodeInternalIP,
				},
			},
			Conditions:  conditions,
			Capacity:    capacity,
			Allocatable: allocatable,
			DaemonEndpoints: v1.NodeDaemonEndpoints{
				KubeletEndpoint: v1.DaemonEndpoint{
					Port: 10250,
				},
			},
		},
	}

	cb(nodeUpdate)
}

func schedulerCapacity(
	operData *common.AppHostingOperData,
	driverCapacity *v1.ResourceList,
	maxPods int64,
	allowDriverFallback bool,
) (v1.ResourceList, v1.ResourceList) {
	capacity := v1.ResourceList{}
	if allowDriverFallback && driverCapacity != nil {
		capacity = driverCapacity.DeepCopy()
	}
	if allowDriverFallback || topology.ValidateManagedMaxPods(maxPods) == nil {
		capacity[v1.ResourcePods] = *resource.NewQuantity(maxPods, resource.DecimalSI)
	}
	if operData != nil {
		if operData.SystemCPU.Quota > 0 && cpuQuotaIsCores(operData.SystemCPU.Unit) {
			// Operational CPU is usable only when the driver explicitly reports
			// cores. IOS XE's numeric quota-unit is not a Kubernetes CPU quantity.
			// Managed mode omits that unknown resource rather than falling back to
			// a model placeholder and inventing scheduler capacity.
			capacity[v1.ResourceCPU] = *resource.NewQuantity(operData.SystemCPU.Quota, resource.DecimalSI)
		}
		if operData.Memory.Quota > 0 {
			// Device app-hosting memory quota is reported in MB.
			capacity[v1.ResourceMemory] = *resource.NewQuantity(operData.Memory.Quota*1024*1024, resource.BinarySI)
		}
		if operData.Storage.Quota > 0 {
			// Preserve the existing device-storage resource name. It is not assumed
			// to be Kubernetes-enforceable ephemeral-storage.
			capacity[v1.ResourceStorage] = *resource.NewQuantity(operData.Storage.Quota*1024*1024, resource.BinarySI)
		}
	}

	return capacity, capacity.DeepCopy()
}

func cpuQuotaIsCores(unit string) bool {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "core", "cores", "vcpu", "vcpus":
		return true
	default:
		return false
	}
}
