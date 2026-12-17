// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	opsv1alpha1 "github.com/cisco/virtual-kubelet-cisco/api/ops/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/provider"
	"github.com/cisco/virtual-kubelet-cisco/internal/provider/maintenance"
	"github.com/virtual-kubelet/virtual-kubelet/node"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// Scope the transient error to the provider's lookup in the real VK controller.
// The initial GetPods used for dangling Pod cleanup runs before this lookup.
type inventoryFaultProvider struct {
	missing chan error
	*provider.AppHostingProvider
	failNext   atomic.Bool
	failConfig atomic.Bool
}

func (p *inventoryFaultProvider) GetPod(ctx context.Context, ns, name string) (*corev1.Pod, error) {
	if p.failNext.Swap(false) {
		p.failConfig.Store(true)
	}
	pod, err := p.AppHostingProvider.GetPod(ctx, ns, name)
	if pod == nil && p.missing != nil {
		select {
		case p.missing <- err:
		default:
		}
	}
	return pod, err
}

// Make UpdateStatus write only status, as it does on the API server.
// The default fake can otherwise overwrite a concurrent image or deletion edit.
func standardLifecycleKubeClient(pod *corev1.Pod) *fake.Clientset {
	client := fake.NewSimpleClientset(pod.DeepCopy())
	client.PrependReactor("update", "pods", func(action ktesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "status" {
			return false, nil, nil
		}
		req := action.(ktesting.UpdateAction).GetObject().(*corev1.Pod)
		obj, err := client.Tracker().Get(action.GetResource(), req.Namespace, req.Name)
		if err != nil {
			return true, nil, err
		}
		existing := obj.(*corev1.Pod).DeepCopy()
		existing.Status = req.DeepCopy().Status
		err = client.Tracker().Update(action.GetResource(), existing, req.Namespace)
		return true, existing, err
	})
	return client
}
func TestStandardVKImageEdit(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "control"
		if fail {
			name = "one_config_read_fails"
		}
		t.Run(name, func(t *testing.T) {
			dev := newImageUpdateDevice(t)
			d := dev.driver()
			pod := imageUpdatePod(1)
			id := common.GenerateContainerAppIDs(pod)["alpha"]
			if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
			defer cancel()
			client := standardLifecycleKubeClient(pod)
			factory := informers.NewSharedInformerFactory(client, 0)
			core := factory.Core().V1()
			cfg := nodeutil.ProviderConfig{Pods: core.Pods().Lister(), Secrets: core.Secrets().Lister(), ConfigMaps: core.ConfigMaps().Lister()}
			base, err := provider.NewAppHostingProvider(testCtx(), d.config, cfg, d, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			p := &inventoryFaultProvider{AppHostingProvider: base}
			if fail {
				p.SetPodPollIntervalForTest(250 * time.Millisecond)
			} else {
				p.SetPodPollIntervalForTest(time.Hour)
			}
			orig := dev.client.getHook
			dev.client.getHook = func(path string, out any) error {
				if _, ok := out.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData); ok && p.failConfig.Swap(false) {
					return errors.New("transient configuration list outage")
				}
				return orig(path, out)
			}
			recorder := record.NewFakeRecorder(64)
			ctrl, err := node.NewPodController(node.PodControllerConfig{PodClient: client.CoreV1(), PodInformer: core.Pods(), SecretInformer: core.Secrets(), ConfigMapInformer: core.ConfigMaps(), ServiceInformer: core.Services(), Provider: p, EventRecorder: recorder})
			if err != nil {
				t.Fatal(err)
			}
			factory.Start(ctx.Done())
			done := make(chan error, 1)
			go func() { done <- ctrl.Run(ctx, 1) }()
			defer func() { cancel(); <-done; factory.Shutdown() }()
			event := func() string {
				t.Helper()
				select {
				case ev := <-recorder.Events:
					return ev
				case <-ctx.Done():
					t.Fatal("timed out waiting for the VK controller")
					return ""
				}
			}
			first := event()
			if !strings.Contains(first, "Success") {
				t.Fatalf("initial sync: %s", first)
			}
			for {
				initial, err := cfg.Pods.Pods(pod.Namespace).Get(pod.Name)
				if err != nil {
					t.Fatal(err)
				}
				if initial.Status.Phase == corev1.PodRunning {
					break
				}
				select {
				case <-time.After(5 * time.Millisecond):
				case <-ctx.Done():
					t.Fatal("initial sync never reached Running")
				}
			}
			waitStandardStatusRecovery(t, d, id)
			dev.resetWrites()
			p.failNext.Store(fail)
			next, err := client.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			next.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
			next.Generation++
			if _, err := client.CoreV1().Pods(next.Namespace).Update(ctx, next, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			ev := event()
			if !strings.Contains(ev, "Success") {
				t.Fatalf("image edit failed after the transient lookup error: %s", ev)
			}
			dev.mu.Lock()
			installed := dev.installedSources[id]
			dev.mu.Unlock()
			if installed != next.Spec.Containers[0].Image {
				t.Fatalf("%s with installed image %s", ev, installed)
			}
		})
	}
}

