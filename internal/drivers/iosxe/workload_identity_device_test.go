// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build lab

package iosxe

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ciscov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/provider"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	"github.com/virtual-kubelet/virtual-kubelet/errdefs"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// TestWorkloadIdentityDeviceSelectionGuard is an explicitly opted-in, read-only
// negative test. It exercises the real provider and IOS XE driver with a live
// authenticated transport. It does not create Kubernetes objects, install apps,
// issue credentials, or qualify enrollment. Every device mutation is blocked
// independently of the guard being tested.
//
// Invoke only this test with -tags lab and CVK_RUN_WORKLOAD_IDENTITY_DEVICE=1.
// CVK_WORKLOAD_IDENTITY_DEVICE_PROFILE points to a mode-0600 JSON file containing
// address, username, password, caFile and leafSHA256. The qualified target is
// 10.1.1.1:443, with the explicitly pinned legacy certificate lacking a SAN.
func TestWorkloadIdentityDeviceSelectionGuard(t *testing.T) {
	if os.Getenv("CVK_RUN_WORKLOAD_IDENTITY_DEVICE") != "1" {
		t.Skip("requires explicit read-only device qualification opt-in")
	}
	var profile struct {
		Address    string `json:"address"`
		Username   string `json:"username"`
		Password   string `json:"password"`
		CAFile     string `json:"caFile"`
		LeafSHA256 string `json:"leafSHA256"`
	}
	profilePath := os.Getenv("CVK_WORKLOAD_IDENTITY_DEVICE_PROFILE")
	info, err := os.Lstat(profilePath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 16*1024 {
		t.Fatal("requires a private regular mode-0600 connection profile")
	}
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal("connection profile unreadable")
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&profile) != nil || profile.Address != "10.1.1.1" || profile.Username == "" || profile.Password == "" {
		t.Fatal("invalid qualified connection profile")
	}
	if decoder.Decode(new(any)) != io.EOF {
		t.Fatal("unexpected trailing connection profile data")
	}
	trustedPEM, err := os.ReadFile(profile.CAFile)
	if err != nil || len(trustedPEM) > 256*1024 {
		t.Fatal("trusted certificate unreadable")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trustedPEM) {
		t.Fatal("trusted certificate invalid")
	}
	pin, err := hex.DecodeString(profile.LeafSHA256)
	if err != nil || len(pin) != sha256.Size {
		t.Fatal("exact trusted leaf pin required")
	}
	// This explicit test-only profile replaces hostname verification with exact
	// prior trust plus full chain/time/server-auth checks. It is not a fallback
	// for invalid TLS and does not change the production transport defaults.
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} // #nosec G402 -- verified below before credentials are sent
	tlsConfig.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("TLS peer missing")
		}
		leaf := cs.PeerCertificates[0]
		sum := sha256.Sum256(leaf.Raw)
		if subtle.ConstantTimeCompare(pin, sum[:]) != 1 {
			return errors.New("TLS pin mismatch")
		}
		for _, extension := range leaf.Extensions {
			if extension.Id.String() == "2.5.29.17" {
				return errors.New("certificate is outside the qualified legacy no-SAN profile")
			}
		}
		intermediates := x509.NewCertPool()
		for _, certificate := range cs.PeerCertificates[1:] {
			intermediates.AddCert(certificate)
		}
		_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates,
			CurrentTime: time.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
		if err != nil {
			return errors.New("TLS chain, validity or server-auth check failed")
		}
		return nil
	}
	client := common.NewClientRestconfClient("https://10.1.1.1:443",
		&common.ClientAuth{Username: profile.Username, Password: profile.Password}, tlsConfig, 15*time.Second)
	t.Cleanup(client.HTTPClient.CloseIdleConnections)
	transport := &identityDeviceReadOnlyClient{NetworkClient: client}
	spec := &ciscov1.DeviceSpec{Driver: ciscov1.DeviceDriverXE, Address: profile.Address, Port: 443}
	driver := &XEDriver{config: spec, client: transport}
	driver.marshaller, driver.unmarshaller = driver.getRestconfMarshaller(), driver.getRestconfUnmarshaller()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	before := identityDeviceInventory(t, ctx, driver)
	if len(before) == 0 {
		t.Fatal("qualified lab inventory unexpectedly empty")
	}
	baselineCalls := transport.calls.Load()
	variants := []struct{ name, key, value string }{
		{"profile", workloadidentity.ProfileAnnotation, "approved-pilot"},
		{"empty", workloadidentity.ProfileAnnotation, ""},
		{"unknown-key", workloadidentity.AnnotationPrefix + "future-field", "selected"},
		{"caller-identity", workloadidentity.AnnotationPrefix + "spiffe-id", "spiffe://example.test/forged"},
	}
	for _, variant := range variants {
		t.Run(variant.name, func(t *testing.T) {
			pod := &v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "identity-guard-qualification", Name: "not-created",
				UID: "26e9f15d-3d5d-4c0f-8fd5-f6c217a3b156", Annotations: map[string]string{variant.key: variant.value}},
				Spec: v1.PodSpec{Containers: []v1.Container{{Name: "app", Image: "not-fetched.invalid/guard:never"}}},
				Status: v1.PodStatus{Phase: v1.PodRunning, Conditions: []v1.PodCondition{{Type: v1.PodReady, Status: v1.ConditionTrue}},
					ContainerStatuses: []v1.ContainerStatus{{Name: "app", Ready: true}}}}
			indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
			if err := indexer.Add(pod); err != nil {
				t.Fatal(err)
			}
			p, err := provider.NewAppHostingProvider(ctx, spec,
				nodeutil.ProviderConfig{Pods: corev1listers.NewPodLister(indexer)}, driver, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, operation := range []struct {
				name string
				run  func() error
			}{
				{"provider-create", func() error { return p.CreatePod(ctx, pod) }},
				{"provider-update", func() error { return p.UpdatePod(ctx, pod) }},
				{"provider-get", func() error { _, err := p.GetPod(ctx, pod.Namespace, pod.Name); return err }},
				{"provider-status", func() error {
					status, err := p.GetPodStatus(ctx, pod.Namespace, pod.Name)
					if err != nil {
						return errors.New("selected Pod status was not published")
					}
					if status == nil || status.Phase != v1.PodPending || status.Reason != workloadidentity.ReasonDisabled ||
						status.Message != workloadidentity.ErrDisabled.Error() || len(status.Conditions) != 2 || len(status.ContainerStatuses) != 1 {
						return errors.New("selected Pod status was not replaced with the fixed denial")
					}
					conditions := map[v1.PodConditionType]bool{}
					for _, condition := range status.Conditions {
						if condition.Status != v1.ConditionFalse || condition.Reason != workloadidentity.ReasonDisabled {
							return errors.New("selected Pod retained a ready condition")
						}
						conditions[condition.Type] = true
					}
					container := status.ContainerStatuses[0]
					if !conditions[v1.PodReady] || !conditions[v1.ContainersReady] || container.Ready || container.State.Running != nil ||
						container.State.Waiting == nil || container.State.Waiting.Reason != workloadidentity.ReasonDisabled {
						return errors.New("selected Pod retained container readiness")
					}
					// Successful status publication reports the denial in the Pod
					// status, preventing an old Ready value from surviving.
					return workloadidentity.ErrDisabled
				}},
				{"driver-deploy", func() error { return driver.DeployPod(ctx, pod, nil, nil) }},
				{"driver-update", func() error { return driver.UpdatePod(ctx, pod) }},
				{"driver-status", func() error { _, err := driver.GetPodStatus(ctx, pod); return err }},
				{"driver-transform", func() error { _, err := driver.ConvertPodToAppConfigs(pod); return err }},
				{"driver-start", func() error { return driver.CreateAppHostingApp(ctx, identityDeviceAppConfig(pod)) }},
			} {
				t.Run(operation.name, func(t *testing.T) {
					// VK's InvalidInput wrapper uses the legacy Cause contract,
					// so also verify its public classification and fixed message.
					if err := operation.run(); !errors.Is(err, workloadidentity.ErrDisabled) &&
						!(errdefs.IsInvalidInput(err) && err.Error() == workloadidentity.ErrDisabled.Error()) {
						t.Fatalf("expected fixed workload identity denial; got %v", err)
					}
					if transport.calls.Load() != baselineCalls {
						t.Fatal("denied operation reached device transport")
					}
				})
			}
			t.Run("driver-reconcile", func(t *testing.T) {
				cfg := identityDeviceAppConfig(pod)
				driver.ReconcileApp(ctx, cfg)
				if cfg.Status.Phase != AppPhaseError || !strings.Contains(cfg.Status.Message, workloadidentity.ReasonDisabled) {
					t.Fatal("reconciler did not reject protected selection")
				}
				if transport.calls.Load() != baselineCalls {
					t.Fatal("denied reconciliation reached device transport")
				}
			})
		})
	}
	deniedCalls := transport.calls.Load() - baselineCalls
	after := identityDeviceInventory(t, ctx, driver)
	if !reflect.DeepEqual(before, after) {
		t.Error("device app names/states changed across denied operations")
	}
	if transport.blocked.Load() != 0 || deniedCalls != 0 {
		t.Error("device transport was attempted by rejected operation")
	}
	rawInventory, _ := json.Marshal(before)
	t.Logf("live read-only qualification: apps=%d denied_operations=40 rejected_transport_calls=%d blocked_mutations=%d inventory_sha256=%x",
		len(before), deniedCalls, transport.blocked.Load(), sha256.Sum256(rawInventory))
}

