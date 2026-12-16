// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/openconfig/ygot/ygot"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

func TestStandardStatusRecoveryPreservesPodTransferSettings(t *testing.T) {
	for _, tc := range []struct {
		name        string
		policy      v1.PullPolicy
		destination string
		wantCopy    bool
	}{
		{name: "Never", policy: v1.PullNever},
		{name: "credentialsAndDestination", policy: v1.PullAlways, destination: "bootflash:/caller.tar", wantCopy: true},
		{name: "invalidDestination", policy: v1.PullAlways, destination: "flash:/../caller.tar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := lifecycleTestPod()
			pod.Spec.Containers = pod.Spec.Containers[:1]
			pod.Spec.Containers[0].Image = "https://origin/new.tar"
			pod.Spec.Containers[0].ImagePullPolicy = tc.policy
			pod.Spec.ImagePullSecrets = []v1.LocalObjectReference{{Name: "registry"}}
			pod.Annotations = map[string]string{annotationPackageDest: tc.destination}
			client := standardStatusClient(t, pod, "")
			copies, installs := 0, 0
			client.postHook = func(path string, payload any) error {
				switch path {
				case "/restconf/operations/Cisco-IOS-XE-rpc:copy":
					copies++
					input := payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)
					if input["source-drop-node-name"] != "https://user:password@origin/new.tar" || input["destination-drop-node-name"] != tc.destination {
						t.Errorf("status recovery dropped Pod transfer settings")
					}
				case appHostingRPCPath:
					installs++
					assertStandardStatusImageBinding(t, client, pod, tc.destination)
					if payload.(map[string]any)["install"].(map[string]string)["package"] != tc.destination {
						t.Errorf("status recovery installed a different destination")
					}
				default:
					t.Errorf("unexpected mutation during status recovery: %s", path)
				}
				return nil
			}
			d := newTestDriver(client)
			d.config = &v1alpha1.DeviceSpec{Address: "192.0.2.10"}
			d.rememberPodResourceListers(pod.Namespace, &fakeSecretNamespaceLister{secrets: map[string]*v1.Secret{
				"registry": {ObjectMeta: metav1.ObjectMeta{Name: "registry", Namespace: pod.Namespace}, Data: map[string][]byte{".dockerconfigjson": []byte(`{"auths":{"origin":{"username":"user","password":"password"}}}`)}},
			}}, nil)
			if status, err := d.GetPodStatus(context.Background(), pod); err != nil || status.Status.Phase != v1.PodPending {
				t.Fatalf("status=%+v error=%v", status, err)
			}
			waitStandardStatusRecovery(t, d, common.GenerateContainerAppIDs(pod)["alpha"])
			want := 0
			if tc.wantCopy {
				want = 1
			}
			if copies != want || installs != want {
				t.Fatalf("copies=%d installs=%d, want %d each", copies, installs, want)
			}
		})
	}
}

func TestStandardStatusReturnsWhileCopyIsBlockedAndDeduplicatesRecovery(t *testing.T) {
	pod := lifecycleTestPod()
	pod.Spec.Containers = pod.Spec.Containers[:1]
	pod.Spec.Containers[0].Image = "https://origin/new.tar"
	pod.Spec.Containers[0].ImagePullPolicy = v1.PullAlways
	appID := common.GenerateContainerAppIDs(pod)["alpha"]
	client := standardStatusClient(t, pod, "")
	d := newTestDriver(client)
	d.config = &v1alpha1.DeviceSpec{Address: "192.0.2.10"}
	started := make(chan struct{}, 1)
	release, resume := standardStageTestBarrier(t)
	var copies, installs atomic.Int32
	var file string
	client.postHook = func(path string, payload any) error {
		switch path {
		case "/restconf/operations/Cisco-IOS-XE-rpc:copy":
			if copies.Add(1) != 1 {
				t.Error("concurrent status calls started another copy")
			}
			file = payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)["destination-drop-node-name"]
			started <- struct{}{}
			<-release
		case appHostingRPCPath:
			installs.Add(1)
			assertStandardStatusImageBinding(t, client, pod, file)
			if payload.(map[string]any)["install"].(map[string]string)["package"] != file {
				t.Error("recovery install did not use the completed local copy")
			}
		default:
			t.Errorf("unexpected status mutation: %s", path)
		}
		return nil
	}
	getStatus := func() {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			status, err := d.GetPodStatus(context.Background(), pod)
			if err == nil && status.Status.Phase != v1.PodPending {
				t.Errorf("status phase=%s, want Pending during copy", status.Status.Phase)
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("GetPodStatus blocked on package transfer")
		}
	}
	getStatus()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("status recovery did not start copy")
	}
	for range 3 {
		getStatus()
	}
	if copies.Load() != 1 || installs.Load() != 0 {
		t.Fatalf("copies=%d installs=%d while copy blocked", copies.Load(), installs.Load())
	}
	resume()
	waitStandardStatusRecovery(t, d, appID)
	if copies.Load() != 1 || installs.Load() != 1 {
		t.Fatalf("copies=%d installs=%d after transfer", copies.Load(), installs.Load())
	}
	assertStandardStageExists(t, client, file, true)
}

