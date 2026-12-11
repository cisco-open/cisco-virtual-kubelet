// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package iosxe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/appartifact"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/openconfig/ygot/ygot"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestVerifiedResourcesRemainNamespaceScopedAfterRestart(t *testing.T) {
	ctx := context.Background()
	secrets, configs := namespaceResourceFixtures(t)
	resolver, image, descriptorDigest, sourceImage := verifiedNamespaceResolver(t)
	pods := []*v1.Pod{namespaceResourcePod("tenant-a"), namespaceResourcePod("tenant-b")}
	for _, pod := range pods {
		pod.Spec.Containers[0].Image = image
		pod.Spec.ImagePullSecrets = nil // Verified resolves signed package metadata independently.
		pod.Annotations = map[string]string{
			appartifact.BindingAnnotation: `{"alpha":{"descriptorDigest":"` + descriptorDigest + `"}}`,
		}
	}
	kube := fake.NewClientset(&v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "journal", Namespace: "operators"}})
	journal := appartifact.Journal{Maps: kube.CoreV1().ConfigMaps("operators"), Name: "journal"}
	client := &fakeNetworkClient{
		getHook: func(_ string, result any) error {
			oper, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData)
			if !ok {
				t.Fatalf("healthy Verified status read unexpected type %T", result)
			}
			oper.App = make(map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App)
			for _, pod := range pods {
				id := common.GenerateContainerAppIDs(pod)["alpha"]
				oper.App[id] = operResponse(id, "RUNNING").App[id]
			}
			return nil
		},
		postHook: func(string, any) error {
			t.Fatal("healthy Verified namespace recovery mutated device configuration")
			return nil
		},
		postWithResultHook: func(string, any, any) error {
			t.Fatal("healthy Verified namespace recovery sent a lifecycle RPC")
			return nil
		},
	}
	newDriver := func() *XEDriver {
		return &XEDriver{
			config: &v1alpha1.DeviceSpec{Address: "192.0.2.1"},
			client: client,
			verified: &VerifiedRuntime{
				Resolver: resolver, Journal: journal, Delivery: &checksumTestDelivery{},
			},
		}
	}
	driver := newDriver()
	identities := make(map[string]string)
	configBytes := make(map[string]string)
	for _, pod := range pods {
		// Seed the durable identities through the original namespaced callback
		// inputs. Compare exact config bytes against resolved literal entries,
		// so the namespace fix cannot silently alter legitimate Verified hashes.
		driver.verified.mu.Lock()
		apps, artifacts, err := driver.prepareVerifiedAppsLocked(ctx, pod, secrets.Secrets(pod.Namespace), configs.ConfigMaps(pod.Namespace))
		driver.verified.mu.Unlock()
		if err != nil || len(apps) != 1 {
			t.Fatalf("prepare %s callback: apps=%d error=%v", pod.Namespace, len(apps), err)
		}
		literal := pod.DeepCopy()
		literal.Spec.Containers[0].Env = []v1.EnvVar{
			{Name: "PASSWORD", Value: pod.Namespace + "-private"},
			{Name: "SETTING", Value: pod.Namespace + "-config"},
		}
		expected, err := driver.ConvertPodToAppConfigs(literal)
		if err != nil {
			t.Fatal(err)
		}
		for _, app := range expected[0].Spec.DeviceConfig.App {
			app.Start = ygot.Bool(false)
		}
		wantConfig, err := json.Marshal(expected[0].Spec.DeviceConfig)
		if err != nil {
			t.Fatal(err)
		}
		identity, encoded, err := driver.verifiedIdentity(&apps[0], artifacts["alpha"])
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != string(wantConfig) {
			t.Fatalf("%s environment differs from its own literal resource values", pod.Namespace)
		}
		if strings.Contains(string(encoded), standardImageIdentityLabel) {
			t.Fatal("Standard image binding changed Verified configuration identity")
		}
		identities[pod.Namespace], configBytes[pod.Namespace] = identity, string(encoded)
		entry := "app-" + appartifact.Digest([]byte(apps[0].AppName()))[7:]
		_, version, err := journal.Load(ctx, entry)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Save(ctx, entry, version, appartifact.Installation{Identity: identity, Phase: "running", SourceImage: sourceImage}); err != nil {
			t.Fatal(err)
		}
	}
	if identities["tenant-a"] == identities["tenant-b"] {
		t.Fatal("distinct Pod incarnations and namespace resource values share a Verified identity")
	}
	// An incorrectly wired callback must reject a foreign namespace's objects,
	// rather than creating a legitimate-looking hash from the wrong credentials.
	miswired := newDriver()
	miswired.verified.mu.Lock()
	_, _, err := miswired.prepareVerifiedAppsLocked(ctx, pods[0], secrets.Secrets("tenant-b"), configs.ConfigMaps("tenant-b"))
	miswired.verified.mu.Unlock()
	if err == nil {
		t.Fatal("Verified preparation accepted another namespace's resource listers")
	}
	if strings.Contains(err.Error(), "tenant-b-private") || strings.Contains(err.Error(), "tenant-b-config") {
		t.Fatal("namespace rejection exposed another namespace's resource values")
	}
	// This fresh driver has received no DeployPod callback. Its first work is
	// informer-based recovery, interleaved B/A/B/A with identical resource names.
	restarted := newDriver()
	restarted.SetPodResourceListers(secrets, configs)
	restarted.SetMaintenanceMutationGuard(func(context.Context) (context.Context, func(error), error) {
		t.Fatal("healthy Verified status acquired a write fence after namespace recovery")
		return nil, nil, nil
	})
	for _, pod := range []*v1.Pod{pods[1], pods[0], pods[1], pods[0]} {
		restarted.verified.mu.Lock()
		apps, artifacts, err := restarted.prepareVerifiedAppsLocked(ctx, pod, nil, nil)
		restarted.verified.mu.Unlock()
		if err != nil || len(apps) != 1 {
			t.Fatalf("prepare %s after restart: apps=%d error=%v", pod.Namespace, len(apps), err)
		}
		identity, encoded, err := restarted.verifiedIdentity(&apps[0], artifacts["alpha"])
		if err != nil || identity != identities[pod.Namespace] || string(encoded) != configBytes[pod.Namespace] {
			t.Fatalf("%s Verified identity changed after another namespace/restart: %v", pod.Namespace, err)
		}
		status, err := restarted.verifiedPodStatus(ctx, pod)
		if err != nil || status.Status.Phase != v1.PodRunning || len(status.Status.ContainerStatuses) != 1 ||
			!status.Status.ContainerStatuses[0].Ready || status.Status.ContainerStatuses[0].ImageID != sourceImage {
			t.Fatalf("%s healthy journal did not survive namespace recovery: status=%+v error=%v", pod.Namespace, status, err)
		}
	}
}

