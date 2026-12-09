// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workloadidentity

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func testUID(n string) string    { return "e0af6fb0-8d01-4ca0-9e0a-00000000000" + n }
func testDigest(n string) string { return strings.Repeat(n, 64) }

func testProfile() Profile {
	return Profile{
		Version: Version, UID: testUID("1"), Revision: 1,
		NamespaceUID: testUID("2"), ServiceAccountUID: testUID("3"),
		SPIFFEID: "spiffe://cvk.example/workload/api", PlatformProfile: "iosxe-qualified-profile-v1",
		Artifacts:             ArtifactDigests{testDigest("a"), testDigest("b"), testDigest("c"), testDigest("d")},
		ReferencePolicySHA256: testDigest("e"), PeerSPIFFEIDs: []string{"spiffe://cvk.example/workload/client"}, MaxTTLSeconds: 120,
	}
}

func testBinding() Binding {
	p := testProfile()
	profileDigest, _ := p.Digest()
	return Binding{
		Version: Version, ProfileUID: p.UID, ProfileRevision: p.Revision, ProfileSHA256: profileDigest,
		SPIFFEID: p.SPIFFEID, PlatformProfile: p.PlatformProfile,
		Placement: Placement{
			ClusterUID: testUID("4"), NamespaceUID: p.NamespaceUID, ServiceAccountUID: p.ServiceAccountUID,
			PodUID: testUID("5"), ContainerName: "server", ContainerIndex: 0,
			CiscoDeviceUID: testUID("6"), NodeUID: testUID("7"), DeviceEnrollmentUID: testUID("8"),
			DeviceEnrollmentEpoch: 1, PlacementRevision: 1, AppLocator: "cvk-app-uid-c0",
		},
		Artifacts: p.Artifacts, ReferencePolicySHA256: p.ReferencePolicySHA256,
		ActivationEpoch: 1, RuntimeIncarnation: "protected-caf-incarnation-1", ProcessInstance: testDigest("1"),
		Generation: 1, CSRSHA256: testDigest("2"), SPKISHA256: testDigest("3"),
		AuthorizedAt: 1800000000, NotAfter: 1800000120,
	}
}

func TestSelectionAlwaysRejectsReservedClaims(t *testing.T) {
	for _, key := range []string{ProfileAnnotation, AnnotationPrefix + "spiffe-id", AnnotationPrefix + "unknown"} {
		for _, value := range []string{"", "approved-profile", "spiffe://cvk.example/workload/admin", "secret-claim-value"} {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{key: value}}}
			if err := RejectSelection(pod); !errors.Is(err, ErrDisabled) || strings.Contains(err.Error(), value) && value != "" {
				t.Fatalf("reserved claim did not fail with a fixed reason: %v", err)
			}
		}
	}
	for _, pod := range []*corev1.Pod{nil, {}, {ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"example.com/profile": "ordinary", "other-workload-identity.cisco.vk/profile": "ordinary"}}}} {
		if err := RejectSelection(pod); err != nil {
			t.Fatalf("ordinary Pod rejected: %v", err)
		}
	}
	if err := (Config{}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (Config{Enabled: true}).Validate(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("enabled unimplemented feature was accepted: %v", err)
	}
}

