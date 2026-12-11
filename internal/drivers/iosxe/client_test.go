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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/openconfig/ygot/ygot"
	siruplogrus "github.com/sirupsen/logrus"
	vklog "github.com/virtual-kubelet/virtual-kubelet/log"
	vklogrus "github.com/virtual-kubelet/virtual-kubelet/log/logrus"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/record"
)

// ── Test infrastructure ───────────────────────────────────────────────────────

type fakeNetworkClient struct {
	mu                 sync.Mutex
	postHook           func(path string, payload any) error
	postWithResultHook func(path string, payload, result any) error
	getHook            func(path string, result any) error
	filesystemHook     func(path string, result any) error
	stageFiles         map[string]bool
	patchHook          func(path string, payload any) error
	putHook            func(path string, payload any) error
	deleteHook         func(path string) error
}

func (f *fakeNetworkClient) Post(_ context.Context, path string, payload any, _ func(any) ([]byte, error)) error {
	f.mu.Lock()
	h := f.postHook
	f.mu.Unlock()
	if h != nil {
		return h(path, payload)
	}
	return nil
}

func (f *fakeNetworkClient) PostWithResult(_ context.Context, path string, payload, result any,
	_ func(any) ([]byte, error), _ func([]byte, any) error,
) error {
	f.mu.Lock()
	resultHook := f.postWithResultHook
	postHook := f.postHook
	f.mu.Unlock()
	if resultHook != nil {
		return resultHook(path, payload, result)
	}
	// Existing lifecycle tests reason about the RPC input choice. Keep that
	// convenience while dedicated wire-contract tests inspect the outer root.
	if outer, ok := payload.(map[string]any); ok {
		if inner, exists := outer["Cisco-IOS-XE-rpc:app-hosting"]; exists {
			payload = inner
		}
	}
	if postHook != nil {
		if err := postHook(path, payload); err != nil {
			return err
		}
	}
	if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" || path == "/restconf/operations/Cisco-IOS-XE-rpc:delete" {
		f.mu.Lock()
		if f.stageFiles == nil {
			f.stageFiles = map[string]bool{}
		}
		outer := payload.(map[string]any)
		if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
			f.stageFiles[pathBase(outer["Cisco-IOS-XE-rpc:copy"].(map[string]string)["destination-drop-node-name"])] = true
		} else {
			delete(f.stageFiles, pathBase(outer["Cisco-IOS-XE-rpc:delete"].(map[string]string)["filename-drop-node-name"]))
		}
		f.mu.Unlock()
		output := result.(*appHostingRPCOutput)
		output.Present = true
		output.Result = "RPC request successful"
	}
	return nil
}

func pathBase(s string) string { return path.Base(s) }
func (f *fakeNetworkClient) Get(_ context.Context, path string, result any, _ func([]byte, any) error) error {
	if strings.HasPrefix(path, standardFilesystemPath) {
		f.mu.Lock()
		h := f.filesystemHook
		if h != nil {
			f.mu.Unlock()
			return h(path, result)
		}
		if _, ok := result.(*standardFilesystemInventory); ok {
			f.mu.Unlock()
			return json.Unmarshal([]byte(`{"Cisco-IOS-XE-platform-software-oper:q-filesystem":[{"fru":"fru-rp","slot":0,"bay":0,"chassis":-1,"partitions":[{"name":"flash:","is-writable":true}]}]}`), result)
		}
		name := strings.Split(strings.Split(path, "/partition-content=")[1], "?")[0]
		name, _ = url.PathUnescape(name)
		exists := f.stageFiles[name]
		f.mu.Unlock()
		if !exists {
			return &common.RESTCONFError{StatusCode: 404, ErrorTags: []string{"invalid-value"}}
		}
		b, _ := json.Marshal(map[string]any{"Cisco-IOS-XE-platform-software-oper:partition-content": []map[string]string{{"full-path": name, "type": "file"}}})
		return json.Unmarshal(b, result)
	}
	f.mu.Lock()
	h := f.getHook
	f.mu.Unlock()
	if h != nil {
		return h(path, result)
	}
	return nil
}

func (f *fakeNetworkClient) Patch(_ context.Context, path string, payload any, _ func(any) ([]byte, error)) error {
	f.mu.Lock()
	h := f.patchHook
	f.mu.Unlock()
	if h != nil {
		return h(path, payload)
	}
	return nil
}

func (f *fakeNetworkClient) Put(_ context.Context, path string, payload any, _ func(any) ([]byte, error)) error {
	f.mu.Lock()
	h := f.putHook
	f.mu.Unlock()
	if h != nil {
		return h(path, payload)
	}
	return nil
}

func (f *fakeNetworkClient) Delete(_ context.Context, path string) error {
	f.mu.Lock()
	h := f.deleteHook
	f.mu.Unlock()
	if h != nil {
		return h(path)
	}
	return nil
}

func TestImageReferenceForLogRedactsURLCredentials(t *testing.T) {
	const raw = "https://registry-user:registry-password@registry.example.com/apps/hello.tar?token=signed-secret#fragment"
	got := imageReferenceForLog(raw)
	if got != "https://registry.example.com/apps/hello.tar" {
		t.Fatalf("imageReferenceForLog()=%q", got)
	}
	for _, secret := range []string{"registry-user", "registry-password", "signed-secret", "fragment"} {
		if strings.Contains(got, secret) {
			t.Fatalf("redacted image reference contains %q: %q", secret, got)
		}
	}
	if got := imageReferenceForLog("flash:/hello.tar"); got != "flash:/hello.tar" {
		t.Fatalf("local image reference=%q, want unchanged", got)
	}
	if got := imageReferenceForLog("FTP://registry-user:registry-password@registry.example.com/apps/hello.tar?token=signed-secret#fragment"); got != "ftp://registry.example.com/apps/hello.tar" {
		t.Fatalf("non-HTTP URL reference=%q, want credentials and query removed", got)
	}
	if got := imageReferenceForLog("ftp:registry-user:registry-password@registry.example.com/apps/hello.tar?token=signed-secret"); got != "<redacted-image-reference>" {
		t.Fatalf("opaque credentialed URL reference=%q, want placeholder", got)
	}
	if got := imageReferenceForLog("flash:/hello.tar?token=signed-secret#fragment"); got != "flash:/hello.tar" {
		t.Fatalf("local reference query redaction=%q", got)
	}
	for _, unsafe := range []string{
		"flash:/hello.tar\nlevel=error msg=forged",
		"flash:/hello.tar\rforged",
		"flash:/hello.tar\x1b[31m",
	} {
		if got := imageReferenceForLog(unsafe); got != "<redacted-image-reference>" {
			t.Fatalf("control-bearing image reference=%q, want placeholder", got)
		}
	}
}

