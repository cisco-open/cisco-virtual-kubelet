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

package iosxe

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/openconfig/ygot/ygot"
	v1 "k8s.io/api/core/v1"
)

// imageUpdateDevice retains actual device configuration and package paths across
// driver replacement. It deliberately does not derive installed images from the
// current Pod, so status refreshes cannot accidentally make the fake converge.
type imageUpdateDevice struct {
	mu               sync.Mutex
	client           *fakeNetworkClient
	configs          map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App
	states           map[string]string
	packages         map[string]string
	stagedSources    map[string]string
	installedSources map[string]string
	writes           []string
	failRPC          string
}

func newImageUpdateDevice(t *testing.T) *imageUpdateDevice {
	t.Helper()
	device := &imageUpdateDevice{
		configs:          make(map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App),
		states:           make(map[string]string),
		packages:         make(map[string]string),
		stagedSources:    make(map[string]string),
		installedSources: make(map[string]string),
	}
	device.client = &fakeNetworkClient{
		getHook: func(path string, result any) error {
			device.mu.Lock()
			defer device.mu.Unlock()
			switch root := result.(type) {
			case *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData:
				root.Apps = &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps{
					App: make(map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App),
				}
				for id, config := range device.configs {
					root.Apps.App[id] = cloneImageUpdateConfig(t, config)
				}
			case *Cisco_IOS_XEAppHostingOper_AppHostingOperData:
				root.App = make(map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App)
				for id, state := range device.states {
					app := operDataWithState(state)
					app.Name = ygot.String(id)
					app.Details.PackageInformation = &Cisco_IOS_XEAppHostingOper_AppHostingOperData_App_Details_PackageInformation{
						Path: ygot.String(device.packages[id]),
					}
					root.App[id] = app
				}
			default:
				t.Fatalf("unexpected GET %s into %T", path, result)
			}
			return nil
		},
		postHook: func(path string, payload any) error {
			device.mu.Lock()
			defer device.mu.Unlock()
			if config, ok := payload.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps); ok {
				for id, app := range config.App {
					device.writes = append(device.writes, "configure "+id)
					if device.configs[id] != nil {
						return &common.RESTCONFError{StatusCode: 409, ErrorTags: []string{"data-exists"}}
					}
					device.configs[id] = cloneImageUpdateConfig(t, app)
				}
				return nil
			}
			input, ok := payload.(map[string]any)
			if !ok {
				t.Fatalf("unexpected POST %s payload %T", path, payload)
			}
			if raw, ok := input["Cisco-IOS-XE-rpc:copy"]; ok {
				copy := raw.(map[string]string)
				device.stagedSources[copy["destination-drop-node-name"]] = copy["source-drop-node-name"]
				return nil // fakeNetworkClient owns the staged-filesystem simulation.
			}
			if _, ok := input["Cisco-IOS-XE-rpc:delete"]; ok {
				return nil
			}
			for operation, raw := range input {
				params := raw.(map[string]string)
				id := params["appid"]
				device.writes = append(device.writes, operation+" "+id)
				if device.failRPC == operation {
					return &common.RESTCONFError{StatusCode: 400, ErrorTags: []string{"operation-failed"}}
				}
				switch operation {
				case "install":
					device.packages[id] = params["package"]
					device.installedSources[id] = device.stagedSources[params["package"]]
					device.states[id] = "RUNNING"
					if config := device.configs[id]; config.Start != nil && !*config.Start {
						device.states[id] = "DEPLOYED"
					}
				case "activate":
					device.states[id] = "ACTIVATED"
				case "start":
					device.states[id] = "RUNNING"
				case "stop":
					device.states[id] = "STOPPED"
				case "deactivate":
					device.states[id] = "DEPLOYED"
				case "uninstall":
					delete(device.states, id)
					delete(device.packages, id)
					delete(device.installedSources, id)
				default:
					t.Fatalf("unexpected lifecycle operation %q", operation)
				}
			}
			return nil
		},
		deleteHook: func(path string) error {
			device.mu.Lock()
			defer device.mu.Unlock()
			id := strings.TrimPrefix(path, "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data/apps/app=")
			device.writes = append(device.writes, "delete-config "+id)
			delete(device.configs, id)
			return nil
		},
	}
	return device
}