func TestCanonicalContractRoundTrip(t *testing.T) {
	p, b := testProfile(), testBinding()
	for _, tc := range []struct {
		name      string
		value     any
		canonical func() ([]byte, error)
		decode    func([]byte) (any, error)
	}{
		{"profile", p, p.Canonical, func(data []byte) (any, error) { return DecodeProfile(data) }},
		{"binding", b, b.Canonical, func(data []byte) (any, error) { return DecodeBinding(data) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canonical, err := tc.canonical()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := tc.decode(canonical)
			if err != nil || !reflect.DeepEqual(decoded, tc.value) {
				t.Fatalf("round trip: %v", err)
			}
			// Object order/whitespace are not identity. Strict decode produces
			// the same typed value; canonical hashing never hashes raw wire JSON.
			var object map[string]any
			if err := json.Unmarshal(canonical, &object); err != nil {
				t.Fatal(err)
			}
			wire, _ := json.MarshalIndent(object, "", "  ")
			decoded, err = tc.decode(wire)
			if err != nil || !reflect.DeepEqual(decoded, tc.value) {
				t.Fatalf("reordered round trip: %v", err)
			}
		})
	}
	profileDigest, _ := p.Digest()
	bindingDigest, _ := b.Digest()
	if profileDigest == bindingDigest || contractDigest("profile", []byte("{}")) == contractDigest("binding", []byte("{}")) {
		t.Fatal("digest lacks domain separation")
	}
	// The fixed digest is a compatibility check for the versioned format.
	const expected = "30f66b5efd4ff318b77ec60a76412a18f84229177b934dbfb86e0f0435ab298e"
	if bindingDigest != expected {
		t.Fatalf("binding encoding changed: got %s", bindingDigest)
	}
}

func TestStrictDecodingRejectsAmbiguousContracts(t *testing.T) {
	b, _ := testBinding().Canonical()
	p, _ := testProfile().Canonical()
	cases := map[string][]byte{
		"unknown":            bytes.Replace(b, []byte(`"version":`), []byte(`"secret":true,"version":`), 1),
		"duplicate":          bytes.Replace(b, []byte(`"generation":1`), []byte(`"generation":1,"generation":2`), 1),
		"escaped duplicate":  bytes.Replace(b, []byte(`"generation":1`), []byte(`"generation":1,"\u0067eneration":1`), 1),
		"case alias":         bytes.Replace(b, []byte(`"podUID":`), []byte(`"PodUID":`), 1),
		"unknown nested":     bytes.Replace(b, []byte(`"podUID":`), []byte(`"podName":"not-an-identity","podUID":`), 1),
		"missing zero field": bytes.Replace(b, []byte(`"containerIndex":0,`), nil, 1),
		"duplicate nested":   bytes.Replace(b, []byte(`"containerIndex":0`), []byte(`"containerIndex":0,"containerIndex":0`), 1),
		"null":               bytes.Replace(b, []byte(`"containerIndex":0`), []byte(`"containerIndex":null`), 1),
		"fraction":           bytes.Replace(b, []byte(`"generation":1`), []byte(`"generation":1.0`), 1),
		"exponent":           bytes.Replace(b, []byte(`"generation":1`), []byte(`"generation":1e0`), 1),
		"negative":           bytes.Replace(b, []byte(`"generation":1`), []byte(`"generation":-1`), 1),
		"overflow":           bytes.Replace(b, []byte(`"generation":1`), []byte(`"generation":18446744073709551616`), 1),
		"trailing object":    append(append([]byte{}, b...), []byte(` {}`)...),
		"trailing primitive": append(append([]byte{}, b...), []byte(` true`)...),
		"array root":         append(append([]byte{'['}, b...), ']'),
		"unknown version":    bytes.Replace(b, []byte(Version), []byte("workload-identity.cisco.vk/v2"), 1),
		"invalid UTF8":       append(append([]byte{}, b...), 0xff),
		"size limit":         bytes.Repeat([]byte(" "), maxContractBytes+1),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if value, err := DecodeBinding(data); !errors.Is(err, ErrInvalidContract) || !reflect.DeepEqual(value, Binding{}) {
				t.Fatalf("ambiguous binding accepted: %v", err)
			}
		})
	}
	for _, data := range [][]byte{
		bytes.Replace(p, []byte(`"peerSPIFFEIDs":["spiffe://cvk.example/workload/client"]`), []byte(`"peerSPIFFEIDs":null`), 1),
		bytes.Replace(p, []byte(`"uid":`), []byte(`"uid":"shadow","UID":`), 1),
	} {
		if _, err := DecodeProfile(data); !errors.Is(err, ErrInvalidContract) {
			t.Fatalf("ambiguous profile accepted: %v", err)
		}
	}
}