func TestRESTCONFDataExistsRequiresConflictStatus(t *testing.T) {
	serviceUnavailable := &common.RESTCONFError{
		StatusCode: 503,
		Status:     "503 Service Unavailable",
		ErrorTags:  []string{"data-exists"},
	}
	if isRESTCONFDataExists(serviceUnavailable) {
		t.Fatal("503 data-exists error was treated as an idempotent conflict")
	}
	conflict := &common.RESTCONFError{
		StatusCode: 409,
		Status:     "409 Conflict",
		ErrorTags:  []string{"data-exists"},
	}
	if !isRESTCONFDataExists(conflict) {
		t.Fatal("409 data-exists error was not recognized")
	}
}

func TestCopyRPCDoesNotExposeImagePullSecretCredentials(t *testing.T) {
	const (
		username   = "registry-user-sentinel"
		password   = "registry-password-sentinel"
		queryToken = "signed-query-sentinel"
		destToken  = "destination-log-injection-sentinel"
	)
	source := "https://" + username + ":" + password + "@registry.example.com/apps/hello.tar?token=" + queryToken
	destination := "flash:/hello.tar\r" + destToken
	payloadObserved := false
	driver := &XEDriver{client: &fakeNetworkClient{postHook: func(_ string, payload any) error {
		outer, ok := payload.(map[string]interface{})
		if !ok {
			t.Fatalf("copy payload type=%T", payload)
		}
		copyInput, ok := outer["Cisco-IOS-XE-rpc:copy"].(map[string]string)
		if !ok {
			t.Fatalf("copy payload body=%#v", outer)
		}
		payloadObserved = copyInput["source-drop-node-name"] == source &&
			copyInput["destination-drop-node-name"] == destination
		return errors.New("device rejected copy")
	}}}

	var logs bytes.Buffer
	backend := siruplogrus.New()
	backend.SetOutput(&logs)
	backend.SetLevel(siruplogrus.DebugLevel)
	ctx := vklog.WithLogger(context.Background(), vklogrus.FromLogrus(siruplogrus.NewEntry(backend)))
	err := driver.copyRPC(ctx, source, destination)
	if err == nil {
		t.Fatal("copyRPC succeeded, want error")
	}
	if !payloadObserved {
		t.Fatal("copyRPC test did not observe credentialed source in the device request payload")
	}
	combined := err.Error() + "\n" + logs.String()
	for _, secret := range []string{username, password, queryToken, destToken} {
		if strings.Contains(combined, secret) {
			t.Fatalf("copyRPC error/logs exposed %q: %s", secret, combined)
		}
	}
}