func verifiedNamespaceResolver(t *testing.T) (*appartifact.Resolver, string, string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	public := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	manifest := appartifact.Digest([]byte("namespace-fixture-manifest"))
	descriptor := appartifact.Descriptor{
		APIVersion: appartifact.APIVersion, Kind: "AppHostingArtifact", CreatedAt: "2026-11-02T00:00:00Z",
		Source: appartifact.Source{
			Registry: "registry.example.test", Repository: "alpha", RequestedDigest: manifest, ManifestDigest: manifest,
			ConfigDigest: appartifact.Digest([]byte("config")), Platform: appartifact.Platform{OS: "linux", Architecture: "amd64"},
		},
		Package:    appartifact.Package{Format: "docker-save-v1", MediaType: "application/x-tar", Digest: appartifact.Digest([]byte("package")), SizeBytes: 7},
		Producer:   appartifact.Producer{Name: "fixture", Version: "1", BuildDigest: appartifact.Digest([]byte("build")), RecipeDigest: appartifact.Digest([]byte("recipe"))},
		Provenance: appartifact.Evidence{Digest: appartifact.Digest([]byte("provenance")), MediaType: "application/vnd.in-toto+json"},
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	signature, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := json.Marshal(map[string]any{
		"mediaType":            "application/vnd.dev.sigstore.bundle.v0.3+json",
		"verificationMaterial": map[string]any{"publicKey": map[string]string{"hint": "fixture"}},
		"messageSignature": map[string]any{
			"messageDigest": map[string]string{"algorithm": "SHA2_256", "digest": base64.StdEncoding.EncodeToString(sum[:])},
			"signature":     base64.StdEncoding.EncodeToString(signature),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".sigstore.json"):
			_, _ = w.Write(bundle)
		case strings.HasSuffix(r.URL.Path, ".json"):
			_, _ = w.Write(raw)
		default:
			t.Error("healthy Verified namespace recovery downloaded a package")
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	resolver, err := appartifact.NewResolver(appartifact.Config{
		Origin: server.URL, ProducerPublicKeys: []string{public}, Platform: descriptor.Source.Platform,
		TLSConfig: &tls.Config{RootCAs: roots},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(resolver.CloseIdleConnections)
	image := server.URL + "/v1/packages/sha256/" + descriptor.Package.Digest[7:] + "/package.tar"
	return resolver, image, appartifact.Digest(raw), "fixture@" + manifest
}