func TestContractRejectsNamesAndUnsupportedShapes(t *testing.T) {
	cases := map[string]func(*Binding){
		"namespace name for UID":       func(b *Binding) { b.Placement.NamespaceUID = "default" },
		"service account name for UID": func(b *Binding) { b.Placement.ServiceAccountUID = "default" },
		"pod name for UID":             func(b *Binding) { b.Placement.PodUID = "my-pod" },
		"device name for UID":          func(b *Binding) { b.Placement.CiscoDeviceUID = "lab-101" },
		"virtual node name for UID":    func(b *Binding) { b.Placement.NodeUID = "virtual-node" },
		"cluster context for UID":      func(b *Binding) { b.Placement.ClusterUID = "ubuntu12" },
		"empty enrollment UID":         func(b *Binding) { b.Placement.DeviceEnrollmentUID = "" },
		"uppercase UID":                func(b *Binding) { b.Placement.PodUID = strings.ToUpper(b.Placement.PodUID) },
		"zero UID":                     func(b *Binding) { b.Placement.PodUID = "00000000-0000-0000-0000-000000000000" },
		"multiple containers":          func(b *Binding) { b.Placement.ContainerIndex = 1 },
		"missing epoch":                func(b *Binding) { b.ActivationEpoch = 0 },
		"missing generation":           func(b *Binding) { b.Generation = 0 },
		"missing process":              func(b *Binding) { b.ProcessInstance = "" },
		"zero key digest":              func(b *Binding) { b.SPKISHA256 = strings.Repeat("0", 64) },
		"image tag for digest":         func(b *Binding) { b.Artifacts.SourceImageSHA256 = "app:latest" },
		"uppercase digest":             func(b *Binding) { b.Artifacts.ArchiveSHA256 = strings.Repeat("A", 64) },
		"empty interval":               func(b *Binding) { b.NotAfter = b.AuthorizedAt },
		"negative interval":            func(b *Binding) { b.NotAfter = b.AuthorizedAt - 1 },
		"timestamp overflow":           func(b *Binding) { b.NotAfter = 253402300800 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			b := testBinding()
			mutate(&b)
			if !errors.Is(b.Validate(), ErrInvalidContract) {
				t.Fatal("invalid binding accepted")
			}
			if _, err := b.Digest(); err == nil {
				t.Fatal("invalid binding hashed")
			}
		})
	}
}

func TestExactSPIFFEIDs(t *testing.T) {
	for _, value := range []string{
		"https://cvk.example/workload/api", "spiffe://CVK.example/workload/api", "spiffe://cvk.example", "spiffe://cvk.example/",
		"spiffe://user@cvk.example/a", "spiffe://cvk.example:443/a", "spiffe://cvk.example/a?role=admin", "spiffe://cvk.example/a#fragment",
		"spiffe://cvk.example/a%2fb", "spiffe://cvk.example/a//b", "spiffe://cvk.example/./a", "spiffe://cvk.example/a/..", "spiffe://cvk.example/*",
	} {
		p := testProfile()
		p.SPIFFEID = value
		if err := p.Validate(); err == nil {
			t.Fatalf("ambiguous/unsupported identity accepted: %q", value)
		}
	}
	p := testProfile()
	p.PeerSPIFFEIDs = []string{p.SPIFFEID, p.SPIFFEID}
	if p.Validate() == nil {
		t.Fatal("duplicate peer accepted")
	}
	p.PeerSPIFFEIDs = []string{"spiffe://cvk.example/z", "spiffe://cvk.example/a"}
	if p.Validate() == nil {
		t.Fatal("unsorted peer set accepted")
	}
	p.PeerSPIFFEIDs = []string{}
	if err := p.Validate(); err != nil {
		t.Fatalf("explicit deny-all peer set rejected: %v", err)
	}
}