func TestCreateAppHostingAppPullingEventRedactsImageCredentials(t *testing.T) {
	const (
		username = "event-user-sentinel"
		password = "event-password-sentinel"
		token    = "event-query-sentinel"
	)
	image := "https://" + username + ":" + password + "@registry.example.com/apps/hello.tar?token=" + token
	driver := newTestDriver(&fakeNetworkClient{getHook: func(_ string, result any) error {
		root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
		if !ok {
			t.Fatalf("unexpected GET result type %T", result)
		}
		*root = *operResponse("test-app", "RUNNING")
		return nil
	}})
	recorder := record.NewFakeRecorder(10)
	driver.SetEventRecorder(recorder)
	appConfig := minimalAppConfig(image, v1.PullAlways, time.Second)
	appConfig.Metadata.Pod = &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "test-pod", Namespace: "default"}}

	if err := driver.CreateAppHostingApp(context.Background(), appConfig); err != nil {
		t.Fatalf("CreateAppHostingApp: %v", err)
	}
	select {
	case event := <-recorder.Events:
		if !strings.Contains(event, "Pulling image https://registry.example.com/apps/hello.tar") {
			t.Fatalf("unexpected Pulling event: %q", event)
		}
		for _, secret := range []string{username, password, token} {
			if strings.Contains(event, secret) {
				t.Fatalf("Pulling event exposed %q: %q", secret, event)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Pulling event")
	}
}

type fakeSecretNamespaceLister struct {
	secrets map[string]*v1.Secret
}

func (f *fakeSecretNamespaceLister) List(_ labels.Selector) ([]*v1.Secret, error) {
	out := make([]*v1.Secret, 0, len(f.secrets))
	for _, s := range f.secrets {
		out = append(out, s)
	}
	return out, nil
}

func (f *fakeSecretNamespaceLister) Get(name string) (*v1.Secret, error) {
	s, ok := f.secrets[name]
	if !ok {
		return nil, errors.New("not found")
	}
	return s, nil
}

// fakeSecretNamespaceLister implements corev1listers.SecretNamespaceLister
var _ corev1listers.SecretNamespaceLister = (*fakeSecretNamespaceLister)(nil)

// operResponse builds a minimal oper-data struct with the given app name and state.
func operResponse(appName, state string) *Cisco_IOS_XEAppHostingOper_AppHostingOperData {
	root := &Cisco_IOS_XEAppHostingOper_AppHostingOperData{
		App: map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App{
			appName: {
				Name: ygot.String(appName),
				Details: &Cisco_IOS_XEAppHostingOper_AppHostingOperData_App_Details{
					State: ygot.String(state),
				},
			},
		},
	}
	return root
}

// minimalAppConfig returns a stripped-down AppHostingConfig suitable for tests.
func minimalAppConfig(imagePath string, policy v1.PullPolicy, timeout time.Duration) *AppHostingConfig {
	appName := "test-app"
	apps := &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps{}
	gapp, _ := apps.NewApp(appName)
	trueVal := true
	gapp.Start = &trueVal

	return &AppHostingConfig{
		Metadata: AppHostingMetadata{
			AppName:       appName,
			ContainerName: "ctr",
			PodName:       "test-pod",
			PodNamespace:  "default",
			PodUID:        "test-uid",
		},
		Spec: AppHostingSpec{
			ImagePath:       imagePath,
			DesiredState:    AppDesiredStateRunning,
			DeviceConfig:    apps,
			ImagePullPolicy: policy,
			PackageTimeout:  timeout,
		},
		Status: AppHostingStatus{Phase: AppPhaseConverging},
	}
}

// newTestDriver returns a driver wired up to the given fake client.
func newTestDriver(fc *fakeNetworkClient) *XEDriver {
	return &XEDriver{
		client:         fc,
		recoveringPods: make(map[string]bool),
	}
}

func TestAppHostingRPCWireContractAndResult(t *testing.T) {
	fc := &fakeNetworkClient{postWithResultHook: func(path string, payload, result any) error {
		if path != appHostingRPCPath {
			t.Fatalf("path=%q, want %q", path, appHostingRPCPath)
		}
		outer, ok := payload.(map[string]any)
		if !ok || len(outer) != 1 {
			t.Fatalf("payload=%#v, want one namespaced RPC root", payload)
		}
		input, ok := outer["Cisco-IOS-XE-rpc:app-hosting"].(map[string]any)
		if !ok {
			t.Fatalf("payload=%#v, missing app-hosting RPC root", payload)
		}
		activate, ok := input["activate"].(map[string]string)
		if !ok || activate["appid"] != "test-app" {
			t.Fatalf("activate input=%#v", input["activate"])
		}
		response := result.(*appHostingRPCOutput)
		response.Result = "test-app activated successfullyCurrent state is: ACTIVATED"
		response.Present = true
		return nil
	}}

	if err := newTestDriver(fc).ActivateApp(context.Background(), "test-app"); err != nil {
		t.Fatalf("ActivateApp: %v", err)
	}
}

func TestAppHostingRPCExplicitRejectionOmitsDeviceResult(t *testing.T) {
	const sentinel = "rpc-result-secret-sentinel"
	fc := &fakeNetworkClient{postWithResultHook: func(_ string, _, result any) error {
		response := result.(*appHostingRPCOutput)
		response.Result = "% Error: rejected " + sentinel
		response.Present = true
		return nil
	}}
	err := newTestDriver(fc).ActivateApp(context.Background(), "test-app")
	if err == nil {
		t.Fatal("ActivateApp succeeded after explicit device rejection")
	}
	if common.IsRESTCONFMutationAmbiguous(err) {
		t.Fatalf("explicit device rejection was classified as ambiguous: %v", err)
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Fatalf("error exposed device result: %v", err)
	}
}

func TestAppHostingRPCDoesNotClassifyEchoedPathAsFailure(t *testing.T) {
	fc := &fakeNetworkClient{postWithResultHook: func(_ string, _, result any) error {
		response := result.(*appHostingRPCOutput)
		response.Result = "Installing package 'flash:/failure-analysis.tar' for 'test-app'. Use 'show app-hosting list' for progress."
		response.Present = true
		return nil
	}}
	if err := newTestDriver(fc).InstallApp(context.Background(), "test-app", "flash:/failure-analysis.tar"); err != nil {
		t.Fatalf("InstallApp rejected a successful result containing an operator-controlled path: %v", err)
	}
}

func TestAppHostingLifecycleResultMatches(t *testing.T) {
	tests := []struct {
		name        string
		operation   string
		appID       string
		packagePath string
		result      string
		want        bool
	}{
		{name: "install queued", operation: "install", appID: "app1", packagePath: "flash:/app.tar", result: "Installing package 'flash:/app.tar' for 'app1'. Use 'show app-hosting list' for progress.", want: true},
		{name: "install queued normalizes slash", operation: "install", appID: "app1", packagePath: "flash:app.tar", result: "Installing package 'flash:/app.tar' for 'app1'. Use 'show app-hosting list' for progress.", want: true},
		{name: "install completed", operation: "install", appID: "app1", packagePath: "flash:/app.tar", result: "app1 installed successfullyCurrent state is: DEPLOYED", want: true},
		{name: "activate concatenated", operation: "activate", appID: "app1", result: "app1 activated successfullyCurrent state is: ACTIVATED", want: true},
		{name: "activate newline", operation: "activate", appID: "app1", result: "app1 activated successfully\nCurrent state is: ACTIVATED", want: true},
		{name: "activate stopped", operation: "activate", appID: "app1", result: "app1 activated successfullyCurrent state is: STOPPED", want: true},
		{name: "start", operation: "start", appID: "app1", result: "app1 started successfullyCurrent state is: RUNNING", want: true},
		{name: "stop", operation: "stop", appID: "app1", result: "app1 stopped successfullyCurrent state is: STOPPED", want: true},
		{name: "deactivate", operation: "deactivate", appID: "app1", result: "app1 deactivated successfullyCurrent state is: DEPLOYED", want: true},
		{name: "uninstall", operation: "uninstall", appID: "app1", result: "Uninstalling 'app1'. Use 'show app-hosting list' for progress.", want: true},
		{name: "wrong app", operation: "activate", appID: "app1", result: "app2 activated successfullyCurrent state is: ACTIVATED"},
		{name: "wrong package", operation: "install", appID: "app1", packagePath: "flash:/app.tar", result: "Installing package 'flash:/other.tar' for 'app1'. Use 'show app-hosting list' for progress."},
		{name: "wrong state", operation: "activate", appID: "app1", result: "app1 activated successfullyCurrent state is: RUNNING"},
		{name: "generic success", operation: "activate", appID: "app1", result: "RPC request successful"},
		{name: "non action", operation: "activate", appID: "app1", result: "No action is taken"},
		{name: "error", operation: "activate", appID: "app1", result: "% Error: rejected"},
		{name: "success with suffix", operation: "activate", appID: "app1", result: "app1 activated successfullyCurrent state is: ACTIVATED error follows"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := appHostingLifecycleResultMatches(tc.operation, tc.appID, tc.packagePath, tc.result); got != tc.want {
				t.Errorf("appHostingLifecycleResultMatches(%q, %q, %q, %q)=%v, want %v", tc.operation, tc.appID, tc.packagePath, tc.result, got, tc.want)
			}
		})
	}
}

func TestAppHostingRPCEmptySuccessResponseIsAmbiguous(t *testing.T) {
	fc := &fakeNetworkClient{postWithResultHook: func(_ string, _, _ any) error { return nil }}
	err := newTestDriver(fc).ActivateApp(context.Background(), "test-app")
	if !common.IsRESTCONFMutationAmbiguous(err) {
		t.Fatalf("ActivateApp error=%v, want mutation ambiguity", err)
	}
}

func TestAppHostingRPCUnrecognizedSuccessResponseIsAmbiguous(t *testing.T) {
	const sentinel = "unrecognized-result-sentinel"
	fc := &fakeNetworkClient{postWithResultHook: func(_ string, _, result any) error {
		response := result.(*appHostingRPCOutput)
		response.Result = "RPC request successful " + sentinel
		response.Present = true
		return nil
	}}
	err := newTestDriver(fc).ActivateApp(context.Background(), "test-app")
	if !common.IsRESTCONFMutationAmbiguous(err) {
		t.Fatalf("ActivateApp error=%v, want mutation ambiguity", err)
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Fatalf("error exposed device result: %v", err)
	}
}

func TestDecodeAppHostingRPCOutput(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    string
		present bool
		wantErr bool
	}{
		{name: "no content", body: "", present: false},
		{name: "canonical", body: `{"Cisco-IOS-XE-rpc:output":{"result":" accepted ","future":"value"}}`, want: "accepted", present: true},
		{name: "unexpected sibling", body: `{"Cisco-IOS-XE-rpc:output":{"result":"accepted"},"unexpected":{}}`, wantErr: true},
		{name: "malformed", body: `{`, wantErr: true},
		{name: "wrong envelope", body: `{"output":{"result":"accepted"}}`, wantErr: true},
		{name: "missing result", body: `{"Cisco-IOS-XE-rpc:output":{}}`, wantErr: true},
		{name: "null result", body: `{"Cisco-IOS-XE-rpc:output":{"result":null}}`, wantErr: true},
		{name: "numeric result", body: `{"Cisco-IOS-XE-rpc:output":{"result":3}}`, wantErr: true},
		{name: "blank result", body: `{"Cisco-IOS-XE-rpc:output":{"result":"  "}}`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got appHostingRPCOutput
			err := decodeAppHostingRPCOutput([]byte(tc.body), &got)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v, wantErr=%v", err, tc.wantErr)
			}
			if got.Result != tc.want || got.Present != tc.present {
				t.Fatalf("output=%#v, want result=%q present=%v", got, tc.want, tc.present)
			}
		})
	}
}