func cloneImageUpdateConfig(t *testing.T, config *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App) *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App {
	t.Helper()
	copy, err := ygot.DeepCopy(config)
	if err != nil {
		t.Fatal(err)
	}
	return copy.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App)
}

func (device *imageUpdateDevice) driver() *XEDriver {
	driver := newTestDriver(device.client)
	driver.config = &v1alpha1.DeviceSpec{Address: "192.0.2.10"}
	return driver
}

func (device *imageUpdateDevice) resetWrites() {
	device.mu.Lock()
	defer device.mu.Unlock()
	device.writes = nil
}

func (device *imageUpdateDevice) recordedWrites() []string {
	device.mu.Lock()
	defer device.mu.Unlock()
	return append([]string(nil), device.writes...)
}

func imageUpdatePod(containerCount int) *v1.Pod {
	pod := lifecycleTestPod()
	pod.Spec.Containers = pod.Spec.Containers[:containerCount]
	for i := range pod.Spec.Containers {
		container := &pod.Spec.Containers[i]
		container.Image = "https://packages.example.com/" + container.Name + "-v1.tar"
		container.ImagePullPolicy = v1.PullIfNotPresent
	}
	return pod
}

func TestUpdatePodImageChangeAfterStatusRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := imageUpdatePod(2)
		if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		ids := common.GenerateContainerAppIDs(pod)
		oldAlphaPath := device.packages[ids["alpha"]]
		oldBetaPath := device.packages[ids["beta"]]
		pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
		refreshed, err := driver.GetPodStatus(testCtx(), pod)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if device.packages[ids["alpha"]] != oldAlphaPath {
			t.Fatal("status refresh unexpectedly replaced the old device package")
		}
		device.resetWrites()
		if err := driver.UpdatePod(testCtx(), refreshed); err != nil {
			t.Fatal(err)
		}
		want := []string{"stop", "deactivate", "uninstall", "delete-config", "configure", "install", "activate", "start"}
		for i := range want {
			want[i] += " " + ids["alpha"]
		}
		if got := fmt.Sprint(device.recordedWrites()); got != fmt.Sprint(want) {
			t.Fatalf("update writes = %s, want %v; only alpha should be replaced", got, want)
		}
		if device.packages[ids["alpha"]] == oldAlphaPath || device.packages[ids["beta"]] != oldBetaPath {
			t.Fatal("changed alpha must receive a fresh package while beta retains its installed package")
		}
		for _, container := range pod.Spec.Containers {
			if got := device.installedSources[ids[container.Name]]; got != container.Image {
				t.Fatalf("container %s runs source %q, want %q", container.Name, got, container.Image)
			}
		}
		device.resetWrites()
		if err := driver.UpdatePod(testCtx(), refreshed); err != nil {
			t.Fatal(err)
		}
		if got := device.recordedWrites(); len(got) != 0 {
			t.Fatalf("repeated update restarted an already replaced app: %v", got)
		}
	})
}

func TestUpdatePodImageIdentitySurvivesWorkerReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		pod := imageUpdatePod(1)
		if err := device.driver().DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		pod.Status.ContainerStatuses = []v1.ContainerStatus{{Name: "alpha", Image: "https://packages.example.com/alpha-old.tar"}}
		device.resetWrites()
		restarted := device.driver()
		if err := restarted.UpdatePod(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		if got := device.recordedWrites(); len(got) != 0 {
			t.Fatalf("stale status caused replacement after worker restart: %v", got)
		}
		pod.Status = v1.PodStatus{}
		pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
		if err := restarted.UpdatePod(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		if got := device.recordedWrites(); len(got) == 0 {
			t.Fatal("image change without Pod status was not applied after worker restart")
		}
	})
}

