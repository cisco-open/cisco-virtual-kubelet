// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/provider"
	"github.com/virtual-kubelet/virtual-kubelet/node"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"
)

func TestStandardVKRestartPreservesLiveUID(t *testing.T) {
	for _, mode := range []string{"normal", "first-config-empty", "first-config-error"} {
		t.Run(mode, func(t *testing.T) {
			dev := newImageUpdateDevice(t)
			pod := imageUpdatePod(1)
			id := common.GenerateContainerAppIDs(pod)["alpha"]
			if err := dev.driver().DeployPod(testCtx(), pod, nil, nil); err != nil {
				t.Fatal(err)
			}
			prior := dev.packages[id]
			dev.resetWrites()
			var configReads atomic.Int32
			read := dev.client.getHook
			dev.client.getHook = func(path string, out any) error {
				if _, ok := out.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData); ok && configReads.Add(1) == 1 {
					switch mode {
					case "first-config-empty":
						return nil
					case "first-config-error":
						return fmt.Errorf("simulated transient read failure")
					}
				}
				return read(path, out)
			}
			// Start a new worker on the unchanged live Pod. Keep its informer warm
			// and delay periodic status polling until after startup reconciliation.
			d := dev.driver()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			client := fake.NewSimpleClientset(pod.DeepCopy())
			factory := informers.NewSharedInformerFactory(client, 0)
			core := factory.Core().V1()
			cfg := nodeutil.ProviderConfig{Pods: core.Pods().Lister(), Secrets: core.Secrets().Lister(), ConfigMaps: core.ConfigMaps().Lister()}
			p, err := provider.NewAppHostingProvider(testCtx(), d.config, cfg, d, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			p.SetPodPollIntervalForTest(time.Hour)
			recorder := record.NewFakeRecorder(64)
			controller, err := node.NewPodController(node.PodControllerConfig{PodClient: client.CoreV1(), PodInformer: core.Pods(), SecretInformer: core.Secrets(), ConfigMapInformer: core.ConfigMaps(), ServiceInformer: core.Services(), Provider: p, EventRecorder: recorder})
			if err != nil {
				t.Fatal(err)
			}
			factory.Start(ctx.Done())
			done := make(chan error, 1)
			go func() { done <- controller.Run(ctx, 1) }()
			defer func() { cancel(); <-done; factory.Shutdown() }()
			select {
			case event := <-recorder.Events:
				t.Logf("first sync event=%s", event)
			case <-ctx.Done():
				t.Fatal("timed out waiting for initial sync")
			}
			live, err := cfg.Pods.Pods(pod.Namespace).Get(pod.Name)
			if err != nil || live.UID != pod.UID || live.DeletionTimestamp != nil {
				t.Fatal("unexpected Kubernetes identity change")
			}
			dev.mu.Lock()
			active := dev.states[id]
			same := prior == dev.packages[id]
			dev.mu.Unlock()
			writes := dev.recordedWrites()
			t.Logf("state=%s, original package retained=%t, writes=%v", active, same, writes)
			if !same || active != "RUNNING" || len(writes) > 0 {
				t.Error("restart disturbed a healthy app with a live UID")
			}
		})
	}
}

func TestStandardConcurrentRecoveryIsolatesDestinations(t *testing.T) {
	for _, mode := range []string{"automatic", "shared-explicit"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dev := newImageUpdateDevice(t)
				pod := imageUpdatePod(2)
				if mode == "shared-explicit" {
					pod.Annotations = map[string]string{annotationPackageDest: "flash:/bundle.tar"}
				}
				ids := common.GenerateContainerAppIDs(pod)
				p, _ := newStandardLifecycleProvider(t, dev.driver(), pod)
				// The alpha copy completes at the device first. Beta then completes its
				// own synchronous copy before alpha hands its path to the install RPC.
				alphaReady, betaReady := make(chan struct{}), make(chan struct{})
				post := dev.client.postHook
				dev.client.postHook = func(path string, payload any) error {
					if path != "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
						return post(path, payload)
					}
					src := payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)["source-drop-node-name"]
					if strings.Contains(src, "alpha") {
						err := post(path, payload)
						close(alphaReady)
						<-betaReady
						return err
					}
					<-alphaReady
					err := post(path, payload)
					close(betaReady)
					return err
				}
				if _, err := p.GetPodStatus(testCtx(), pod.Namespace, pod.Name); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				gotAlpha, gotBeta := dev.installedSources[ids["alpha"]], dev.installedSources[ids["beta"]]
				// Reconstruct from the retained device records and a fresh worker.
				next, _ := newStandardLifecycleProvider(t, dev.driver(), pod)
				status, err := next.GetPodStatus(testCtx(), pod.Namespace, pod.Name)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				converged, _ := imageConvergence(status)
				t.Logf("installed alpha=%s beta=%s, phase=%s convergence=%s", gotAlpha, gotBeta, status.Phase, converged)
				if converged != corev1.ConditionTrue || status.Phase != corev1.PodRunning {
					t.Fatal("fresh worker could not confirm the installed sources")
				}
				if mode == "shared-explicit" {
					for _, id := range ids {
						if dev.packages[id] != "flash:/bundle-"+id+".tar" {
							t.Fatalf("unexpected app destination %q", dev.packages[id])
						}
					}
				}
				if gotAlpha != pod.Spec.Containers[0].Image || gotBeta != pod.Spec.Containers[1].Image {
					t.Error("recovery installed the wrong source")
				}
			})
		})
	}
}

