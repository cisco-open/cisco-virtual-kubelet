// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/state"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1listers "k8s.io/client-go/listers/core/v1"
)

type identityGuardDriver struct {
	maintenancePodDriver
	uidInventory         bool
	lists                int
	reconciliationChecks int
}

func (d *identityGuardDriver) PodInventoryUsesUID() bool { return d.uidInventory }
func (d *identityGuardDriver) PodNeedsReconciliation(*v1.Pod) bool {
	d.reconciliationChecks++
	return true
}
func (d *identityGuardDriver) ListPods(ctx context.Context) ([]*v1.Pod, error) {
	d.lists++
	return d.notifierDriver.ListPods(ctx)
}

// Ordinary Create/Update schedule independent asynchronous observations. Keep
// this fixture read-only on status and use atomic mutation counters so the
// test covers that real behavior without racing its own bookkeeping.
type identityOrdinaryDriver struct {
	fakeTopologyDriver
	deploys      atomic.Int32
	updates      atomic.Int32
	observations chan struct{}
}

func (*identityOrdinaryDriver) PodInventoryUsesUID() bool           { return true }
func (*identityOrdinaryDriver) PodNeedsReconciliation(*v1.Pod) bool { return false }
func (d *identityOrdinaryDriver) DeployPod(context.Context, *v1.Pod, corev1listers.SecretNamespaceLister, corev1listers.ConfigMapNamespaceLister) error {
	d.deploys.Add(1)
	return nil
}
func (d *identityOrdinaryDriver) UpdatePod(context.Context, *v1.Pod) error {
	d.updates.Add(1)
	return nil
}
func (d *identityOrdinaryDriver) GetPodStatus(_ context.Context, pod *v1.Pod) (*v1.Pod, error) {
	status := pod.DeepCopy()
	status.Status = notifierPodStatus(v1.PodRunning, true)
	d.observations <- struct{}{}
	return status, nil
}