func identityDeviceAppConfig(pod *v1.Pod) *AppHostingConfig {
	return &AppHostingConfig{Metadata: AppHostingMetadata{AppName: "not-created", Pod: pod},
		Spec: AppHostingSpec{DesiredState: AppDesiredStateRunning}}
}

func identityDeviceInventory(t *testing.T, ctx context.Context, driver *XEDriver) map[string]string {
	t.Helper()
	apps, err := driver.GetAppOperationalData(ctx)
	if err != nil {
		t.Fatalf("trusted read-only device inventory failed: %v", err)
	}
	result := make(map[string]string, len(apps))
	for name, app := range apps {
		if app == nil || app.Name == nil || *app.Name != name || app.Details == nil || app.Details.State == nil {
			t.Fatal("incomplete device inventory")
		}
		result[name] = *app.Details.State
	}
	return result
}

type identityDeviceReadOnlyClient struct {
	common.NetworkClient
	calls   atomic.Int64
	blocked atomic.Int64
}

func (c *identityDeviceReadOnlyClient) Get(ctx context.Context, path string, result any, decode func([]byte, any) error) error {
	c.calls.Add(1)
	if path != "/restconf/data/Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data?fields=app" {
		return errors.New("qualification permits only the fixed operational inventory read")
	}
	return c.NetworkClient.Get(ctx, path, result, decode)
}

func (c *identityDeviceReadOnlyClient) deny() error {
	c.calls.Add(1)
	c.blocked.Add(1)
	return errors.New("device mutation blocked by independent qualification transport")
}

func (c *identityDeviceReadOnlyClient) Post(context.Context, string, any, func(any) ([]byte, error)) error {
	return c.deny()
}

func (c *identityDeviceReadOnlyClient) Patch(context.Context, string, any, func(any) ([]byte, error)) error {
	return c.deny()
}

func (c *identityDeviceReadOnlyClient) Put(context.Context, string, any, func(any) ([]byte, error)) error {
	return c.deny()
}

func (c *identityDeviceReadOnlyClient) Delete(context.Context, string) error {
	return c.deny()
}