func TestStandardRecoveryStopsAfterTerminationDuringCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := newImageUpdateDevice(t)
		d := dev.driver()
		pod := imageUpdatePod(1)
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		p, index := newStandardLifecycleProvider(t, d, pod)
		started, release := make(chan struct{}), make(chan struct{})
		orig := dev.client.postHook
		dev.client.postHook = func(path string, payload any) error {
			if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
				close(started)
				<-release
			}
			return orig(path, payload)
		}
		if _, err := p.GetPodStatus(testCtx(), pod.Namespace, pod.Name); err != nil {
			t.Fatal(err)
		}
		<-started
		terminating := pod.DeepCopy()
		now := metav1.Now()
		terminating.DeletionTimestamp = &now
		if err := index.Update(terminating); err != nil {
			t.Fatal(err)
		}
		err := p.DeletePod(testCtx(), terminating)
		dev.resetWrites()
		close(release)
		synctest.Wait()
		t.Logf("first delete=%v, before cleanup retry state=%q, writes after deletion requested=%v", err, dev.states[id], dev.recordedWrites())
		if dev.states[id] == "RUNNING" {
			t.Error("recovery started the terminating Pod after the copy")
		}
		if retryErr := p.DeletePod(testCtx(), terminating); retryErr != nil {
			t.Fatal(retryErr)
		}
		if dev.states[id] != "" {
			t.Error("cleanup retry did not remove the app")
		}
	})
}

func TestStandardRejectsStaleLifecycleCallbacks(t *testing.T) {
	for _, op := range []string{"create", "update"} {
		t.Run(op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dev := newImageUpdateDevice(t)
				d := dev.driver()
				pod := imageUpdatePod(1)
				id := common.GenerateContainerAppIDs(pod)["alpha"]
				if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
					t.Fatal(err)
				}
				p, index := newStandardLifecycleProvider(t, d, pod)
				old := pod.DeepCopy()
				terminating := pod.DeepCopy()
				now := metav1.Now()
				terminating.DeletionTimestamp = &now
				if err := index.Update(terminating); err != nil {
					t.Fatal(err)
				}
				if err := p.DeletePod(testCtx(), terminating); err != nil {
					t.Fatal(err)
				}
				replacement := pod.DeepCopy()
				replacement.UID = "bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee"
				if err := index.Update(replacement); err != nil {
					t.Fatal(err)
				}
				dev.resetWrites()
				var err error
				if op == "update" {
					err = p.UpdatePod(testCtx(), old)
				} else {
					err = p.CreatePod(testCtx(), old)
				}
				synctest.Wait()
				t.Logf("old callback error=%v, deleted UID state=%q, writes=%v", err, dev.states[id], dev.recordedWrites())
				if len(dev.recordedWrites()) != 0 {
					t.Error("old snapshot recreated a deleted UID")
				}
			})
		})
	}
}