func TestStandardStatusRetainsPendingInstallAcrossCompletedCallbacks(t *testing.T) {
	for _, outcome := range []string{"accepted", "lostReply"} {
		t.Run(outcome, func(t *testing.T) {
			pod := lifecycleTestPod()
			pod.Spec.Containers = pod.Spec.Containers[:1]
			pod.Spec.Containers[0].Image = "https://origin/new.tar"
			pod.Spec.Containers[0].ImagePullPolicy = v1.PullAlways
			appID := common.GenerateContainerAppIDs(pod)["alpha"]
			client := standardStatusClient(t, pod, "")
			configGet := client.getHook
			state, invalidObservation, configPresent := "", false, true
			client.getHook = func(path string, out any) error {
				if oper, ok := out.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData); ok {
					if invalidObservation {
						return errors.New("operational observation unavailable")
					}
					if state != "" {
						*oper = *operResponse(appID, state)
					}
					return nil
				}
				if _, ok := out.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData); ok && !configPresent {
					return nil
				}
				return configGet(path, out)
			}
			copies, installs, deletes := 0, 0, 0
			var file string
			client.postHook = func(path string, payload any) error {
				switch path {
				case "/restconf/operations/Cisco-IOS-XE-rpc:copy":
					copies++
					file = payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)["destination-drop-node-name"]
				case appHostingRPCPath:
					installs++
					assertStandardStatusImageBinding(t, client, pod, file)
					if payload.(map[string]any)["install"].(map[string]string)["package"] != file {
						t.Error("status recovery installed a package that was not copied")
					}
					if outcome == "lostReply" {
						return common.NewRESTCONFMutationAmbiguousError(errors.New("lost install reply"))
					}
				case "/restconf/operations/Cisco-IOS-XE-rpc:delete":
					deletes++
				default:
					t.Errorf("unexpected status mutation: %s", path)
				}
				return nil
			}
			d := newTestDriver(client)
			d.config = &v1alpha1.DeviceSpec{Address: "192.0.2.10", XE: &v1alpha1.XEConfig{}}
			d.rememberPodResourceListers(pod.Namespace, &fakeSecretNamespaceLister{}, corev1listers.NewConfigMapLister(cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})).ConfigMaps(pod.Namespace))
			if configs, err := d.ConvertPodToAppConfigs(pod); err != nil || len(configs) != 1 {
				t.Fatalf("fixture must be eligible for full missing-container recovery: configs=%d error=%v", len(configs), err)
			}
			poll := func() {
				t.Helper()
				if _, err := d.GetPodStatus(context.Background(), pod); err != nil {
					t.Fatal(err)
				}
				// Every call completes its detached callback before the next poll.
				// An in-flight-only lock cannot satisfy this regression.
				waitStandardStatusRecovery(t, d, appID)
			}
			poll()
			originalFile := file
			invalidObservation = true
			poll()
			invalidObservation = false
			for range 3 {
				poll()
			}
			// An accepted install can temporarily disappear from both config and
			// oper inventories. The full missing-container recovery route must
			// retain the same pending operation instead of starting another copy.
			configPresent = false
			poll()
			poll()
			configPresent = true
			if copies != 1 || installs != 1 || deletes != 0 {
				t.Fatalf("unchanged/invalid observations replayed pending install: copies=%d installs=%d deletes=%d", copies, installs, deletes)
			}
			assertStandardStageExists(t, client, originalFile, true)
			state = "RUNNING"
			poll()
			poll()
			if copies != 1 || installs != 1 || deletes != 1 {
				t.Fatalf("RUNNING did not settle once: copies=%d installs=%d deletes=%d", copies, installs, deletes)
			}
			assertStandardStageExists(t, client, originalFile, false)
			// A later genuine absence can start a new recovery: the completed
			// operation must no longer suppress future installs in this worker.
			state = ""
			poll()
			if copies != 2 || installs != 2 || file == originalFile {
				t.Fatalf("settled pending operation blocked new recovery: copies=%d installs=%d", copies, installs)
			}
			if !d.hasPendingStatusOperation(appID) {
				t.Fatal("new install did not retain pending state")
			}
			client.deleteHook = func(string) error {
				configPresent = false
				return nil
			}
			if err := d.DeletePod(context.Background(), pod); err != nil {
				t.Fatal(err)
			}
			if d.hasPendingStatusOperation(appID) {
				t.Fatal("confirmed Pod deletion retained pending operation")
			}
			assertStandardStageExists(t, client, file, false)
		})
	}
}

// Status recovery releases this slot only after its deferred staging cleanup has
// finished. Joining it ensures assertions never race detached status recovery.
func waitStandardStatusRecovery(t *testing.T, d *XEDriver, appID string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		d.installMu.Lock()
		active := d.installInFlight[appID]
		d.installMu.Unlock()
		if !active {
			return
		}
		select {
		case <-deadline:
			t.Fatal("detached status recovery did not finish")
		case <-ticker.C:
		}
	}
}