func TestActivateAndStartWaitsForActivatedBeforeStart(t *testing.T) {
	state := "DEPLOYED"
	activateRequested := false
	activatedObserved := false
	var order []string

	fc := &fakeNetworkClient{}
	fc.postHook = func(_ string, payload any) error {
		request := payload.(map[string]interface{})
		switch {
		case request["activate"] != nil:
			order = append(order, "activate")
			activateRequested = true
		case request["start"] != nil:
			if !activatedObserved {
				return errors.New("start sent before ACTIVATED was observed")
			}
			order = append(order, "start")
			state = "RUNNING"
		}
		return nil
	}
	fc.getHook = func(_ string, result any) error {
		if activateRequested && state == "DEPLOYED" {
			state = "ACTIVATED"
		}
		if state == "ACTIVATED" {
			activatedObserved = true
		}
		order = append(order, "observe:"+state)
		*result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("test-app", state)
		return nil
	}

	d := newTestDriver(fc)
	if err := d.activateAndStart(context.Background(), minimalAppConfig("flash:app.tar", v1.PullIfNotPresent, time.Second), time.Second); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(order, ","), "activate,observe:ACTIVATED,start,observe:RUNNING"; got != want {
		t.Fatalf("lifecycle order = %q, want %q", got, want)
	}
}

func TestActivateAndStartAcceptsObservedStoppedBeforeStart(t *testing.T) {
	state := "DEPLOYED"
	var order []string

	fc := &fakeNetworkClient{}
	fc.postHook = func(_ string, payload any) error {
		request := payload.(map[string]interface{})
		switch {
		case request["activate"] != nil:
			order = append(order, "activate")
			state = "STOPPED"
		case request["start"] != nil:
			order = append(order, "start")
			state = "RUNNING"
		}
		return nil
	}
	fc.getHook = func(_ string, result any) error {
		order = append(order, "observe:"+state)
		*result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("test-app", state)
		return nil
	}

	d := newTestDriver(fc)
	if err := d.activateAndStart(context.Background(), minimalAppConfig("flash:app.tar", v1.PullIfNotPresent, time.Second), time.Second); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(order, ","), "activate,observe:STOPPED,start,observe:RUNNING"; got != want {
		t.Fatalf("lifecycle order = %q, want %q", got, want)
	}
}

func TestActivateAndStartDoesNotStartBeforeActivated(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	startCalls := 0
	fc := &fakeNetworkClient{
		postHook: func(_ string, payload any) error {
			if request := payload.(map[string]interface{}); request["start"] != nil {
				startCalls++
			}
			return nil
		},
		getHook: func(_ string, result any) error {
			*result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("test-app", "DEPLOYED")
			cancel()
			return nil
		},
	}

	d := newTestDriver(fc)
	err := d.activateAndStart(ctx, minimalAppConfig("flash:app.tar", v1.PullIfNotPresent, time.Second), time.Second)
	if err == nil || !strings.Contains(err.Error(), "did not reach ACTIVATED") {
		t.Fatalf("activateAndStart error = %v, want ACTIVATED wait failure", err)
	}
	if startCalls != 0 {
		t.Fatalf("start calls = %d, want 0", startCalls)
	}
}

// ── Auth unit tests ───────────────────────────────────────────────────────────

func TestAuthFromSecret_Token(t *testing.T) {
	secret := &v1.Secret{Data: map[string][]byte{"token": []byte("mytoken")}}
	auth, err := authFromSecret(secret, "https://registry.example.com/package.tar")
	if err != nil || auth == nil || auth.Token != "mytoken" {
		t.Errorf("expected token=mytoken, got %+v, err=%v", auth, err)
	}
}

func TestAuthFromSecret_DockerConfigJSON_UsernamePassword(t *testing.T) {
	dcj := map[string]any{
		"auths": map[string]any{
			"registry.example.com": map[string]any{
				"username": "user",
				"password": "pass",
			},
		},
	}
	raw, _ := json.Marshal(dcj)
	secret := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "reg"},
		Data:       map[string][]byte{".dockerconfigjson": raw},
	}
	auth, err := authFromSecret(secret, "https://registry.example.com/package.tar")
	if err != nil || auth == nil || auth.Username != "user" || auth.Password != "pass" {
		t.Errorf("expected user/pass, got %+v, err=%v", auth, err)
	}
}

func TestAuthFromSecret_DockerConfigJSON_AuthField(t *testing.T) {
	encoded := "dXNlcjpwYXNz" // base64("user:pass")
	dcj := map[string]any{
		"auths": map[string]any{
			"registry.example.com": map[string]any{"auth": encoded},
		},
	}
	raw, _ := json.Marshal(dcj)
	secret := &v1.Secret{Data: map[string][]byte{".dockerconfigjson": raw}}
	auth, err := authFromSecret(secret, "https://registry.example.com/package.tar")
	if err != nil || auth == nil || auth.Username != "user" || auth.Password != "pass" {
		t.Errorf("expected user/pass from auth field, got %+v, err=%v", auth, err)
	}
}

func TestAuthFromSecret_DockerConfigJSON_IdentityTokenPreferred(t *testing.T) {
	dcj := map[string]any{
		"auths": map[string]any{
			"registry.example.com": map[string]any{
				"username":      "user",
				"password":      "pass",
				"identitytoken": "idtoken",
			},
		},
	}
	raw, _ := json.Marshal(dcj)
	secret := &v1.Secret{Data: map[string][]byte{".dockerconfigjson": raw}}
	auth, err := authFromSecret(secret, "https://registry.example.com/package.tar")
	if err != nil || auth == nil || auth.Token != "idtoken" {
		t.Errorf("expected identity token preferred, got %+v, err=%v", auth, err)
	}
}

