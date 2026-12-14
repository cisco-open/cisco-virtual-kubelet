// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"strings"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

func recordUID(n string) string    { return "38ea32a7-1530-468c-a947-00000000000" + n }
func recordDigest(n string) string { return strings.Repeat(n, 64) }
func recordMeta(name, n string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, UID: types.UID(recordUID(n)), Finalizers: []string{RetainFinalizer}}
}
func recordProfile() WorkloadIdentityProfile {
	return WorkloadIdentityProfile{ObjectMeta: recordMeta("pilot-profile", "1"), Spec: WorkloadIdentityProfileSpec{
		Revision: 1, NamespaceUID: recordUID("2"), ServiceAccountUID: recordUID("3"),
		SPIFFEID: "spiffe://cvk.example/workload/api", PlatformProfile: "iosxe-pilot-v1",
		Artifacts:             ArtifactDigests{recordDigest("a"), recordDigest("b"), recordDigest("c"), recordDigest("d")},
		ReferencePolicySHA256: recordDigest("e"), PeerSPIFFEIDs: []string{"spiffe://cvk.example/workload/client"}, MaxTTLSeconds: 120,
	}}
}
func recordEnrollment() DeviceIdentityEnrollment {
	return DeviceIdentityEnrollment{ObjectMeta: recordMeta("pilot-device", "8"), Spec: DeviceIdentityEnrollmentSpec{
		ClusterUID: recordUID("4"), DeviceRef: NamespacedObjectReference{Namespace: "devices", Name: "pilot", UID: types.UID(recordUID("6"))},
		NodeRef: ObjectReference{Name: "virtual-node", UID: types.UID(recordUID("7"))}, Epoch: 1, PlatformProfile: "iosxe-pilot-v1",
		ManagementEndpoint: "https://device.example:8443/iox/api/v2", ManagementTrustSHA256: recordDigest("a"), SUDISHA256: recordDigest("b"), ReferencePolicySHA256: recordDigest("e"),
	}}
}
func recordBinding(t *testing.T) WorkloadIdentityBinding {
	t.Helper()
	p := recordProfile()
	policy, err := p.Contract()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := policy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	e := recordEnrollment()
	b := workloadidentity.Binding{Version: workloadidentity.Version, ProfileUID: policy.UID, ProfileRevision: policy.Revision, ProfileSHA256: hash,
		SPIFFEID: policy.SPIFFEID, PlatformProfile: policy.PlatformProfile, Artifacts: policy.Artifacts, ReferencePolicySHA256: policy.ReferencePolicySHA256,
		Placement: workloadidentity.Placement{ClusterUID: recordUID("4"), NamespaceUID: policy.NamespaceUID, ServiceAccountUID: policy.ServiceAccountUID, PodUID: recordUID("5"),
			ContainerName: "app", ContainerIndex: 0, CiscoDeviceUID: recordUID("6"), NodeUID: recordUID("7"), DeviceEnrollmentUID: string(e.UID), DeviceEnrollmentEpoch: 1, PlacementRevision: 1, AppLocator: "uid-c0"},
		ActivationEpoch: 1, RuntimeIncarnation: "trusted-incarnation", ProcessInstance: recordDigest("1"), Generation: 1, CSRSHA256: recordDigest("2"), SPKISHA256: recordDigest("3"), AuthorizedAt: 1800000000, NotAfter: 1800000120,
	}
	data, err := b.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	digest, err := b.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return WorkloadIdentityBinding{ObjectMeta: recordMeta("pilot-binding", "9"), Spec: WorkloadIdentityBindingSpec{
		ProfileRef: ObjectReference{Name: p.Name, UID: p.UID}, EnrollmentRef: ObjectReference{Name: e.Name, UID: e.UID}, ContractJSON: string(data), SHA256: digest,
	}}
}

func TestProfileIdentityComesFromAPIAssignedUID(t *testing.T) {
	p := recordProfile()
	before, err := p.Contract()
	if err != nil {
		t.Fatal(err)
	}
	if before.UID != string(p.UID) {
		t.Fatal("profile UID was not server identity")
	}
	p.UID = types.UID(recordUID("9"))
	after, err := p.Contract()
	if err != nil {
		t.Fatal(err)
	}
	h1, _ := before.Digest()
	h2, _ := after.Digest()
	if h1 == h2 {
		t.Fatal("recreated profile inherited prior identity")
	}
	after.PeerSPIFFEIDs[0] = "spiffe://cvk.example/changed"
	if p.Spec.PeerSPIFFEIDs[0] != before.PeerSPIFFEIDs[0] {
		t.Fatal("contract exposed mutable policy slice")
	}
	p.Spec.PeerSPIFFEIDs = []string{}
	if _, err := p.Contract(); err != nil {
		t.Fatalf("explicit deny-all rejected: %v", err)
	}
	p.Spec.PeerSPIFFEIDs = nil
	if _, err := p.Contract(); err == nil {
		t.Fatal("missing peer policy accepted")
	}
}

