// SPDX-License-Identifier: Apache-2.0

package iosxe

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	opsv1alpha1 "github.com/cisco/virtual-kubelet-cisco/api/ops/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/provider"
	"github.com/cisco/virtual-kubelet-cisco/internal/provider/maintenance"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newStandardLifecycleProvider(t *testing.T, d *XEDriver, pod *corev1.Pod) (*provider.AppHostingProvider, cache.Indexer) {
	t.Helper()
	index := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	if err := index.Add(pod.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	secrets, configs := namespaceResourceFixtures(t)
	cfg := nodeutil.ProviderConfig{Pods: corelisters.NewPodLister(index), Secrets: secrets, ConfigMaps: configs}
	p, err := provider.NewAppHostingProvider(testCtx(), d.config, cfg, d, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p, index
}

func TestStandardUpdatePreservesHealthyApps(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		failure, partial, invalid, change bool
	}{
		{name: "unchanged"},
		{name: "replace_one", change: true},
		{name: "invalid", invalid: true, change: true},
		{name: "one_read_error", failure: true},
		{name: "one_read_error_and_invalid", failure: true, invalid: true, change: true},
		{name: "one_missing_sibling", partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dev := newImageUpdateDevice(t)
				driver := dev.driver()
				pod := imageUpdatePod(2)
				if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
					t.Fatal(err)
				}
				ids := common.GenerateContainerAppIDs(pod)
				alpha, beta := ids["alpha"], ids["beta"]
				oldAlpha, oldBeta := dev.packages[alpha], dev.packages[beta]
				if tc.change {
					pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
				}
				if tc.invalid {
					pod.Annotations = map[string]string{annotationPackageDest: "flash:/../invalid.tar"}
				}
				if tc.partial {
					delete(dev.configs, beta)
					delete(dev.states, beta)
					delete(dev.packages, beta)
					delete(dev.installedSources, beta)
				}
				if tc.failure {
					orig := dev.client.getHook
					first := true
					dev.client.getHook = func(path string, out any) error {
						if _, ok := out.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData); ok && first {
							first = false
							return errors.New("transient configuration inventory failure")
						}
						return orig(path, out)
					}
				}
				p, _ := newStandardLifecycleProvider(t, driver, pod)
				dev.resetWrites()
				err := p.UpdatePod(testCtx(), pod)
				synctest.Wait()
				writes := dev.recordedWrites()
				t.Logf("error=%v, lifecycle/config writes=%d, alpha=%s, beta=%s", err, len(writes), dev.states[alpha], dev.states[beta])
				if tc.invalid && err == nil {
					t.Error("expected invalid update to be rejected")
				}
				if !tc.failure && !tc.partial && !tc.invalid && err != nil {
					t.Fatal(err)
				}
				if tc.change && !tc.invalid {
					if dev.installedSources[alpha] != pod.Spec.Containers[0].Image || dev.packages[beta] != oldBeta {
						t.Fatal("expected only alpha to be replaced")
					}
					dev.resetWrites()
					if err := p.UpdatePod(testCtx(), pod); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if len(dev.recordedWrites()) != 0 {
						t.Error("identical retry caused lifecycle writes")
					}
					return
				}
				for _, write := range writes {
					if !tc.partial || strings.HasSuffix(write, " "+alpha) {
						t.Errorf("healthy app changed, first unexpected operation was %s", write)
						break
					}
				}
				if dev.packages[alpha] != oldAlpha || dev.states[alpha] != "RUNNING" {
					t.Error("healthy alpha was removed or replaced")
				}
				if !tc.partial && (dev.packages[beta] != oldBeta || dev.states[beta] != "RUNNING") {
					t.Error("healthy beta was removed or replaced")
				}
			})
		})
	}
}

func TestStandardStatusReportsInstalledImage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := newImageUpdateDevice(t)
		d := dev.driver()
		pod := imageUpdatePod(1)
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
		pod.Annotations = map[string]string{annotationPackageDest: "flash:/../invalid.tar"}
		p, index := newStandardLifecycleProvider(t, d, pod)
		if err := p.UpdatePod(testCtx(), pod); err == nil {
			t.Fatal("expected a rejected edit")
		}
		status, err := p.GetPodStatus(testCtx(), pod.Namespace, pod.Name)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(status.ContainerStatuses) != 1 {
			t.Fatal("expected one status")
		}
		c := status.ContainerStatuses[0]
		if pending, ok := imageConvergence(status); !ok || pending != corev1.ConditionFalse {
			t.Errorf("expected image mismatch condition, got %q", pending)
		}
		if !c.Ready || c.ImageID == "" || c.ImageID == pod.Spec.Containers[0].Image {
			t.Errorf("installed=%s, reported imageID=%s, container ready=%t", dev.installedSources[id], c.ImageID, c.Ready)
		}
		delete(pod.Annotations, annotationPackageDest)
		if err := index.Update(pod.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		if err := p.UpdatePod(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		status, err = p.GetPodStatus(testCtx(), pod.Namespace, pod.Name)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if converged, ok := imageConvergence(status); !ok || converged != corev1.ConditionTrue {
			t.Errorf("expected image convergence, got %q", converged)
		}
		if len(status.ContainerStatuses) != 1 || status.ContainerStatuses[0].ImageID != pod.Spec.Containers[0].Image {
			t.Errorf("expected new installed image in status, got %+v", status.ContainerStatuses)
		}

	})
}

func TestStandardDeleteDuringCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := newImageUpdateDevice(t)
		driver := dev.driver()
		pod := imageUpdatePod(1)
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		p, index := newStandardLifecycleProvider(t, driver, pod)
		// Standard worker without a maintenance coordinator. Pause before the device
		// has an app config, while the detached recovery still owns the copy.
		orig := dev.client.postHook
		started, resume := make(chan struct{}), make(chan struct{})
		dev.client.postHook = func(path string, payload any) error {
			if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
				close(started)
				<-resume
			}
			return orig(path, payload)
		}
		if _, err := p.GetPodStatus(testCtx(), pod.Namespace, pod.Name); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-started:
		default:
			close(resume)
			t.Fatal("copy did not start")
		}
		deleting := pod.DeepCopy()
		now := metav1.Now()
		deleting.DeletionTimestamp = &now
		if err := index.Update(deleting); err != nil {
			close(resume)
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- p.DeletePod(testCtx(), deleting) }()
		synctest.Wait()
		var ack bool
		var err error
		select {
		case err = <-done:
			ack = true
		default:
		}
		t.Logf("delete returned before copy finished=%t, error=%v, state=%q", ack, err, dev.states[id])
		if ack && err == nil {
			if e := index.Delete(deleting); e != nil {
				close(resume)
				t.Fatal(e)
			}
		}
		dev.resetWrites()
		close(resume)
		synctest.Wait()
		if !ack {
			err = <-done
		}
		if err != nil {
			if retryErr := p.DeletePod(testCtx(), deleting); retryErr != nil {
				t.Fatal(retryErr)
			}
			synctest.Wait()
		}
		if dev.states[id] != "" || dev.configs[id] != nil {
			t.Errorf("app exists after successful deletion, state=%q, writes after resume=%v", dev.states[id], dev.recordedWrites())
		}
	})
}

func TestStandardUpdateReleasesLeaseOnReadOnlyFailure(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{coordv1.AddToScheme, corev1.AddToScheme, opsv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	coordinator := &maintenance.Coordinator{
		Client:    fake.NewClientBuilder().WithScheme(scheme).Build(),
		Namespace: "edge", DeviceName: "switch", NodeName: "switch", LeaseNamespace: "leases", MutationsEnabled: true,
	}
	dev := newImageUpdateDevice(t)
	d := dev.driver()
	pod := imageUpdatePod(1)
	if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
		t.Fatal(err)
	}
	pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
	pod.Annotations = map[string]string{annotationPackageDest: "flash:/../invalid.tar"}
	p, _ := newStandardLifecycleProvider(t, d, pod)
	p.SetMaintenance(coordinator)
	dev.resetWrites()
	if err := p.UpdatePod(testCtx(), pod); err == nil || !strings.Contains(err.Error(), annotationPackageDest) {
		t.Fatalf("expected destination validation failure, got %v", err)
	}
	if len(dev.recordedWrites()) != 0 || len(dev.stagedSources) != 1 {
		t.Fatal("unexpected mutation during preflight")
	}
	var leases coordv1.LeaseList
	if err := coordinator.Client.List(testCtx(), &leases); err != nil {
		t.Fatal(err)
	}
	for _, l := range leases.Items {
		if l.Spec.LeaseDurationSeconds != nil {
			t.Logf("lease duration=%ds", *l.Spec.LeaseDurationSeconds)
		}
	}
	_, finish, err := coordinator.AcquireWrite(testCtx())
	if err != nil {
		t.Fatalf("read-only rejection blocked a subsequent device write: %v", err)
	}
	finish(nil)
}

func imageConvergence(status *corev1.PodStatus) (corev1.ConditionStatus, bool) {
	for _, condition := range status.Conditions {
		if condition.Type == "AppImageConverged" {
			return condition.Status, true
		}
	}
	return "", false
}

func TestStandardRecoverySkipsReplacedPod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := newImageUpdateDevice(t)
		driver := dev.driver()
		pod := imageUpdatePod(1)
		p, index := newStandardLifecycleProvider(t, driver, pod)
		driver.SetMaintenanceMutationGuard(func(ctx context.Context) (context.Context, func(error), error) {
			replacement := pod.DeepCopy()
			replacement.UID = "bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee"
			if err := index.Update(replacement); err != nil {
				return ctx, nil, err
			}
			return ctx, func(error) {}, nil
		})
		if _, err := p.GetPodStatus(testCtx(), pod.Namespace, pod.Name); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(dev.recordedWrites()) != 0 || len(dev.stagedSources) != 0 {
			t.Fatal("stale recovery reached the device after Pod replacement")
		}
	})
}