func TestStandardReplacementRequiresPackageEvidence(t *testing.T) {
	for _, mode := range []string{"correct", "transient", "mismatch", "missing-local-file"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dev := newImageUpdateDevice(t)
				pod := imageUpdatePod(2)
				if mode == "missing-local-file" {
					pod.Spec.Containers[0].Image = "flash:/alpha-v1.tar"
					pod.Spec.Containers[0].ImagePullPolicy = corev1.PullNever
				}
				ids := common.GenerateContainerAppIDs(pod)
				d := dev.driver()
				if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
					t.Fatal(err)
				}
				var bindingReads atomic.Int32
				prior := dev.packages[ids["alpha"]]
				oldBeta := dev.packages[ids["beta"]]
				pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
				pod.Spec.Containers[1].Image = "https://packages.example.com/beta-v2.tar"
				if mode == "missing-local-file" {
					pod.Spec.Containers[0].Image = "flash:/missing.tar"
				}
				p, _ := newStandardLifecycleProvider(t, d, pod)
				post := dev.client.postHook
				dev.client.postHook = func(path string, payload any) error {
					input, _ := payload.(map[string]any)
					params, install := input["install"].(map[string]string)
					if _, stopping := input["stop"]; stopping && mode == "transient" && bindingReads.Load() == 1 {
						t.Error("advanced to beta before confirming the new binding")
					}
					if install && params["appid"] == ids["alpha"] && mode == "missing-local-file" && params["package"] == "flash:/missing.tar" {
						return &common.RESTCONFError{StatusCode: 400, ErrorTags: []string{"data-missing"}}
					}
					if err := post(path, payload); err != nil {
						return err
					}
					if install && params["appid"] == ids["alpha"] && mode == "transient" {
						// Hide the new binding for exactly one read after installation.
						read := dev.client.getHook
						dev.client.getHook = func(path string, out any) error {
							if _, ok := out.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData); ok && bindingReads.Add(1) == 1 {
								return nil
							}
							return read(path, out)
						}
					}
					if install && params["appid"] == ids["alpha"] && mode == "mismatch" {
						// Model a stale observed path on an otherwise RUNNING app.
						dev.mu.Lock()
						dev.packages[ids["alpha"]] = prior
						dev.mu.Unlock()
					}
					return nil
				}
				dev.resetWrites()
				err := p.UpdatePod(testCtx(), pod)
				synctest.Wait()
				writes := dev.recordedWrites()
				if mode == "transient" && bindingReads.Load() < 2 {
					t.Error("transient read was not retried")
				}
				status, obsErr := d.GetPodStatus(testCtx(), pod)
				if obsErr != nil {
					t.Fatal(obsErr)
				}
				synctest.Wait()
				cond, _ := imageConvergence(&status.Status)
				t.Logf("update=%v, alpha=%q beta=%q beta changed=%t convergence=%s writes during update=%d", err, dev.states[ids["alpha"]], dev.states[ids["beta"]], dev.packages[ids["beta"]] != oldBeta, cond, len(writes))
				switch mode {
				case "correct", "transient":
					if err != nil || cond != corev1.ConditionTrue || dev.packages[ids["beta"]] == oldBeta {
						t.Error("control did not converge")
					}
				case "mismatch":
					if err == nil || cond == corev1.ConditionTrue || dev.packages[ids["beta"]] != oldBeta {
						t.Error("continued rollout despite contradictory native identity")
					}
				case "missing-local-file":
					if err == nil || len(writes) > 0 || dev.packages[ids["alpha"]] != prior {
						t.Error("removed a serving app before checking local file availability")
					}
				}
			})
		})
	}
}