func TestProtectedRecordEnvelopeRejectsUnboundIdentity(t *testing.T) {
	for name, change := range map[string]func(*metav1.ObjectMeta){
		"name in UID":          func(m *metav1.ObjectMeta) { m.UID = "pilot-profile" },
		"missing retain fence": func(m *metav1.ObjectMeta) { m.Finalizers = nil },
		"foreign finalizer":    func(m *metav1.ObjectMeta) { m.Finalizers = append(m.Finalizers, "other.example/finalizer") },
		"namespaced record":    func(m *metav1.ObjectMeta) { m.Namespace = "tenant" },
		"owner garbage collection": func(m *metav1.ObjectMeta) {
			m.OwnerReferences = []metav1.OwnerReference{{UID: types.UID(recordUID("2"))}}
		},
		"deleting": func(m *metav1.ObjectMeta) { now := metav1.Now(); m.DeletionTimestamp = &now },
	} {
		t.Run(name, func(t *testing.T) {
			p := recordProfile()
			change(&p.ObjectMeta)
			if _, err := p.Contract(); err != ErrInvalidRecord {
				t.Fatalf("invalid metadata accepted: %v", err)
			}
		})
	}
}

func TestEnrollmentIntentRequiresPinnedHTTPSAndPublicDigests(t *testing.T) {
	for _, endpoint := range []string{"http://device.example", "https://user:password@device.example", "https://device.example?a=b", "https://device.example#x", "https://device.example:0", "https://device.example:65536", "https://device.example:0443", "https://device.example:", "https://.", "https://-", "https://DEVICE.example", "https://device.example/a%2fb", "https://device.example/with space"} {
		t.Run(endpoint, func(t *testing.T) {
			e := recordEnrollment()
			e.Spec.ManagementEndpoint = endpoint
			if e.Validate() != ErrInvalidRecord {
				t.Fatal("invalid management intent accepted")
			}
		})
	}
	e := recordEnrollment()
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
	e.Spec.SUDISHA256 = strings.Repeat("0", 64)
	if e.Validate() != ErrInvalidRecord {
		t.Fatal("zero public identity digest accepted")
	}
}

func TestBindingRequiresCanonicalContractAndActualReferenceUIDs(t *testing.T) {
	good := recordBinding(t)
	if _, err := good.Contract(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*WorkloadIdentityBinding){
		"profile replacement":    func(r *WorkloadIdentityBinding) { r.Spec.ProfileRef.UID = types.UID(recordUID("7")) },
		"enrollment replacement": func(r *WorkloadIdentityBinding) { r.Spec.EnrollmentRef.UID = types.UID(recordUID("7")) },
		"wrong digest":           func(r *WorkloadIdentityBinding) { r.Spec.SHA256 = recordDigest("f") },
		"unknown contract field": func(r *WorkloadIdentityBinding) {
			r.Spec.ContractJSON = strings.Replace(r.Spec.ContractJSON, "{", "{\"unknown\":true,", 1)
		},
		"noncanonical encoding": func(r *WorkloadIdentityBinding) { r.Spec.ContractJSON = " " + r.Spec.ContractJSON },
		"duplicate contract key": func(r *WorkloadIdentityBinding) {
			r.Spec.ContractJSON = strings.Replace(r.Spec.ContractJSON, `"generation":1`, `"generation":1,"generation":1`, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := good.DeepCopy()
			change(r)
			if _, err := r.Contract(); err != ErrInvalidRecord {
				t.Fatalf("invalid binding accepted: %v", err)
			}
		})
	}
}

func TestRecordSchemeAndDeepCopies(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"DeviceIdentityEnrollment", "WorkloadIdentityProfile", "WorkloadIdentityBinding", "WorkloadIdentityGeneration"} {
		for _, suffix := range []string{"", "List"} {
			if _, err := scheme.New(GroupVersion.WithKind(kind + suffix)); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := recordProfile()
	copy := p.DeepCopy()
	copy.Finalizers[0] = "changed"
	copy.Spec.PeerSPIFFEIDs[0] = "changed"
	if p.Finalizers[0] != RetainFinalizer || p.Spec.PeerSPIFFEIDs[0] == "changed" {
		t.Fatal("deep copy aliases protected record")
	}
}