func TestBindingPolicyComparisonAndAbsoluteDeadline(t *testing.T) {
	p, b := testProfile(), testBinding()
	for _, second := range []int64{b.AuthorizedAt, b.NotAfter - 1} {
		if err := b.CheckProfile(p, time.Unix(second, 0)); err != nil {
			t.Fatal(err)
		}
	}
	for _, second := range []int64{b.AuthorizedAt - 1, b.NotAfter, b.NotAfter + 1} {
		if b.CheckProfile(p, time.Unix(second, 0)) == nil {
			t.Fatal("outside absolute deadline accepted")
		}
	}
	for name, mutate := range map[string]func(*Profile){
		"profile replacement":         func(p *Profile) { p.UID = testUID("9") },
		"policy revision":             func(p *Profile) { p.Revision++ },
		"namespace replacement":       func(p *Profile) { p.NamespaceUID = testUID("9") },
		"service account replacement": func(p *Profile) { p.ServiceAccountUID = testUID("9") },
		"identity":                    func(p *Profile) { p.SPIFFEID += "-other" },
		"platform":                    func(p *Profile) { p.PlatformProfile += "-other" },
		"reference":                   func(p *Profile) { p.ReferencePolicySHA256 = testDigest("f") },
		"artifact":                    func(p *Profile) { p.Artifacts.ArchiveSHA256 = testDigest("f") },
		"peer policy":                 func(p *Profile) { p.PeerSPIFFEIDs = []string{"spiffe://cvk.example/workload/other"} },
		"expanded expiry cap":         func(p *Profile) { p.MaxTTLSeconds = 121 },
		"expiry cap":                  func(p *Profile) { p.MaxTTLSeconds = 119 },
	} {
		t.Run(name, func(t *testing.T) {
			changed := testProfile()
			mutate(&changed)
			if b.CheckProfile(changed, time.Unix(b.AuthorizedAt, 0)) == nil {
				t.Fatal("changed policy accepted")
			}
		})
	}
}

func TestBindingDigestChangesOnIdentityAndRuntimeReplacement(t *testing.T) {
	original, _ := testBinding().Digest()
	for name, mutate := range map[string]func(*Binding){
		"pod replacement":        func(b *Binding) { b.Placement.PodUID = testUID("9") },
		"node replacement":       func(b *Binding) { b.Placement.NodeUID = testUID("9") },
		"device replacement":     func(b *Binding) { b.Placement.CiscoDeviceUID = testUID("9") },
		"cluster replacement":    func(b *Binding) { b.Placement.ClusterUID = testUID("9") },
		"enrollment replacement": func(b *Binding) { b.Placement.DeviceEnrollmentUID = testUID("9") },
		"enrollment epoch":       func(b *Binding) { b.Placement.DeviceEnrollmentEpoch++ },
		"placement revision":     func(b *Binding) { b.Placement.PlacementRevision++ },
		"app locator":            func(b *Binding) { b.Placement.AppLocator += "-other" },
		"container name":         func(b *Binding) { b.Placement.ContainerName = "other" },
		"runtime restart":        func(b *Binding) { b.RuntimeIncarnation += "-other" },
		"process restart":        func(b *Binding) { b.ProcessInstance = testDigest("4") },
		"activation":             func(b *Binding) { b.ActivationEpoch++ },
		"renewal":                func(b *Binding) { b.Generation++ },
		"policy digest":          func(b *Binding) { b.ProfileSHA256 = testDigest("4") },
		"CSR replacement":        func(b *Binding) { b.CSRSHA256 = testDigest("4") },
		"key replacement":        func(b *Binding) { b.SPKISHA256 = testDigest("4") },
		"configuration":          func(b *Binding) { b.Artifacts.EffectiveConfigSHA256 = testDigest("4") },
		"deadline":               func(b *Binding) { b.NotAfter-- },
	} {
		t.Run(name, func(t *testing.T) {
			b := testBinding()
			mutate(&b)
			digest, err := b.Digest()
			if err != nil || digest == original {
				t.Fatalf("identity change not bound to digest: %v", err)
			}
		})
	}
}