func TestExistingRunningCreatePreservesInstalledImageIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := imageUpdatePod(1)
		if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		oldPath := device.packages[id]
		oldConfig, err := json.Marshal(device.configs[id])
		if err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
		configs, err := driver.ConvertPodToAppConfigs(pod)
		if err != nil {
			t.Fatal(err)
		}
		// If configuration appears during create, the existing app must prove
		// the requested image before create can report success.
		if err := driver.CreateAppHostingApp(testCtx(), &configs[0]); err == nil {
			t.Fatal("create accepted a different installed image")
		}
		currentConfig, err := json.Marshal(device.configs[id])
		if err != nil {
			t.Fatal(err)
		}
		if string(currentConfig) != string(oldConfig) || device.packages[id] != oldPath {
			t.Fatal("existing-config convergence changed the installed image identity")
		}
		device.resetWrites()
		if err := driver.UpdatePod(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		if device.packages[id] == oldPath || len(device.recordedWrites()) == 0 {
			t.Fatal("the later image update was lost after existing-config convergence")
		}
	})
}

func TestUpdatePodImageUpdateReturnsDeviceFailures(t *testing.T) {
	for _, operation := range []string{"stop", "install"} {
		t.Run(operation, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				device := newImageUpdateDevice(t)
				driver := device.driver()
				pod := imageUpdatePod(1)
				if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
					t.Fatal(err)
				}
				pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
				device.resetWrites()
				device.failRPC = operation
				if err := driver.UpdatePod(testCtx(), pod); err == nil {
					t.Fatalf("%s failure was hidden", operation)
				}
				id := common.GenerateContainerAppIDs(pod)["alpha"]
				writes := device.recordedWrites()
				if len(writes) == 0 || writes[len(writes)-1] != operation+" "+id {
					t.Fatalf("writes after %s failure = %v; no later lifecycle step is allowed", operation, writes)
				}
			})
		})
	}
}

func TestUpdatePodLegacyLocalImageUsesInstalledPackagePath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := imageUpdatePod(1)
		pod.Spec.Containers[0].Image = "flash:/alpha-v1.tar"
		configs, err := driver.ConvertPodToAppConfigs(pod)
		if err != nil {
			t.Fatal(err)
		}
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		device.configs[id] = configs[0].Spec.DeviceConfig.App[id]
		device.states[id] = "RUNNING"
		device.packages[id] = "flash:alpha-v1.tar"
		if err := driver.UpdatePod(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		if got := device.recordedWrites(); len(got) != 0 {
			t.Fatalf("equivalent local device paths caused replacement: %v", got)
		}
		device.client.stageFiles = map[string]bool{"alpha-v2.tar": true}
		pod.Spec.Containers[0].Image = "flash:/alpha-v2.tar"
		if err := driver.UpdatePod(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		if got := device.packages[id]; got != pod.Spec.Containers[0].Image {
			t.Fatalf("installed path = %q, want %q without Pod status or persisted labels", got, pod.Spec.Containers[0].Image)
		}
	})
}

func TestUpdatePodImageUpdateWaitsForSettledLifecycle(t *testing.T) {
	for _, condition := range []string{"installing", "missing-oper-data", "active-operation", "accepted-operation"} {
		t.Run(condition, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				device := newImageUpdateDevice(t)
				driver := device.driver()
				pod := imageUpdatePod(1)
				if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
					t.Fatal(err)
				}
				id := common.GenerateContainerAppIDs(pod)["alpha"]
				pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
				switch condition {
				case "installing":
					device.states[id] = "INSTALLING"
				case "missing-oper-data":
					delete(device.states, id)
				case "active-operation":
					if !driver.tryMarkInstallInFlight(id) {
						t.Fatal("could not reserve fixture lifecycle operation")
					}
				case "accepted-operation":
					driver.statusPending = map[string]pendingStatusOperation{
						id: {operation: "install", state: "RUNNING", present: true},
					}
				}
				device.resetWrites()
				if err := driver.UpdatePod(testCtx(), pod); err == nil {
					t.Fatalf("%s must remain retryable rather than acknowledge the image edit", condition)
				}
				if got := device.recordedWrites(); len(got) != 0 {
					t.Fatalf("%s caused destructive lifecycle operations: %v", condition, got)
				}
			})
		})
	}
}