func TestStandardReplacementPreservesAppsOnTransferFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		changeBoth bool
		failCopy   int
	}{
		{name: "one_changed", failCopy: 1},
		{name: "both_changed_first_copy", changeBoth: true, failCopy: 1},
		{name: "both_changed_second_copy", changeBoth: true, failCopy: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dev := newImageUpdateDevice(t)
				d := dev.driver()
				pod := imageUpdatePod(2)
				ids := common.GenerateContainerAppIDs(pod)
				if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
					t.Fatal(err)
				}
				pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
				if tc.changeBoth {
					pod.Spec.Containers[1].Image = "https://packages.example.com/beta-v2.tar"
				}
				p, _ := newStandardLifecycleProvider(t, d, pod)
				orig := dev.client.postHook
				copies := 0
				dev.client.postHook = func(path string, payload any) error {
					if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
						copies++
						if copies == tc.failCopy {
							return &common.RESTCONFError{StatusCode: 400, ErrorTags: []string{"operation-failed"}}
						}
					}
					return orig(path, payload)
				}
				dev.resetWrites()
				err := p.UpdatePod(testCtx(), pod)
				synctest.Wait()
				t.Logf("update error=%v, alpha=%q, beta=%q, writes=%v", err, dev.states[ids["alpha"]], dev.states[ids["beta"]], dev.recordedWrites())
				if err == nil || copies != tc.failCopy {
					t.Fatal("expected copy rejection before teardown")
				}
				if len(dev.recordedWrites()) != 0 || dev.states[ids["alpha"]] != "RUNNING" || dev.states[ids["beta"]] != "RUNNING" {
					t.Error("a failed transfer cost a running app")
				}
			})
		})
	}
}