func TestStandardInvalidPolicyReleasesRecoveryLease(t *testing.T) {
	for _, mode := range []string{"create-only", "create-and-poll"} {
		t.Run(mode, func(t *testing.T) {
			dvc := newImageUpdateDevice(t)
			d := dvc.driver()
			pod := imageUpdatePod(1)
			pod.Spec.Containers[0].ImagePullPolicy = corev1.PullNever
			p, _ := newStandardLifecycleProvider(t, d, pod)
			c := newStandardCoordinator(t)
			p.SetMaintenance(c)
			createErr := p.CreatePod(testCtx(), pod)
			if createErr == nil {
				t.Fatal("expected invalid remote Never policy to be rejected")
			}
			if mode == "create-and-poll" {
				if _, err := p.GetPodStatus(testCtx(), pod.Namespace, pod.Name); err != nil {
					t.Fatal(err)
				}
				waitStandardStatusRecovery(t, d, common.GenerateContainerAppIDs(pod)["alpha"])
			}
			ttl, available := standardLeaseState(t, c)
			t.Logf("create=%v, copies=%d writes=%d lease duration=%ds immediately available=%t", createErr, len(dvc.stagedSources), len(dvc.recordedWrites()), ttl, available)
			if len(dvc.recordedWrites()) != 0 || len(dvc.stagedSources) != 0 {
				t.Fatal("fixture performed mutations")
			}
			if !available {
				t.Error("read-only rejection blocked subsequent writes")
			}
		})
	}
}

func TestStandardMetadataDuringReplacement(t *testing.T) {
	dev := newImageUpdateDevice(t)
	d := dev.driver()
	pod := imageUpdatePod(1)
	id := common.GenerateContainerAppIDs(pod)["alpha"]
	if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
		t.Fatal(err)
	}
	pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
	p, index := newStandardLifecycleProvider(t, d, pod)
	c := newStandardCoordinator(t)
	p.SetMaintenance(c)
	post := dev.client.postHook
	current := pod.DeepCopy()
	current.Annotations = map[string]string{"example.com/ticket": "42"}
	dev.client.postHook = func(path string, payload any) error {
		if err := post(path, payload); err != nil {
			return err
		}
		input, _ := payload.(map[string]any)
		if _, ok := input["stop"]; ok {
			return index.Update(current)
		}
		return nil
	}
	dev.resetWrites()
	result := p.UpdatePod(testCtx(), pod)
	waitStandardStatusRecovery(t, d, id)
	ttl, available := standardLeaseState(t, c)
	t.Logf("result=%v, alpha=%q, writes=%v, ttl=%d, next mutation allowed=%t", result, dev.states[id], dev.recordedWrites(), ttl, available)
	if result != nil || !available || dev.states[id] != "RUNNING" || dev.installedSources[id] != pod.Spec.Containers[0].Image {
		t.Error("unrelated annotation interrupted replacement or retained the maintenance Lease")
	}
}

func TestStandardInventorySeparatesReusedNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := newImageUpdateDevice(t)
		old := imageUpdatePod(1)
		live := old.DeepCopy()
		live.UID = "bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee"
		d := dev.driver()
		for _, pod := range []*corev1.Pod{old, live} {
			if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		oldID := common.GenerateContainerAppIDs(old)["alpha"]
		liveID := common.GenerateContainerAppIDs(live)["alpha"]
		p, _ := newStandardLifecycleProvider(t, dev.driver(), live)
		dev.resetWrites()
		// The live app is operational-only. The stale UID still carries
		// the same namespace and name in its original configuration.
		delete(dev.configs, liveID)
		pods, err := p.GetPods(testCtx())
		if err != nil || len(pods) != 2 {
			t.Fatalf("inventory=%v err=%v", pods, err)
		}
		for _, pod := range pods {
			if pod.Namespace == live.Namespace && pod.Name == live.Name {
				if pod.UID != live.UID {
					t.Fatal("name reuse hid an orphan")
				}
				continue
			}
			if pod.UID != old.UID {
				t.Fatal("live UID selected for orphan cleanup")
			}
			if err := p.DeletePod(testCtx(), pod); err != nil {
				t.Fatal(err)
			}
		}
		if dev.states[oldID] != "" || dev.states[liveID] != "RUNNING" {
			t.Fatalf("wrong cleanup targets: %v", dev.recordedWrites())
		}
	})
}