func TestUpdatePodImageUpdateValidatesConfigurationBeforeTeardown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := imageUpdatePod(1)
		if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
		pod.Annotations = map[string]string{annotationPackageDest: "flash:/../invalid.tar"}
		device.resetWrites()
		if err := driver.UpdatePod(testCtx(), pod); err == nil {
			t.Fatal("invalid replacement configuration was accepted")
		}
		if got := device.recordedWrites(); len(got) != 0 {
			t.Fatalf("invalid replacement configuration removed the working app: %v", got)
		}
	})
}

func TestUpdatePodImageUpdateRejectsMalformedSourceBeforeTeardown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := imageUpdatePod(1)
		if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers[0].Image = "https:missing-host"
		device.resetWrites()
		if err := driver.UpdatePod(testCtx(), pod); err == nil {
			t.Fatal("malformed replacement source was accepted")
		}
		if got := device.recordedWrites(); len(got) != 0 {
			t.Fatalf("malformed replacement source removed the working app: %v", got)
		}
	})
}

func TestUpdatePodImageUpdateRejectsFullOptionsBeforeTeardown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := imageUpdatePod(1)
		pod.Spec.Containers[0].Image = "flash:/alpha-v1.tar"
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		// A legacy install can legally fill all native RunOpts slots before
		// image bindings were introduced. Its replacement needs a spare slot.
		var configs []AppHostingConfig
		for i := 0; i < MaxRunOptsLines; i++ {
			pod.Spec.Containers[0].Env = append(pod.Spec.Containers[0].Env, v1.EnvVar{
				Name: fmt.Sprintf("LONG_VALUE_%d", i), Value: strings.Repeat("x", 200),
			})
			var err error
			configs, err = driver.ConvertPodToAppConfigs(pod)
			if err != nil {
				t.Fatalf("legacy config must be valid before exhausting native option slots: %v", err)
			}
			if len(configs[0].Spec.DeviceConfig.App[id].RunOptss.RunOpts) == MaxRunOptsLines {
				break
			}
		}
		if len(configs[0].Spec.DeviceConfig.App[id].RunOptss.RunOpts) != MaxRunOptsLines {
			t.Fatal("fixture did not occupy every native option slot")
		}
		device.configs[id] = configs[0].Spec.DeviceConfig.App[id]
		device.states[id] = "RUNNING"
		device.packages[id] = "flash:/alpha-v1.tar"
		pod.Spec.Containers[0].Image = "flash:/alpha-v2.tar"
		if _, err := driver.ConvertPodToAppConfigs(pod); err != nil {
			t.Fatalf("replacement config is otherwise valid: %v", err)
		}
		if err := driver.UpdatePod(testCtx(), pod); err == nil {
			t.Fatal("replacement without room for image evidence was accepted")
		}
		if got := device.recordedWrites(); len(got) != 0 {
			t.Fatalf("lack of image-binding capacity removed the working app: %v", got)
		}
	})
}

func TestUpdatePodImageBindingMustMatchInstalledPackage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := imageUpdatePod(1)
		if err := driver.DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		// Configuration alone must not establish which package is installed:
		// native state may still describe an earlier install or an out-of-band
		// replacement while the persisted labels describe a newer intent.
		device.packages[id] = "flash:/different-package.tar"
		pod.Spec.Containers[0].Image = "https://packages.example.com/alpha-v2.tar"
		device.resetWrites()
		if err := driver.UpdatePod(testCtx(), pod); err == nil {
			t.Fatal("mismatched installed package was accepted as image evidence")
		}
		if got := device.recordedWrites(); len(got) != 0 {
			t.Fatalf("unproven image binding caused replacement: %v", got)
		}
	})
}

func TestStandardImageIdentityDoesNotPersistSourceCredentials(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := newImageUpdateDevice(t)
		pod := imageUpdatePod(1)
		pod.Spec.Containers[0].Image = "https://image-user:private-password@packages.example.com/alpha.tar?token=private-token"
		if err := device.driver().DeployPod(testCtx(), pod, nil, nil); err != nil {
			t.Fatal(err)
		}
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		encoded, err := json.Marshal(device.configs[id].RunOptss)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"image-user", "private-password", "private-token"} {
			if strings.Contains(string(encoded), secret) {
				t.Fatalf("persisted image identity contains source credential %q", secret)
			}
		}
	})
}