func TestStandardVKDeleteDuringRecovery(t *testing.T) {
	dev := newImageUpdateDevice(t)
	d := dev.driver()
	pod := imageUpdatePod(1)
	id := common.GenerateContainerAppIDs(pod)["alpha"]
	if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := standardLifecycleKubeClient(pod)
	factory := informers.NewSharedInformerFactory(client, 0)
	core := factory.Core().V1()
	cfg := nodeutil.ProviderConfig{Pods: core.Pods().Lister(), Secrets: core.Secrets().Lister(), ConfigMaps: core.ConfigMaps().Lister()}
	base, err := provider.NewAppHostingProvider(testCtx(), d.config, cfg, d, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &inventoryFaultProvider{AppHostingProvider: base, missing: make(chan error, 1)}
	p.SetPodPollIntervalForTest(200 * time.Millisecond)
	started, release := make(chan struct{}, 1), make(chan struct{})
	orig := dev.client.postHook
	dev.client.postHook = func(path string, payload any) error {
		if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return orig(path, payload)
	}
	recorder := record.NewFakeRecorder(64)
	ctrl, err := node.NewPodController(node.PodControllerConfig{PodClient: client.CoreV1(), PodInformer: core.Pods(), SecretInformer: core.Secrets(), ConfigMapInformer: core.ConfigMaps(), ServiceInformer: core.Services(), Provider: p, EventRecorder: recorder})
	if err != nil {
		t.Fatal(err)
	}
	factory.Start(ctx.Done())
	done := make(chan error, 1)
	go func() { done <- ctrl.Run(ctx, 1) }()
	defer func() { cancel(); <-done; factory.Shutdown() }()
	select {
	case ev := <-recorder.Events:
		if !strings.Contains(ev, "Success") {
			t.Fatal(ev)
		}
	case <-ctx.Done():
		t.Fatal("initial sync failed")
	}
	api := client.CoreV1().Pods(pod.Namespace)
	waitPhase := func(phase corev1.PodPhase) *corev1.Pod {
		t.Helper()
		for {
			obj, err := api.Get(ctx, pod.Name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if obj.Status.Phase == phase {
				return obj
			}
			select {
			case <-time.After(5 * time.Millisecond):
			case <-ctx.Done():
				t.Fatalf("missing phase %s", phase)
			}
		}
	}
	waitPhase(corev1.PodRunning)
	waitStandardStatusRecovery(t, d, id)
	dev.mu.Lock()
	delete(dev.states, id)
	delete(dev.configs, id)
	delete(dev.installedSources, id)
	delete(dev.packages, id)
	dev.writes = nil
	dev.mu.Unlock()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("copy did not start")
	}
	terminating := waitPhase(corev1.PodPending)
	if len(terminating.Status.ContainerStatuses) != 1 || terminating.Status.ContainerStatuses[0].State.Waiting == nil {
		t.Fatal("expected Waiting")
	}
	now := metav1.Now()
	zero := int64(0)
	terminating.DeletionTimestamp = &now
	terminating.DeletionGracePeriodSeconds = &zero
	// The fake client lacks API server termination handling. Supply the timestamp
	// in the informer update and let the actual VK controller issue the delete.
	if _, err := api.Update(ctx, terminating, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-p.missing:
		t.Logf("VK cleanup lookup during blocked recovery: %v", err)
	case <-ctx.Done():
		t.Fatal("did not observe VK cleanup")
	}
	if _, err := api.Get(ctx, pod.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Pod not gone: %v", err)
	}
	if _, err := cfg.Pods.Pods(pod.Namespace).Get(pod.Name); !apierrors.IsNotFound(err) {
		t.Fatalf("cache still holds Pod: %v", err)
	}
	close(release)
	waitStandardStatusRecovery(t, d, id)
	dev.mu.Lock()
	state := dev.states[id]
	dev.mu.Unlock()
	t.Logf("Pod absent from API and informer, state after copy=%q, writes=%v", state, dev.recordedWrites())
	if state != "" {
		t.Error("deleted Pod left a running application")
	}
}

func newStandardCoordinator(t *testing.T) *maintenance.Coordinator {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{coordv1.AddToScheme, corev1.AddToScheme, opsv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return &maintenance.Coordinator{Client: crfake.NewClientBuilder().WithScheme(scheme).Build(), Namespace: "edge", DeviceName: "switch", NodeName: "switch", LeaseNamespace: "leases", MutationsEnabled: true}
}

func standardLeaseState(t *testing.T, c *maintenance.Coordinator) (int32, bool) {
	t.Helper()
	var leases coordv1.LeaseList
	if err := c.Client.List(testCtx(), &leases); err != nil {
		t.Fatal(err)
	}
	var duration int32
	for _, lease := range leases.Items {
		if lease.Spec.LeaseDurationSeconds != nil {
			duration = *lease.Spec.LeaseDurationSeconds
		}
	}
	_, finish, acq := c.AcquireWrite(testCtx())
	if acq == nil {
		finish(nil)
	}
	return duration, acq == nil
}

func TestStandardLifecycleLeaseOutcomes(t *testing.T) {
	for _, op := range []string{"create", "update", "installRejectedAfterTeardown"} {
		t.Run(op, func(t *testing.T) {
			c := newStandardCoordinator(t)
			dev := newImageUpdateDevice(t)
			d := dev.driver()
			pod := imageUpdatePod(1)
			if op != "create" {
				if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
					t.Fatal(err)
				}
				pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
			}
			if op == "installRejectedAfterTeardown" {
				dev.failRPC = "install"
			} else {
				pod.Annotations = map[string]string{annotationPackageDest: "flash:/../bad.tar"}
			}
			dev.resetWrites()
			startCopies := len(dev.stagedSources)
			p, _ := newStandardLifecycleProvider(t, d, pod)
			p.SetMaintenance(c)
			var err error
			if op == "create" {
				err = p.CreatePod(testCtx(), pod)
			} else {
				err = p.UpdatePod(testCtx(), pod)
			}
			if err == nil {
				t.Fatal("expected failure")
			}
			duration, available := standardLeaseState(t, c)
			t.Logf("error=%v, copies completed=%d, lifecycle/config writes=%d, retained duration seconds=%d, next write allowed=%t", err, len(dev.stagedSources)-startCopies, len(dev.recordedWrites()), duration, available)
			if op == "installRejectedAfterTeardown" {
				if available {
					t.Error("released uncertain mutation")
				}
			} else if !available {
				t.Error("read-only validation failure retained lease")
			}
		})
	}
}

func TestStandardDeleteAfterConfigAcknowledgement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := newImageUpdateDevice(t)
		d := dev.driver()
		pod := imageUpdatePod(1)
		p, index := newStandardLifecycleProvider(t, d, pod)
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		post := dev.client.postHook
		dev.client.postHook = func(path string, payload any) error {
			if err := post(path, payload); err != nil {
				return err
			}
			if _, configured := payload.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps); configured {
				return index.Delete(pod)
			}
			return nil
		}
		if err := p.CreatePod(testCtx(), pod); err == nil {
			t.Fatal("create acknowledged a deleted Pod")
		}
		if dev.configs[id] != nil || dev.states[id] != "" {
			t.Fatal("the deleted Pod left app configuration or operational state")
		}
		for _, write := range dev.recordedWrites() {
			if strings.HasPrefix(write, "install ") {
				t.Fatal("device received an install after Pod deletion")
			}
		}
	})
}