func TestPullSecretCredentialsMatchDestination(t *testing.T) {
	for _, test := range []struct {
		name, key, source string
		match             bool
	}{
		{"same-host", "registry.example.com", "https://registry.example.com/package.tar", true},
		{"hostname-case", "REGISTRY.EXAMPLE.COM", "https://registry.example.com/package.tar", true},
		{"wrong-host", "registry.example.com", "https://untrusted.example.net/package.tar", false},
		{"host-suffix", "registry.example.com", "https://registry.example.com.untrusted.net/package.tar", false},
		{"matching-port", "registry.example.com:5443", "https://registry.example.com:5443/package.tar", true},
		{"different-port", "registry.example.com:5443", "https://registry.example.com:8443/package.tar", false},
		{"unspecified-port", "registry.example.com", "https://registry.example.com:5443/package.tar", false},
		{"explicit-default-port", "registry.example.com:443", "https://registry.example.com/package.tar", false},
		{"ipv6", "[2001:db8::1]:5443", "https://[2001:db8::1]:5443/package.tar", true},
		{"ipv6-other-port", "[2001:db8::1]:5443", "https://[2001:db8::1]:8443/package.tar", false},
		{"https-key-over-http", "https://registry.example.com", "http://registry.example.com/package.tar", false},
		{"http-key-over-https", "http://registry.example.com", "https://registry.example.com/package.tar", false},
		{"schemeless-http", "registry.example.com", "http://registry.example.com/package.tar", true},
		{"path-prefix", "https://registry.example.com/team", "https://registry.example.com/team/package.tar", true},
		{"path-equal", "registry.example.com/team/", "https://registry.example.com/team", true},
		{"path-sibling", "registry.example.com/team", "https://registry.example.com/team-other/package.tar", false},
		{"path-case", "registry.example.com/Team", "https://registry.example.com/team/package.tar", false},
		{"dot-traversal", "registry.example.com/team", "https://registry.example.com/team/../private.tar", false},
		{"escaped-traversal", "registry.example.com/team", "https://registry.example.com/team/%2e%2e/private.tar", false},
		{"escaped-separator", "registry.example.com/team", "https://registry.example.com/team%2fprivate.tar", false},
		{"escaped-key", "registry.example.com/team%2fprivate", "https://registry.example.com/team/private/package.tar", false},
		{"backslash", "registry.example.com/team", "https://registry.example.com/team/..\\private.tar", false},
		{"duplicate-slash", "registry.example.com/team", "https://registry.example.com/team//private.tar", false},
		{"key-with-userinfo", "https://user@registry.example.com", "https://registry.example.com/package.tar", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"auths": map[string]any{test.key: map[string]string{"username": "scoped-user", "password": "scoped-password"}}})
			if err != nil {
				t.Fatal(err)
			}
			driver := &XEDriver{}
			driver.rememberPodResourceListers("apps", &fakeSecretNamespaceLister{secrets: map[string]*v1.Secret{
				"pull": {ObjectMeta: metav1.ObjectMeta{Name: "pull", Namespace: "apps"}, Data: map[string][]byte{v1.DockerConfigJsonKey: raw}},
			}}, nil)
			got, err := driver.maybeAddAuthToURL(testCtx(), test.source, "apps", []v1.LocalObjectReference{{Name: "pull"}})
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := url.Parse(got)
			if err != nil {
				t.Fatal(err)
			}
			if !test.match {
				if got != test.source || parsed.User != nil {
					t.Fatal("credentials were sent outside their configured destination scope")
				}
				return
			}
			if parsed.User == nil {
				t.Fatal("matching destination did not receive credentials")
			}
			password, _ := parsed.User.Password()
			if parsed.User.Username() != "scoped-user" || password != "scoped-password" {
				t.Fatal("matching destination received incorrect credentials")
			}
		})
	}
}