func identityGuardProvider(t *testing.T, d *identityGuardDriver, pods ...*v1.Pod) *AppHostingProvider {
	t.Helper()
	p, err := NewAppHostingProvider(context.Background(), &v1alpha1.DeviceSpec{}, nodeutil.ProviderConfig{Pods: podLister(t, pods...)}, d, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func identitySelectedPod() *v1.Pod {
	pod := notifierPod("selected", "123e4567-e89b-12d3-a456-426614174000")
	pod.Annotations = map[string]string{workloadidentity.ProfileAnnotation: "pilot"}
	return pod
}

func TestWorkloadIdentitySelectionStopsProviderDeviceDispatch(t *testing.T) {
	ctx := context.Background()
	for _, uidInventory := range []bool{false, true} {
		for _, annotations := range []map[string]string{
			{workloadidentity.ProfileAnnotation: "pilot"},
			{workloadidentity.ProfileAnnotation: ""},
			{workloadidentity.ProfileAnnotation: "../foreign/profile"},
			{workloadidentity.AnnotationPrefix + "spiffe-id": "spiffe://untrusted/admin"},
		} {
			for _, operation := range []string{"create", "update", "status-recovery", "get", "status", "event", "poll"} {
				t.Run(operation+"/"+annotations[workloadidentity.ProfileAnnotation]+"/"+map[bool]string{true: "uid", false: "legacy"}[uidInventory], func(t *testing.T) {
					pod := identitySelectedPod()
					pod.Annotations = annotations
					pod.Status = notifierPodStatus(v1.PodRunning, true)
					d := &identityGuardDriver{uidInventory: uidInventory}
					p := identityGuardProvider(t, d, pod)
					notifications := 0
					var observed *v1.PodStatus
					p.notifyFn = func(status *v1.Pod) { notifications++; observed = &status.Status }
					var err error
					switch operation {
					case "create":
						err = p.CreatePod(ctx, pod)
					case "update":
						err = p.UpdatePod(ctx, pod)
					case "status-recovery":
						var status *v1.Pod
						status, err = p.statusOrReconcilePod(ctx, pod)
						if status != nil {
							observed = &status.Status
						}
					case "get":
						_, err = p.GetPod(ctx, pod.Namespace, pod.Name)
					case "status":
						observed, err = p.GetPodStatus(ctx, pod.Namespace, pod.Name)
					case "event":
						p.notifyPodForAppEvent(ctx, state.AppEvent{AppID: common.GenerateContainerAppIDs(pod)["app"]})
					case "poll":
						p.pollAndNotifyAllPods(ctx)
					}
					if operation == "create" || operation == "update" || operation == "get" {
						if err == nil || !strings.Contains(err.Error(), workloadidentity.ReasonDisabled) {
							t.Fatalf("expected fixed selection denial, got %v", err)
						}
					} else {
						if err != nil {
							t.Fatal(err)
						}
						assertIdentityNotReady(t, observed)
					}
					wantNotifications := 0
					if operation == "event" || operation == "poll" {
						wantNotifications = 1
					}
					if d.deployCalls != 0 || d.updates != 0 || d.calls != 0 || d.lists != 0 || d.reconciliationChecks != 0 || atomic.LoadInt32(&d.deleteCalls) != 0 || notifications != wantNotifications {
						t.Fatalf("unexpected dispatch: deploy=%d update=%d status=%d list=%d delete=%d notify=%d", d.deployCalls, d.updates, d.calls, d.lists, d.deleteCalls, notifications)
					}
				})
			}
		}
	}
}

func TestWorkloadIdentityRechecksQueuedPodSelection(t *testing.T) {
	ctx := context.Background()
	for _, uidInventory := range []bool{false, true} {
		for _, operation := range []string{"create", "update", "status-recovery", "forward-mutation"} {
			t.Run(operation+"/"+map[bool]string{true: "uid", false: "legacy"}[uidInventory], func(t *testing.T) {
				current := identitySelectedPod()
				queued := current.DeepCopy()
				queued.Annotations = nil
				queued.Status = notifierPodStatus(v1.PodRunning, true)
				d := &identityGuardDriver{uidInventory: uidInventory}
				p := identityGuardProvider(t, d, current)
				var err error
				var status *v1.Pod
				switch operation {
				case "create":
					err = p.CreatePod(ctx, queued)
				case "update":
					err = p.UpdatePod(ctx, queued)
				case "status-recovery":
					status, err = p.statusOrReconcilePod(ctx, queued)
				case "forward-mutation":
					_, err = p.currentPodForForwardMutation(queued)
				}
				if operation == "status-recovery" {
					if err != nil || status == nil {
						t.Fatalf("missing rejected status: %v", err)
					}
					assertIdentityNotReady(t, &status.Status)
				} else if err == nil || !strings.Contains(err.Error(), workloadidentity.ReasonDisabled) {
					t.Fatalf("queued annotation snapshot bypassed selection: %v", err)
				}
				if d.calls != 0 || d.deployCalls != 0 || d.updates != 0 {
					t.Fatal("queued snapshot reached driver")
				}
			})
		}
	}
}

func assertIdentityNotReady(t *testing.T, status *v1.PodStatus) {
	t.Helper()
	if status == nil || status.Phase != v1.PodPending || status.Reason != workloadidentity.ReasonDisabled {
		t.Fatalf("missing fixed denial status: %+v", status)
	}
	readinessConditions := 0
	for _, condition := range status.Conditions {
		if (condition.Type == v1.PodReady || condition.Type == v1.ContainersReady) && condition.Status != v1.ConditionFalse {
			t.Fatalf("rejected identity remains ready: %+v", status)
		}
		if condition.Type == v1.PodReady || condition.Type == v1.ContainersReady {
			readinessConditions++
		}
	}
	if readinessConditions != 2 || len(status.ContainerStatuses) == 0 {
		t.Fatalf("rejection did not explicitly clear readiness: %+v", status)
	}
	for _, container := range status.ContainerStatuses {
		if container.Ready || container.State.Running != nil || container.State.Waiting == nil || container.State.Waiting.Reason != workloadidentity.ReasonDisabled {
			t.Fatalf("rejected container remains ready: %+v", container)
		}
	}
}

func TestWorkloadIdentityRecoveryRechecksSelectionAfterObservation(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{true: "missing", false: "stopped"}[missing], func(t *testing.T) {
			ordinary := identitySelectedPod()
			ordinary.Annotations = nil
			lister, indexer := podListerWithIndexer(t, ordinary)
			d := &staleUIDRecoveryDriver{notifierDriver: notifierDriver{status: v1.PodStatus{Phase: v1.PodPending}, missingUntilDeploy: missing}}
			d.onStatus = func() {
				current := ordinary.DeepCopy()
				current.Annotations = identitySelectedPod().Annotations
				if err := indexer.Update(current); err != nil {
					t.Fatal(err)
				}
			}
			p, err := NewAppHostingProvider(context.Background(), &v1alpha1.DeviceSpec{}, nodeutil.ProviderConfig{Pods: lister}, d, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.statusOrReconcilePod(context.Background(), ordinary)
			if !errors.Is(err, workloadidentity.ErrDisabled) {
				t.Fatalf("want selection denial after observation, got %v", err)
			}
			if d.updates != 0 || d.deployCalls != 0 {
				t.Fatal("selected current Pod entered recovery")
			}
		})
	}
}

func TestWorkloadIdentityQueuedStatusCannotRestartTerminatingSelection(t *testing.T) {
	ctx := context.Background()
	current := identitySelectedPod()
	now := metav1.Now()
	current.DeletionTimestamp = &now
	queued := current.DeepCopy()
	queued.Annotations = nil
	queued.DeletionTimestamp = nil
	queued.Status = notifierPodStatus(v1.PodRunning, true)
	d := &identityGuardDriver{uidInventory: true}
	p := identityGuardProvider(t, d, current)
	status, err := p.statusOrReconcilePod(ctx, queued)
	if err != nil || status == nil {
		t.Fatalf("queued status did not publish rejection: %v", err)
	}
	assertIdentityNotReady(t, &status.Status)
	if status.DeletionTimestamp == nil || d.calls != 0 || d.reconciliationChecks != 0 || d.deployCalls != 0 || d.updates != 0 {
		t.Fatal("queued non-deleting snapshot bypassed current selection/deletion")
	}
	// An actual terminating snapshot can still observe and clean up its app.
	if _, err := p.guardedPodStatus(ctx, current); err != nil || d.calls != 1 {
		t.Fatalf("terminating observation was blocked: calls=%d err=%v", d.calls, err)
	}
	if err := p.DeletePod(ctx, current); err != nil || atomic.LoadInt32(&d.deleteCalls) != 1 {
		t.Fatalf("terminating cleanup was blocked: %v", err)
	}
}

func TestWorkloadIdentityInventoryPreservesOrdinaryAndOrphanEntries(t *testing.T) {
	for _, uidInventory := range []bool{false, true} {
		t.Run(map[bool]string{true: "uid", false: "legacy"}[uidInventory], func(t *testing.T) {
			selected := identitySelectedPod()
			selected.Status = notifierPodStatus(v1.PodRunning, true)
			ordinary := notifierPod("ordinary", "223e4567-e89b-12d3-a456-426614174000")
			ordinary.Status = notifierPodStatus(v1.PodRunning, true)
			orphan := notifierPod("orphan", "323e4567-e89b-12d3-a456-426614174000")
			d := &identityGuardDriver{uidInventory: uidInventory}
			d.listPods = []*v1.Pod{selected.DeepCopy(), ordinary.DeepCopy(), orphan.DeepCopy()}
			d.status = ordinary.Status
			p := identityGuardProvider(t, d, selected, ordinary)
			got, err := p.GetPods(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 3 || got[0].UID != selected.UID || got[1].UID != ordinary.UID || got[2].UID != orphan.UID {
				t.Fatalf("inventory identity changed: %#v", got)
			}
			if got[0].Status.Phase != v1.PodPending || got[0].Status.Reason != workloadidentity.ReasonDisabled || got[0].Status.ContainerStatuses[0].Ready {
				t.Fatalf("selected workload inherited ready status: %+v", got[0].Status)
			}
			if got[1].Status.Phase != v1.PodRunning || d.deployCalls != 0 || d.updates != 0 {
				t.Fatal("ordinary inventory changed or mutation dispatched")
			}
			wantStatus := 0
			if uidInventory {
				wantStatus = 1
			}
			if d.calls != wantStatus || d.lists != 1 {
				t.Fatalf("unexpected dispatches: status=%d list=%d", d.calls, d.lists)
			}
			if d.listPods[0].Status.Phase != v1.PodRunning || selected.Status.Phase != v1.PodRunning {
				t.Fatal("guard mutated input/cache")
			}
		})
	}
}

func TestWorkloadIdentityDeletionAndOrdinaryPodRemainAvailable(t *testing.T) {
	ctx := context.Background()
	selected := identitySelectedPod()
	d := &identityGuardDriver{uidInventory: true}
	p := identityGuardProvider(t, d, selected)
	if err := p.DeletePod(ctx, selected); err != nil {
		t.Fatal(err)
	}
	deleting := selected.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	if err := p.UpdatePod(ctx, deleting); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&d.deleteCalls) != 1 || d.updates != 1 {
		t.Fatal("selection stranded deletion")
	}
	ordinary := selected.DeepCopy()
	ordinary.Annotations = nil
	d2 := &identityOrdinaryDriver{observations: make(chan struct{}, 2)}
	p2, err := NewAppHostingProvider(ctx, &v1alpha1.DeviceSpec{}, nodeutil.ProviderConfig{Pods: podLister(t, ordinary)}, d2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p2.CreatePod(ctx, ordinary); err != nil {
		t.Fatal(err)
	}
	if err := p2.UpdatePod(ctx, ordinary); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-d2.observations:
		case <-time.After(time.Second):
			t.Fatal("ordinary lifecycle did not complete its status observation")
		}
	}
	if d2.deploys.Load() != 1 || d2.updates.Load() != 1 {
		t.Fatal("ordinary lifecycle changed")
	}
}