func TestStandardRunningStatusCleansConsumedPackageUnderMaintenanceGuard(t *testing.T) {
	pod := lifecycleTestPod()
	pod.Spec.Containers = pod.Spec.Containers[:1]
	appID := common.GenerateContainerAppIDs(pod)["alpha"]
	client := standardStatusClient(t, pod, "RUNNING")
	d := newTestDriver(client)
	d.installInFlight = make(map[string]bool)
	d.config = &v1alpha1.DeviceSpec{Address: "192.0.2.10"}
	cfg := minimalAppConfig("https://origin/new.tar", v1.PullAlways, time.Second)
	cfg.Metadata.AppName = appID
	file, err := stageStandardTestPackage(d, cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.standardStageInstallPending(file)
	var guarded atomic.Bool
	var deletes atomic.Int32
	finished := make(chan error, 1)
	d.SetMaintenanceMutationGuard(func(ctx context.Context) (context.Context, func(error), error) {
		guarded.Store(true)
		return ctx, func(err error) { guarded.Store(false); finished <- err }, nil
	})
	client.postHook = func(path string, _ any) error {
		if !strings.HasSuffix(path, ":delete") || !guarded.Load() {
			t.Errorf("mutation %s occurred outside staging cleanup guard", path)
		}
		deletes.Add(1)
		return nil
	}
	if _, err := d.GetPodStatus(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RUNNING status skipped pending staging cleanup")
	}
	if deletes.Load() != 1 {
		t.Fatalf("deletes=%d, want one guarded cleanup", deletes.Load())
	}
	assertStandardStageExists(t, client, file, false)
}

// Present a configured Pod app whose operational state can independently be
// absent or RUNNING; this exercises GetPodStatus rather than hand-built configs.
func standardStatusClient(t *testing.T, pod *v1.Pod, state string) *fakeNetworkClient {
	t.Helper()
	appID := common.GenerateContainerAppIDs(pod)["alpha"]
	lineIndex := uint16(1)
	runOpts := "--label " + common.LabelPodNamespace + "=" + pod.Namespace +
		" --label " + common.LabelPodName + "=" + pod.Name +
		" --label " + common.LabelPodUID + "=" + string(pod.UID) +
		" --label " + common.LabelContainerName + "=alpha"
	configured := &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{
		ApplicationName: &appID,
		RunOptss: &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss{
			RunOpts: map[uint16]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts{
				lineIndex: {LineIndex: &lineIndex, LineRunOpts: &runOpts},
			},
		},
	}
	var configMu sync.Mutex
	return &fakeNetworkClient{getHook: func(_ string, result any) error {
		switch root := result.(type) {
		case *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData:
			configMu.Lock()
			copy, err := ygot.DeepCopy(configured)
			configMu.Unlock()
			if err != nil {
				return err
			}
			root.Apps = &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps{
				App: map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{
					appID: copy.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App),
				},
			}
		case *Cisco_IOS_XEAppHostingOper_AppHostingOperData:
			if state != "" {
				*root = *operResponse(appID, state)
			}
		default:
			t.Errorf("unexpected status GET result %T", result)
		}
		return nil
	}, patchHook: func(path string, payload any) error {
		if path != "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data/apps" {
			t.Errorf("unexpected status PATCH path %q", path)
			return errors.New("unexpected patch path")
		}
		patch, ok := payload.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps)
		if !ok || len(patch.App) != 1 || patch.App[appID] == nil || patch.App[appID].RunOptss == nil {
			t.Errorf("unexpected status image-binding PATCH payload: %#v", payload)
			return errors.New("unexpected patch payload")
		}
		options := patch.App[appID].RunOptss.RunOpts
		if len(options) != 1 {
			t.Error("status image-binding PATCH must change exactly one reserved option")
			return errors.New("unexpected patch options")
		}
		configMu.Lock()
		defer configMu.Unlock()
		for index, option := range options {
			if index == lineIndex || option == nil || option.LineRunOpts == nil ||
				!strings.HasPrefix(*option.LineRunOpts, "--label "+standardImageIdentityLabel+"=") {
				t.Error("status image-binding PATCH changed existing workload options")
				return errors.New("unexpected option mutation")
			}
			configured.RunOptss.RunOpts[index] = option
		}
		return nil
	}}
}

func assertStandardStatusImageBinding(t *testing.T, client *fakeNetworkClient, pod *v1.Pod, packagePath string) {
	t.Helper()
	root := &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData{}
	if err := client.getHook("/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data", root); err != nil {
		t.Error(err)
		return
	}
	appID := common.GenerateContainerAppIDs(pod)["alpha"]
	if root.Apps == nil {
		t.Error("install was issued before reading back its image binding")
		return
	}
	identity, err := readStandardImageIdentity(root.Apps.App[appID])
	installed, _, ok := standardPackageReference(packagePath)
	if err != nil || identity == nil || !ok || identity.source != standardImageDigest(pod.Spec.Containers[0].Image) || identity.installed != standardImageDigest(installed) {
		t.Errorf("install was issued without its persisted source/package binding: identity=%+v error=%v", identity, err)
	}
}