func TestPullSecretCredentialsChooseMostSpecificDeterministicScope(t *testing.T) {
	raw, err := json.Marshal(map[string]any{"auths": map[string]any{
		"untrusted.example.net":                      map[string]string{"username": "foreign", "password": "foreign"},
		"registry.example.com":                       map[string]string{"username": "host", "password": "host"},
		"registry.example.com/team":                  map[string]string{"username": "team", "password": "team"},
		"registry.example.com/team/releases":         map[string]string{"username": "schemeless", "password": "schemeless"},
		"https://registry.example.com/team/releases": map[string]string{"username": "specific", "password": "specific"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	secret := &v1.Secret{Data: map[string][]byte{v1.DockerConfigJsonKey: raw}}
	for i := 0; i < 20; i++ {
		auth, err := authFromSecret(secret, "https://registry.example.com/team/releases/package.tar")
		if err != nil || auth == nil || auth.Username != "specific" {
			t.Fatalf("credential selection was not deterministic and most-specific: %v", err)
		}
	}
}

func TestPullSecretCredentialsPreserveExplicitURLAndTokenBehavior(t *testing.T) {
	explicit := "https://explicit:keep@packages.example.com/package.tar"
	if got, err := (&XEDriver{}).maybeAddAuthToURL(testCtx(), explicit, "", []v1.LocalObjectReference{{Name: "unused"}}); err != nil || got != explicit {
		t.Fatalf("explicit URL credentials were changed or unused Secrets were required: %v", err)
	}
	for _, data := range []map[string][]byte{
		{"token": []byte("top-level-token")},
		{v1.DockerConfigJsonKey: []byte(`{"auths":{"packages.example.com":{"identitytoken":"identity-token","username":"ignored","password":"ignored"}}}`)},
	} {
		driver := &XEDriver{}
		driver.rememberPodResourceListers("apps", &fakeSecretNamespaceLister{secrets: map[string]*v1.Secret{
			"pull": {ObjectMeta: metav1.ObjectMeta{Name: "pull", Namespace: "apps"}, Data: data},
		}}, nil)
		source := "https://packages.example.com/package.tar"
		if got, err := driver.maybeAddAuthToURL(testCtx(), source, "apps", []v1.LocalObjectReference{{Name: "pull"}}); err != nil || got != source {
			t.Fatalf("token credentials were unexpectedly embedded in URL: %v", err)
		}
	}
}

func TestPullSecretResolutionFailuresPreserveFallback(t *testing.T) {
	const source = "https://packages.example.com/package.tar"
	for _, test := range []struct {
		name     string
		refs     []v1.LocalObjectReference
		wantAuth bool
		wantErr  bool
	}{
		{name: "missing", refs: []v1.LocalObjectReference{{Name: "missing"}}, wantErr: true},
		{name: "malformed", refs: []v1.LocalObjectReference{{Name: "malformed"}}, wantErr: true},
		{name: "missing-and-unmatched", refs: []v1.LocalObjectReference{{Name: "missing"}, {Name: "unmatched"}}, wantErr: true},
		{name: "malformed-and-unmatched", refs: []v1.LocalObjectReference{{Name: "malformed"}, {Name: "unmatched"}}, wantErr: true},
		{name: "unmatched-is-anonymous", refs: []v1.LocalObjectReference{{Name: "unmatched"}}},
		{name: "later-matching-secret", refs: []v1.LocalObjectReference{{Name: "missing"}, {Name: "malformed"}, {Name: "valid"}}, wantAuth: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			driver := newTestDriver(&fakeNetworkClient{postHook: func(string, any) error {
				t.Fatal("credential resolution failure reached a device mutation RPC")
				return nil
			}})
			driver.rememberPodResourceListers("apps", &fakeSecretNamespaceLister{secrets: map[string]*v1.Secret{
				"malformed": {ObjectMeta: metav1.ObjectMeta{Name: "malformed", Namespace: "apps"}, Data: map[string][]byte{v1.DockerConfigJsonKey: []byte(`{"auths":`)}},
				"unmatched": {ObjectMeta: metav1.ObjectMeta{Name: "unmatched", Namespace: "apps"}, Data: map[string][]byte{v1.DockerConfigJsonKey: []byte(`{"auths":{"other.example.com":{"username":"foreign","password":"foreign"}}}`)}},
				"valid":     {ObjectMeta: metav1.ObjectMeta{Name: "valid", Namespace: "apps"}, Data: map[string][]byte{v1.DockerConfigJsonKey: []byte(`{"auths":{"packages.example.com":{"username":"scoped","password":"private"}}}`)}},
			}}, nil)
			got, err := driver.maybeAddAuthToURL(testCtx(), source, "apps", test.refs)
			if (err != nil) != test.wantErr {
				t.Fatalf("credential resolution error = %v, wantErr %t", err, test.wantErr)
			}
			if test.wantErr {
				if err.Error() != "unable to resolve imagePullSecrets" || got != source {
					t.Fatal("credential resolution did not return the unchanged URL and a redacted error")
				}
				app := minimalAppConfig(source, v1.PullAlways, time.Second)
				app.Metadata.PodNamespace = "apps"
				app.Spec.ImagePullSecrets = test.refs
				app.Spec.PackageDest = "flash:/test-package.tar"
				if _, err := driver.stageStandardPackage(testCtx(), app, nil); err == nil {
					t.Fatal("staging ignored unavailable pull credentials")
				}
				return
			}
			if test.wantAuth {
				if got != "https://scoped:private@packages.example.com/package.tar" {
					t.Fatal("an earlier failed Secret prevented a later usable credential")
				}
			} else if got != source {
				t.Fatal("an unmatched credential changed an anonymous package URL")
			}
		})
	}
}

func TestRestconfUnmarshallerDecodesIOSXE2601AppHostingOperFields(t *testing.T) {
	d := &XEDriver{}
	var root Cisco_IOS_XEAppHostingOper_AppHostingOperData
	raw := []byte(`{
		"Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data": {
			"app-globals": {
				"iox-enabled": true,
				"iox-version": "26.01",
				"iox-dir": "flash:/iox",
				"iox-dockerd-status": "iox-stat-run",
				"iox-caf-health": "ioxcaf-stat-stbl",
				"iox-app-sign-verify": "iox-app-sign-stat-en"
			}
		}
	}`)

	if err := d.getRestconfUnmarshaller()(raw, &root); err != nil {
		t.Fatalf("unmarshal IOS XE 26.01 app-hosting oper fields: %v", err)
	}
	if root.AppGlobals == nil || root.AppGlobals.IoxEnabled == nil || !*root.AppGlobals.IoxEnabled {
		t.Fatalf("expected known iox-enabled field to be preserved, got %#v", root.AppGlobals)
	}
	if root.AppGlobals.IoxVersion == nil || *root.AppGlobals.IoxVersion != "26.01" {
		got := "<nil>"
		if root.AppGlobals.IoxVersion != nil {
			got = *root.AppGlobals.IoxVersion
		}
		t.Fatalf("IoxVersion=%q, want 26.01", got)
	}
	if root.AppGlobals.IoxDir == nil || *root.AppGlobals.IoxDir != "flash:/iox" {
		got := "<nil>"
		if root.AppGlobals.IoxDir != nil {
			got = *root.AppGlobals.IoxDir
		}
		t.Fatalf("IoxDir=%q, want flash:/iox", got)
	}
	if got := root.AppGlobals.IoxDockerdStatus; got != Cisco_IOS_XEAppHostingOper_IoxRunStatus_iox_stat_run {
		t.Fatalf("IoxDockerdStatus=%v, want iox-stat-run", got)
	}
	if got := root.AppGlobals.IoxCafHealth; got != Cisco_IOS_XEAppHostingOper_IoxHealthStatus_ioxcaf_stat_stbl {
		t.Fatalf("IoxCafHealth=%v, want ioxcaf-stat-stbl", got)
	}
	if got := root.AppGlobals.IoxAppSignVerify; got != Cisco_IOS_XEAppHostingOper_IoxAppSignStatus_iox_app_sign_stat_en {
		t.Fatalf("IoxAppSignVerify=%v, want iox-app-sign-stat-en", got)
	}
}

// ── Install / recovery integration tests ─────────────────────────────────────

func TestCreateAppHostingApp_StagedSinglePhaseSucceeds(t *testing.T) {
	fc := &fakeNetworkClient{
		getHook: func(_ string, result any) error {
			root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
			if !ok {
				return nil
			}
			*root = *operResponse("test-app", "RUNNING")
			return nil
		},
	}
	d := newTestDriver(fc)
	cfg := minimalAppConfig("http://registry.example.com/app.tar", v1.PullIfNotPresent, 200*time.Millisecond)

	if err := d.CreateAppHostingApp(context.Background(), cfg); err != nil {
		t.Errorf("expected success after staged install, got: %v", err)
	}
	if d.isPodRecovering("test-uid") {
		t.Error("pod should not be marked recovering after staged install")
	}
}

func TestCreateAppHostingApp_PolicyNeverRejectsRemoteBeforeDeviceAccess(t *testing.T) {
	for _, source := range []string{"http://registry.example.com/app.tar", "https://registry.example.com/app.tar", "ftp://registry.example.com/app.tar", "tftp://registry.example.com/app.tar", "scp://registry.example.com/app.tar"} {
		t.Run(source, func(t *testing.T) {
			// A nil client makes any accidental remote access fail the test.
			d := newTestDriver(nil)
			cfg := minimalAppConfig(source, v1.PullNever, time.Second)
			if err := d.CreateAppHostingApp(context.Background(), cfg); err == nil {
				t.Fatal("remote package accepted with PullNever")
			}
			if d.isPodRecovering("test-uid") {
				t.Fatal("pod marked recovering despite rejected transfer")
			}
		})
	}
}

func TestCreateAppHostingApp_CopyFailure(t *testing.T) {
	copyErr := errors.New("network unreachable")
	fc := &fakeNetworkClient{
		getHook: func(_ string, result any) error { return nil }, // empty → timeout
		postHook: func(path string, _ any) error {
			if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
				return copyErr
			}
			return nil
		},
	}
	d := newTestDriver(fc)
	cfg := minimalDockerResourceConfig("http://registry.example.com/app.tar", v1.PullAlways, 50*time.Millisecond)

	err := d.CreateAppHostingApp(context.Background(), cfg)
	if err == nil {
		t.Error("expected error when copy RPC fails")
	}
	if d.isPodRecovering("test-uid") {
		t.Error("recovering flag should be cleared after failure")
	}
}

func TestCreateAppHostingApp_CopyThenLocalInstall(t *testing.T) {
	// stage 0 → no staged package; copy must run before any install
	// stage 1 → DEPLOYED after the successful copy and local install
	// stage 2 → ACTIVATED (after ActivateApp)
	// stage 3 → RUNNING (after StartApp)
	var (
		mu    sync.Mutex
		stage int
	)

	copyPath := "/restconf/operations/Cisco-IOS-XE-rpc:copy"
	rpcPath := "/restconf/operations/Cisco-IOS-XE-rpc:app-hosting"

	fc := &fakeNetworkClient{}

	fc.postHook = func(path string, payload any) error {
		mu.Lock()
		defer mu.Unlock()
		if path == copyPath {
			stage = 1
		} else if path == rpcPath && stage >= 1 {
			// Distinguish install RPC (stays stage 1) from activate/start.
			m, ok := payload.(map[string]interface{})
			if ok {
				if _, isActivate := m["activate"]; isActivate {
					stage = 2
				}
				if _, isStart := m["start"]; isStart {
					stage = 3
				}
			}
		}
		return nil
	}

	fc.getHook = func(_ string, result any) error {
		root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
		if !ok {
			return nil
		}
		mu.Lock()
		s := stage
		mu.Unlock()
		switch s {
		case 1:
			*root = *operResponse("test-app", "DEPLOYED")
		case 2:
			*root = *operResponse("test-app", "ACTIVATED")
		case 3:
			*root = *operResponse("test-app", "RUNNING")
		}
		return nil
	}

	d := newTestDriver(fc)
	cfg := minimalDockerResourceConfig("http://registry.example.com/app.tar", v1.PullAlways, 50*time.Millisecond)

	if err := d.CreateAppHostingApp(context.Background(), cfg); err != nil {
		t.Errorf("expected success via staged copy, got: %v", err)
	}

	mu.Lock()
	finalStage := stage
	mu.Unlock()
	if finalStage < 3 {
		t.Errorf("expected to reach stage 3 (copy + activate/start), got stage %d", finalStage)
	}
	if d.isPodRecovering("test-uid") {
		t.Error("pod should not be marked recovering after successful staged install")
	}
}

// ── DockerResource (two-phase) tests ─────────────────────────────────────────

func minimalDockerResourceConfig(imagePath string, policy v1.PullPolicy, timeout time.Duration) *AppHostingConfig {
	cfg := minimalAppConfig(imagePath, policy, timeout)
	cfg.Spec.RequiresTwoPhaseStart = true
	gapp := cfg.Spec.DeviceConfig.App["test-app"]
	falseVal := false
	gapp.Start = &falseVal
	return cfg
}

func TestCreateAppHostingApp_DockerResource_FlashImage(t *testing.T) {
	// DockerResource + flash path: wait DEPLOYED → ActivateApp → wait ACTIVATED → StartApp → RUNNING
	var (
		mu        sync.Mutex
		rpcOrder  []string
		activated bool
		started   bool
	)
	rpcPath := "/restconf/operations/Cisco-IOS-XE-rpc:app-hosting"

	fc := &fakeNetworkClient{}
	fc.postHook = func(path string, payload any) error {
		mu.Lock()
		defer mu.Unlock()
		if path == rpcPath {
			m, ok := payload.(map[string]interface{})
			if ok {
				if _, isActivate := m["activate"]; isActivate {
					rpcOrder = append(rpcOrder, "activate")
					activated = true
				}
				if _, isStart := m["start"]; isStart {
					rpcOrder = append(rpcOrder, "start")
					started = true
				}
			}
		}
		return nil
	}
	fc.getHook = func(_ string, result any) error {
		root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
		if !ok {
			return nil
		}
		mu.Lock()
		a, s := activated, started
		mu.Unlock()
		if !a {
			*root = *operResponse("test-app", "DEPLOYED")
		} else if !s {
			*root = *operResponse("test-app", "ACTIVATED")
		} else {
			*root = *operResponse("test-app", "RUNNING")
		}
		return nil
	}

	d := newTestDriver(fc)
	cfg := minimalDockerResourceConfig("flash:app.tar", v1.PullIfNotPresent, 200*time.Millisecond)

	if err := d.CreateAppHostingApp(context.Background(), cfg); err != nil {
		t.Errorf("expected success, got: %v", err)
	}

	mu.Lock()
	order := rpcOrder
	mu.Unlock()
	if len(order) < 2 || order[0] != "activate" || order[1] != "start" {
		t.Errorf("expected RPC order [activate, start], got %v", order)
	}
}

func TestCreateAppHostingApp_ConfigAlreadyExistsActivatedStartsAndWaits(t *testing.T) {
	var (
		mu      sync.Mutex
		started bool
	)
	cfgPath := "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data/apps"
	rpcPath := "/restconf/operations/Cisco-IOS-XE-rpc:app-hosting"

	fc := &fakeNetworkClient{}
	fc.postHook = func(path string, payload any) error {
		mu.Lock()
		defer mu.Unlock()
		if path == cfgPath {
			return errors.New(`request failed with status 409 Conflict: {"ietf-restconf:errors":{"error":[{"error-tag":"data-exists"}]}}`)
		}
		if path == rpcPath {
			if m, ok := payload.(map[string]interface{}); ok {
				if _, isStart := m["start"]; isStart {
					started = true
				}
			}
		}
		return nil
	}
	fc.getHook = func(_ string, result any) error {
		root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
		if !ok {
			return nil
		}
		mu.Lock()
		s := started
		mu.Unlock()
		if s {
			*root = *operResponse("test-app", "RUNNING")
		} else {
			*root = *operResponse("test-app", "ACTIVATED")
		}
		return nil
	}

	d := newTestDriver(fc)
	cfg := minimalDockerResourceConfig("flash:app.tar", v1.PullIfNotPresent, 200*time.Millisecond)

	if err := d.CreateAppHostingApp(context.Background(), cfg); err != nil {
		t.Fatalf("CreateAppHostingApp: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !started {
		t.Fatal("expected existing ACTIVATED app to be started")
	}
}

func TestCreateAppHostingApp_ConfigAlreadyExistsFailsClosedWithoutValidState(t *testing.T) {
	tests := []struct {
		name    string
		getHook func(string, any) error
	}{
		{
			name:    "observation error",
			getHook: func(string, any) error { return errors.New("temporary oper-data failure") },
		},
		{
			name: "unsupported present state",
			getHook: func(_ string, result any) error {
				result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData).App = map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App{
					"test-app": makeOperData("UNKNOWN"),
				}
				return nil
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lifecyclePosts := 0
			fc := &fakeNetworkClient{
				getHook: tc.getHook,
				postHook: func(path string, _ any) error {
					if path == "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data/apps" {
						return &common.RESTCONFError{StatusCode: http.StatusConflict, Status: "409 Conflict", ErrorTags: []string{"data-exists"}}
					}
					lifecyclePosts++
					return nil
				},
			}
			d := newTestDriver(fc)
			cfg := minimalDockerResourceConfig("flash:app.tar", v1.PullIfNotPresent, 200*time.Millisecond)
			if err := d.CreateAppHostingApp(context.Background(), cfg); err == nil {
				t.Fatal("CreateAppHostingApp succeeded without a safe existing-app observation")
			}
			if lifecyclePosts != 0 {
				t.Fatalf("lifecycle POST count=%d, want 0", lifecyclePosts)
			}
		})
	}
}

func TestCreateAppHostingApp_DockerResource_StagedSuccess(t *testing.T) {
	// DockerResource + HTTP: copy → local install → DEPLOYED → activate → start → RUNNING
	var (
		mu        sync.Mutex
		rpcOrder  []string
		activated bool
		started   bool
	)
	rpcPath := "/restconf/operations/Cisco-IOS-XE-rpc:app-hosting"

	fc := &fakeNetworkClient{}
	fc.postHook = func(path string, payload any) error {
		mu.Lock()
		defer mu.Unlock()
		if path == rpcPath {
			m, ok := payload.(map[string]interface{})
			if ok {
				if _, isActivate := m["activate"]; isActivate {
					rpcOrder = append(rpcOrder, "activate")
					activated = true
				}
				if _, isStart := m["start"]; isStart {
					rpcOrder = append(rpcOrder, "start")
					started = true
				}
			}
		}
		return nil
	}
	fc.getHook = func(_ string, result any) error {
		root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
		if !ok {
			return nil
		}
		mu.Lock()
		a, s := activated, started
		mu.Unlock()
		if !a {
			*root = *operResponse("test-app", "DEPLOYED")
		} else if !s {
			*root = *operResponse("test-app", "ACTIVATED")
		} else {
			*root = *operResponse("test-app", "RUNNING")
		}
		return nil
	}

	d := newTestDriver(fc)
	cfg := minimalDockerResourceConfig("http://registry.example.com/app.tar", v1.PullAlways, 200*time.Millisecond)

	if err := d.CreateAppHostingApp(context.Background(), cfg); err != nil {
		t.Errorf("expected success, got: %v", err)
	}

	mu.Lock()
	order := rpcOrder
	mu.Unlock()
	if len(order) < 2 || order[0] != "activate" || order[1] != "start" {
		t.Errorf("expected RPC order [activate, start], got %v", order)
	}
}

func TestCreateAppHostingApp_DockerResource_CopyThenLocalInstall(t *testing.T) {
	// DockerResource + HTTP: stage successfully before local install and explicit activation/start
	var (
		mu    sync.Mutex
		stage int // 0=empty, 1=DEPLOYED (after copy), 2=ACTIVATED, 3=RUNNING
	)

	copyPath := "/restconf/operations/Cisco-IOS-XE-rpc:copy"
	rpcPath := "/restconf/operations/Cisco-IOS-XE-rpc:app-hosting"

	fc := &fakeNetworkClient{}
	fc.postHook = func(path string, payload any) error {
		mu.Lock()
		defer mu.Unlock()
		if path == copyPath {
			stage = 1
		} else if path == rpcPath && stage >= 1 {
			m, ok := payload.(map[string]interface{})
			if ok {
				if _, isActivate := m["activate"]; isActivate {
					stage = 2
				}
				if _, isStart := m["start"]; isStart {
					stage = 3
				}
			}
		}
		return nil
	}
	fc.getHook = func(_ string, result any) error {
		root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
		if !ok {
			return nil
		}
		mu.Lock()
		s := stage
		mu.Unlock()
		switch s {
		case 1:
			*root = *operResponse("test-app", "DEPLOYED")
		case 2:
			*root = *operResponse("test-app", "ACTIVATED")
		case 3:
			*root = *operResponse("test-app", "RUNNING")
		}
		return nil
	}

	d := newTestDriver(fc)
	cfg := minimalDockerResourceConfig("http://registry.example.com/app.tar", v1.PullAlways, 50*time.Millisecond)

	if err := d.CreateAppHostingApp(context.Background(), cfg); err != nil {
		t.Errorf("expected success via staged DockerResource install, got: %v", err)
	}

	mu.Lock()
	finalStage := stage
	mu.Unlock()
	if finalStage < 3 {
		t.Errorf("expected stage 3, got %d", finalStage)
	}
	if d.isPodRecovering("test-uid") {
		t.Error("recovering flag should be cleared")
	}
}

func TestCreateAppHostingApp_DockerResource_MultiContainer(t *testing.T) {
	// Verifies two containers in a pod both go through activate→start
	var (
		mu       sync.Mutex
		rpcOrder []string
	)
	rpcPath := "/restconf/operations/Cisco-IOS-XE-rpc:app-hosting"

	fc := &fakeNetworkClient{}
	fc.postHook = func(path string, payload any) error {
		mu.Lock()
		defer mu.Unlock()
		if path == rpcPath {
			m, ok := payload.(map[string]interface{})
			if ok {
				if _, isActivate := m["activate"]; isActivate {
					rpcOrder = append(rpcOrder, "activate")
				}
				if _, isStart := m["start"]; isStart {
					rpcOrder = append(rpcOrder, "start")
				}
			}
		}
		return nil
	}
	fc.getHook = func(_ string, result any) error {
		root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
		if !ok {
			return nil
		}
		mu.Lock()
		activateCount, startCount := 0, 0
		for _, op := range rpcOrder {
			if op == "activate" {
				activateCount++
			} else if op == "start" {
				startCount++
			}
		}
		mu.Unlock()
		if activateCount == 0 {
			*root = *operResponse("test-app", "DEPLOYED")
		} else if startCount == 0 {
			*root = *operResponse("test-app", "ACTIVATED")
		} else {
			*root = *operResponse("test-app", "RUNNING")
		}
		return nil
	}

	d := newTestDriver(fc)

	cfg1 := minimalDockerResourceConfig("flash:app1.tar", v1.PullIfNotPresent, 200*time.Millisecond)
	cfg2 := minimalDockerResourceConfig("flash:app2.tar", v1.PullIfNotPresent, 200*time.Millisecond)

	if err := d.CreateAppHostingApp(context.Background(), cfg1); err != nil {
		t.Fatalf("container 1: %v", err)
	}

	mu.Lock()
	rpcOrder = nil
	mu.Unlock()

	if err := d.CreateAppHostingApp(context.Background(), cfg2); err != nil {
		t.Fatalf("container 2: %v", err)
	}

	mu.Lock()
	order := rpcOrder
	mu.Unlock()
	if len(order) < 2 || order[0] != "activate" || order[1] != "start" {
		t.Errorf("container 2: expected RPC order [activate, start], got %v", order)
	}
}