func TestStandardOverlappingCallerPaths(t *testing.T) {
	d := newImageUpdateDevice(t).driver()
	first := d.beginStandardStageOperation("a")
	if err := d.reserveStandardPath(first, "flash:/caller.tar", true); err != nil {
		t.Fatal(err)
	}
	stale := d.beginStandardStageOperation("a")
	d.markStandardPathPending(first)
	d.finishStandardStageOperation(first)
	// A stale observation started before the first install was pending.
	d.standardStagesConsumed(stale)
	d.finishStandardStageOperation(stale)
	next := d.beginStandardStageOperation("b")
	defer d.finishStandardStageOperation(next)
	for _, write := range []bool{false, true} {
		if err := d.reserveStandardPath(next, "bootflash:caller.tar", write); err == nil {
			t.Fatal("pending install lost its file reservation")
		}
	}
	fresh := d.beginStandardStageOperation("a")
	d.standardStagesConsumed(fresh)
	d.finishStandardStageOperation(fresh)
	if err := d.reserveStandardPath(next, "bootflash:caller.tar", true); err != nil {
		t.Fatal(err)
	}
}

func TestStandardCrossPodDestinationConflict(t *testing.T) {
	dev := newImageUpdateDevice(t)
	pod := imageUpdatePod(1)
	pod.Annotations = map[string]string{annotationPackageDest: "flash:/caller.tar"}
	p, index := newStandardLifecycleProvider(t, dev.driver(), pod)
	other := pod.DeepCopy()
	other.UID = "bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee"
	other.Namespace = "other"
	other.Annotations[annotationPackageDest] = "bootflash:caller.tar"
	if err := index.Add(other); err != nil {
		t.Fatal(err)
	}
	c := newStandardCoordinator(t)
	p.SetMaintenance(c)
	if err := p.CreatePod(testCtx(), pod); err == nil || !strings.Contains(err.Error(), "another app") {
		t.Fatalf("colliding destination error=%v", err)
	}
	if _, available := standardLeaseState(t, c); !available || len(dev.stagedSources) != 0 || len(dev.recordedWrites()) != 0 {
		t.Fatal("destination conflict caused a mutation or retained a Lease")
	}
}

func TestStandardLegacySharedDestinationIsUnconfirmed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := newImageUpdateDevice(t)
		pod := imageUpdatePod(2)
		d := dev.driver()
		if err := d.DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		for i, c := range pod.Spec.Containers {
			id := common.GenerateContainerAppIDs(pod)[c.Name]
			dest := []string{"flash:/caller.tar", "bootflash:caller.tar"}[i]
			dev.packages[id] = dest
			app := dev.configs[id]
			index, opt, err := standardImageIdentityOption(app, c.Image, dest)
			if err != nil {
				t.Fatal(err)
			}
			app.RunOptss.RunOpts[index] = opt
		}
		status, err := dev.driver().GetPodStatus(testCtx(), pod)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got, _ := imageConvergence(&status.Status); got != corev1.ConditionUnknown {
			t.Fatalf("ambiguous binding reported %q", got)
		}
		for _, c := range status.Status.ContainerStatuses {
			if c.ImageID == c.Image {
				t.Fatal("reported requested image for ambiguous package")
			}
		}
	})
}

func TestStandardOfflineFileEvidence(t *testing.T) {
	dev := newImageUpdateDevice(t)
	d := dev.driver()
	dev.client.stageFiles = map[string]bool{"dir/a.tar": true}
	if err := d.checkStandardLocalPackage(testCtx(), "flash:/dir/a.tar"); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"flash:/a.tar", "flash:/dir/../dir/a.tar", "a.tar", "bootflash:/dir/a.tar"} {
		if err := d.checkStandardLocalPackage(testCtx(), file); err == nil {
			t.Errorf("unconfirmed offline package accepted: %s", file)
		}
	}
	dev.client.filesystemHook = func(string, any) error { return fmt.Errorf("unavailable") }
	if err := d.checkStandardLocalPackage(testCtx(), "flash:/dir/a.tar"); err == nil {
		t.Fatal("unavailable inventory accepted")
	}
}

func TestStandardExplicitPathReleasedOnInstallRejection(t *testing.T) {
	dev := newImageUpdateDevice(t)
	pod := imageUpdatePod(1)
	pod.Annotations = map[string]string{annotationPackageDest: "flash:/caller.tar"}
	d := dev.driver()
	dev.failRPC = "install"
	if err := d.DeployPod(testCtx(), pod, nil, nil); err == nil {
		t.Fatal("expected install rejection")
	}
	if len(d.standardPathUses) != 0 {
		t.Fatal("rejected install retained a caller file reservation")
	}
}
