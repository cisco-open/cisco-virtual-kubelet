// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package authority

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	identityv1 "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type authFunc func(context.Context, string) (Caller, error)

func (f authFunc) Authenticate(ctx context.Context, c string) (Caller, error) { return f(ctx, c) }

type resolveFunc func(context.Context, identityv1.ObjectReference) (Snapshot, error)

func (f resolveFunc) Resolve(ctx context.Context, r identityv1.ObjectReference) (Snapshot, error) {
	return f(ctx, r)
}

func uid(n int) string       { return fmt.Sprintf("f0af6fb0-8d01-4ca0-9e0a-%012x", n) }
func digest(s string) string { return strings.Repeat(s, 64) }
func meta(name string, n int) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, UID: types.UID(uid(n)), Finalizers: []string{identityv1.RetainFinalizer}}
}

type fixture struct {
	now      time.Time
	caller   Caller
	snapshot Snapshot
	request  Request
	key      *ecdsa.PrivateKey
	store    *MemoryStore
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{now: time.Unix(1800000000, 0), store: NewMemoryStore()}
	profile := &identityv1.WorkloadIdentityProfile{ObjectMeta: meta("profile", 1), Spec: identityv1.WorkloadIdentityProfileSpec{
		Revision: 1, NamespaceUID: uid(2), ServiceAccountUID: uid(3), SPIFFEID: "spiffe://cvk.example/workload/api", PlatformProfile: "iosxe-reviewed-v1",
		Artifacts:             identityv1.ArtifactDigests{SourceImageSHA256: digest("a"), ArchiveSHA256: digest("b"), HelperManifestSHA256: digest("c"), EffectiveConfigSHA256: digest("d")},
		ReferencePolicySHA256: digest("e"), PeerSPIFFEIDs: []string{"spiffe://cvk.example/workload/client"}, MaxTTLSeconds: 120,
	}}
	p, err := profile.Contract()
	if err != nil {
		t.Fatal(err)
	}
	phash, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	enrollment := &identityv1.DeviceIdentityEnrollment{ObjectMeta: meta("enrollment", 8), Spec: identityv1.DeviceIdentityEnrollmentSpec{
		ClusterUID: uid(4), DeviceRef: identityv1.NamespacedObjectReference{Namespace: "devices", Name: "device", UID: types.UID(uid(6))},
		NodeRef: identityv1.ObjectReference{Name: "virtual-node", UID: types.UID(uid(7))}, Epoch: 1, PlatformProfile: p.PlatformProfile,
		ManagementEndpoint: "https://device.example/iox", ManagementTrustSHA256: digest("1"), SUDISHA256: digest("2"), ReferencePolicySHA256: p.ReferencePolicySHA256,
	}}
	if err := enrollment.Validate(); err != nil {
		t.Fatal(err)
	}
	b := workloadidentity.Binding{Version: workloadidentity.Version, ProfileUID: p.UID, ProfileRevision: p.Revision, ProfileSHA256: phash, SPIFFEID: p.SPIFFEID, PlatformProfile: p.PlatformProfile,
		Placement: workloadidentity.Placement{ClusterUID: uid(4), NamespaceUID: p.NamespaceUID, ServiceAccountUID: p.ServiceAccountUID, PodUID: uid(5), ContainerName: "server", ContainerIndex: 0,
			CiscoDeviceUID: uid(6), NodeUID: uid(7), DeviceEnrollmentUID: uid(8), DeviceEnrollmentEpoch: 1, PlacementRevision: 1, AppLocator: "uid-c0"},
		Artifacts: p.Artifacts, ReferencePolicySHA256: p.ReferencePolicySHA256, ActivationEpoch: 1, RuntimeIncarnation: "caf-instance-1", ProcessInstance: digest("3"), Generation: 1,
		AuthorizedAt: f.now.Unix(), NotAfter: f.now.Add(120 * time.Second).Unix(),
	}
	f.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der := makeCSR(t, f.key, &x509.CertificateRequest{URIs: []*url.URL{mustURL(t, b.SPIFFEID)}})
	setCSRBinding(&b, der)
	f.request = Request{Binding: identityv1.ObjectReference{Name: "binding", UID: types.UID(uid(9))}, Credential: "synthetic-opaque-credential", CSRDER: der}
	f.snapshot = Snapshot{Profile: profile, Enrollment: enrollment, Binding: &identityv1.WorkloadIdentityBinding{ObjectMeta: meta("binding", 9), Spec: identityv1.WorkloadIdentityBindingSpec{
		ProfileRef: identityv1.ObjectReference{Name: profile.Name, UID: profile.UID}, EnrollmentRef: identityv1.ObjectReference{Name: enrollment.Name, UID: enrollment.UID},
	}}, CurrentPlacement: b.Placement, WorkerLive: true, WorkloadLive: true, ObservedAt: f.now, ValidUntil: f.now.Add(MaxSnapshotAge),
		Entitlement: Entitlement{ProfileUID: p.UID, ProfileSHA256: phash, NamespaceUID: p.NamespaceUID, ServiceAccountUID: p.ServiceAccountUID, PodUID: b.Placement.PodUID},
		Evidence: Evidence{Approved: true, EnrollmentUID: string(enrollment.UID), EnrollmentEpoch: 1, PlatformProfile: p.PlatformProfile, ManagementEndpoint: enrollment.Spec.ManagementEndpoint,
			ManagementTrustSHA256: enrollment.Spec.ManagementTrustSHA256, SUDISHA256: enrollment.Spec.SUDISHA256, ReferencePolicySHA256: p.ReferencePolicySHA256,
			ActivationEpoch: b.ActivationEpoch, RuntimeIncarnation: b.RuntimeIncarnation, ProcessInstance: b.ProcessInstance},
	}
	f.caller = Caller{Authenticated: true, PodBound: true, Audience: Audience, AuthenticatedAt: f.now, ExpiresAt: f.now.Add(time.Minute), Identity: WorkerIdentity{
		NamespaceUID: uid(10), ServiceAccountUID: uid(11), PodUID: uid(12), OwnerUID: uid(13), Revision: "sha256:" + digest("4"), DeviceUID: uid(6), NodeUID: uid(7), Mode: StandardWorker,
	}}
	f.snapshot.CurrentWorker = f.caller.Identity
	f.setBinding(t, b)
	return f
}
func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
func makeCSR(t *testing.T, key *ecdsa.PrivateKey, template *x509.CertificateRequest) []byte {
	t.Helper()
	raw, err := x509.CreateCertificateRequest(rand.Reader, template, key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func setCSRBinding(b *workloadidentity.Binding, der []byte) {
	csr, _ := x509.ParseCertificateRequest(der)
	sum := sha256.Sum256(der)
	b.CSRSHA256 = hex.EncodeToString(sum[:])
	sum = sha256.Sum256(csr.RawSubjectPublicKeyInfo)
	b.SPKISHA256 = hex.EncodeToString(sum[:])
}
func (f *fixture) setBinding(t *testing.T, b workloadidentity.Binding) {
	t.Helper()
	raw, err := b.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	d, err := b.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f.snapshot.Binding.Spec.ContractJSON = string(raw)
	f.snapshot.Binding.Spec.SHA256 = d
}
func (f *fixture) binding(t *testing.T) workloadidentity.Binding {
	t.Helper()
	b, err := f.snapshot.Binding.Contract()
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func (f *fixture) service(t *testing.T) *Fake {
	t.Helper()
	a, err := NewFake(authFunc(func(_ context.Context, s string) (Caller, error) {
		if s != f.request.Credential {
			return Caller{}, ErrDenied
		}
		return f.caller, nil
	}), resolveFunc(func(_ context.Context, _ identityv1.ObjectReference) (Snapshot, error) { return f.snapshot, nil }), f.store, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	return a
}
func (f *fixture) result(t *testing.T) FakeResult {
	b := f.binding(t)
	return FakeResult{BindingSHA256: f.snapshot.Binding.Spec.SHA256, SPIFFEID: b.SPIFFEID, CSRSHA256: b.CSRSHA256, SPKISHA256: b.SPKISHA256, NotAfter: b.NotAfter}
}
func (f *fixture) nextBinding(t *testing.T) {
	b := f.binding(t)
	b.Generation++
	f.snapshot.Binding.ObjectMeta = meta(fmt.Sprintf("binding-%d", b.Generation), 20+int(b.Generation))
	f.request.Binding = identityv1.ObjectReference{Name: f.snapshot.Binding.Name, UID: f.snapshot.Binding.UID}
	f.setBinding(t, b)
}

func TestFakeBoundaryValidTransitionNeverIssues(t *testing.T) {
	f := newFixture(t)
	a := f.service(t)
	ctx := context.Background()
	h, err := a.Reserve(ctx, f.request)
	if err != nil {
		t.Fatal(err)
	}
	h, err = a.BeginSigning(ctx, f.request, h)
	if err != nil {
		t.Fatal(err)
	}
	h, err = a.SimulateAcceptance(ctx, f.request, h, f.result(t))
	if err != nil {
		t.Fatal(err)
	}
	if records := f.store.Transactions(h.StreamSHA256); len(records) != 1 || records[0].Phase != identityv1.GenerationAccepted {
		t.Fatalf("unexpected records: %+v", records)
	}
	if credential, err := a.Issue(ctx, h); credential != nil || !errors.Is(err, workloadidentity.ErrUnavailable) {
		t.Fatal("fake accepted state enabled real issuance")
	}
	if _, err = a.SimulateAcceptance(ctx, f.request, h, f.result(t)); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted generation replay: %v", err)
	}
	h, err = a.Revoke(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Reserve(ctx, f.request); !errors.Is(err, ErrConflict) {
		t.Fatalf("spent generation reused: %v", err)
	}
	f.nextBinding(t)
	if _, err = a.Reserve(ctx, f.request); err != nil {
		t.Fatalf("next generation after revoke: %v", err)
	}
	records := f.store.Transactions(h.StreamSHA256)
	records[0].Phase = identityv1.GenerationReserved
	if f.store.Transactions(h.StreamSHA256)[0].Phase != identityv1.GenerationRevoked {
		t.Fatal("transaction inspection mutated tombstone")
	}
}

func TestFakeBoundaryDeniesUntrustedOrReplacedInputs(t *testing.T) {
	cases := map[string]func(*fixture){
		"unauthenticated":                      func(f *fixture) { f.caller.Authenticated = false },
		"unbound token":                        func(f *fixture) { f.caller.PodBound = false },
		"metrics audience":                     func(f *fixture) { f.caller.Audience = "cisco-vk-worker" },
		"expired token":                        func(f *fixture) { f.caller.ExpiresAt = f.now },
		"stale authentication":                 func(f *fixture) { f.caller.AuthenticatedAt = f.now.Add(-MaxSnapshotAge - time.Second) },
		"future authentication":                func(f *fixture) { f.caller.AuthenticatedAt = f.now.Add(time.Second) },
		"worker replacement":                   func(f *fixture) { f.snapshot.CurrentWorker.PodUID = uid(90) },
		"worker owner replacement":             func(f *fixture) { f.snapshot.CurrentWorker.OwnerUID = uid(90) },
		"worker service account replacement":   func(f *fixture) { f.snapshot.CurrentWorker.ServiceAccountUID = uid(90) },
		"worker namespace replacement":         func(f *fixture) { f.snapshot.CurrentWorker.NamespaceUID = uid(90) },
		"stale worker revision":                func(f *fixture) { f.snapshot.CurrentWorker.Revision = "sha256:" + digest("5") },
		"unsupported worker mode":              func(f *fixture) { f.caller.Identity.Mode = "managed"; f.snapshot.CurrentWorker.Mode = "managed" },
		"worker deletion":                      func(f *fixture) { f.snapshot.WorkerLive = false },
		"workload deletion":                    func(f *fixture) { f.snapshot.WorkloadLive = false },
		"pod replacement":                      func(f *fixture) { f.snapshot.CurrentPlacement.PodUID = uid(90) },
		"service account replacement":          func(f *fixture) { f.snapshot.CurrentPlacement.ServiceAccountUID = uid(90) },
		"namespace replacement":                func(f *fixture) { f.snapshot.CurrentPlacement.NamespaceUID = uid(90) },
		"device replacement":                   func(f *fixture) { f.snapshot.CurrentPlacement.CiscoDeviceUID = uid(90) },
		"node replacement":                     func(f *fixture) { f.snapshot.CurrentPlacement.NodeUID = uid(90) },
		"copied annotation has no entitlement": func(f *fixture) { f.snapshot.Entitlement = Entitlement{} },
		"entitlement for sibling":              func(f *fixture) { f.snapshot.Entitlement.PodUID = uid(90) },
		"profile replacement":                  func(f *fixture) { f.snapshot.Profile.UID = types.UID(uid(90)) },
		"same revision changed peer policy":    func(f *fixture) { f.snapshot.Profile.Spec.PeerSPIFFEIDs = []string{"spiffe://cvk.example/admin"} },
		"profile revoked":                      func(f *fixture) { f.snapshot.Profile.Status.Revoked = true },
		"enrollment revoked":                   func(f *fixture) { f.snapshot.Enrollment.Status.Revoked = true },
		"binding revoked":                      func(f *fixture) { f.snapshot.Binding.Status.Revoked = true },
		"binding replacement":                  func(f *fixture) { f.snapshot.Binding.UID = types.UID(uid(90)) },
		"enrollment replacement":               func(f *fixture) { f.snapshot.Enrollment.UID = types.UID(uid(90)) },
		"retention removed":                    func(f *fixture) { f.snapshot.Binding.Finalizers = nil },
		"record deletion":                      func(f *fixture) { v := metav1.NewTime(f.now); f.snapshot.Profile.DeletionTimestamp = &v },
		"stale observation":                    func(f *fixture) { f.snapshot.ObservedAt = f.now.Add(-MaxSnapshotAge - time.Second) },
		"unbounded observation":                func(f *fixture) { f.snapshot.ValidUntil = f.now.Add(time.Hour) },
		"expired observation":                  func(f *fixture) { f.snapshot.ValidUntil = f.now },
		"future observation":                   func(f *fixture) { f.snapshot.ObservedAt = f.now.Add(time.Second) },
		"no verified evidence":                 func(f *fixture) { f.snapshot.Evidence.Approved = false },
		"reference changed":                    func(f *fixture) { f.snapshot.Evidence.ReferencePolicySHA256 = digest("9") },
		"trust changed":                        func(f *fixture) { f.snapshot.Evidence.ManagementTrustSHA256 = digest("9") },
		"SUDI changed":                         func(f *fixture) { f.snapshot.Evidence.SUDISHA256 = digest("9") },
		"management endpoint changed":          func(f *fixture) { f.snapshot.Evidence.ManagementEndpoint = "https://other.invalid" },
		"runtime changed":                      func(f *fixture) { f.snapshot.Evidence.RuntimeIncarnation = "other" },
		"process changed":                      func(f *fixture) { f.snapshot.Evidence.ProcessInstance = digest("9") },
		"activation changed":                   func(f *fixture) { f.snapshot.Evidence.ActivationEpoch++ },
		"enrollment epoch changed":             func(f *fixture) { f.snapshot.Evidence.EnrollmentEpoch++ },
		"crossed CSR": func(f *fixture) {
			f.request.CSRDER = makeCSR(t, f.key, &x509.CertificateRequest{URIs: []*url.URL{mustURL(t, "spiffe://cvk.example/other")}})
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f)
			a := f.service(t)
			_, err := a.Reserve(context.Background(), f.request)
			if !errors.Is(err, ErrDenied) {
				t.Fatalf("unsafe authorization accepted: %v", err)
			}
			if len(f.store.streams) != 0 {
				t.Fatal("denial consumed/mutated store")
			}
		})
	}
}

func TestFakeCSRRejectsClaimsEvenWhenProtectedHashMatches(t *testing.T) {
	for name, change := range map[string]func(*x509.CertificateRequest){
		"subject":       func(c *x509.CertificateRequest) { c.Subject = pkix.Name{CommonName: "admin"} },
		"DNS":           func(c *x509.CertificateRequest) { c.DNSNames = []string{"admin.example"} },
		"email":         func(c *x509.CertificateRequest) { c.EmailAddresses = []string{"admin@example.test"} },
		"multiple URIs": func(c *x509.CertificateRequest) { c.URIs = append(c.URIs, mustURL(t, "spiffe://cvk.example/other")) },
		"CA extension": func(c *x509.CertificateRequest) {
			c.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 19}, Value: []byte{0x30, 3, 1, 1, 0xff}}}
		},
		"unknown general name": func(c *x509.CertificateRequest) {
			uri, _ := asn1.Marshal(asn1.RawValue{Class: 2, Tag: 6, Bytes: []byte(c.URIs[0].String())})
			other, _ := asn1.Marshal(asn1.RawValue{Class: 2, Tag: 8, Bytes: []byte{42, 3}})
			san, _ := asn1.Marshal(asn1.RawValue{Class: 0, Tag: 16, IsCompound: true, Bytes: append(uri, other...)})
			c.ExtraExtensions = []pkix.Extension{{Id: oidSAN, Value: san}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			template := &x509.CertificateRequest{URIs: []*url.URL{mustURL(t, f.snapshot.Profile.Spec.SPIFFEID)}}
			change(template)
			f.request.CSRDER = makeCSR(t, f.key, template)
			b := f.binding(t)
			setCSRBinding(&b, f.request.CSRDER)
			f.setBinding(t, b)
			if _, err := f.service(t).Reserve(context.Background(), f.request); !errors.Is(err, ErrDenied) {
				t.Fatalf("unsupported CSR claim accepted: %v", err)
			}
		})
	}
	f := newFixture(t)
	b := f.binding(t)
	b.SPKISHA256 = digest("9")
	f.setBinding(t, b)
	if _, err := f.service(t).Reserve(context.Background(), f.request); !errors.Is(err, ErrDenied) {
		t.Fatal("CSR key not bound")
	}
	f = newFixture(t)
	f.request.CSRDER[len(f.request.CSRDER)-1] ^= 1
	b = f.binding(t)
	sum := sha256.Sum256(f.request.CSRDER)
	b.CSRSHA256 = hex.EncodeToString(sum[:])
	f.setBinding(t, b)
	if _, err := f.service(t).Reserve(context.Background(), f.request); !errors.Is(err, ErrDenied) {
		t.Fatal("invalid CSR proof accepted")
	}
}

func TestSharedStoreReconstructionRetainsEveryBoundary(t *testing.T) {
	for _, phase := range []identityv1.GenerationPhase{identityv1.GenerationReserved, identityv1.GenerationSignRequested, identityv1.GenerationAccepted, identityv1.GenerationUncertain, identityv1.GenerationRevoked} {
		t.Run(string(phase), func(t *testing.T) {
			f := newFixture(t)
			a := f.service(t)
			ctx := context.Background()
			h, err := a.Reserve(ctx, f.request)
			if err != nil {
				t.Fatal(err)
			}
			if phase != identityv1.GenerationReserved {
				h, err = a.BeginSigning(ctx, f.request, h)
				if err != nil {
					t.Fatal(err)
				}
			}
			switch phase {
			case identityv1.GenerationAccepted:
				h, err = a.SimulateAcceptance(ctx, f.request, h, f.result(t))
			case identityv1.GenerationUncertain:
				h, err = a.MarkUncertain(h)
			case identityv1.GenerationRevoked:
				h, err = a.Revoke(h)
			}
			if err != nil {
				t.Fatal(err)
			}
			restarted := f.service(t)
			if _, err = restarted.Reserve(ctx, f.request); err == nil {
				t.Fatal("reconstruction forgot spent generation")
			}
			if phase != identityv1.GenerationReserved {
				if _, err = restarted.BeginSigning(ctx, f.request, h); !errors.Is(err, ErrConflict) {
					t.Fatalf("signing replay after reconstruction: %v", err)
				}
			}
			f.nextBinding(t)
			_, err = restarted.Reserve(ctx, f.request)
			if phase == identityv1.GenerationAccepted {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrFenced) {
				t.Fatalf("unresolved generation not fenced: %v", err)
			}
			if len(f.store.Transactions(h.StreamSHA256)) == 0 {
				t.Fatal("tombstone removed")
			}
		})
	}
}

func TestConcurrentReserveAndBeginHaveOneWinner(t *testing.T) {
	f := newFixture(t)
	a := f.service(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	var winners atomic.Int32
	handles := make(chan Handle, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h, err := a.Reserve(ctx, f.request); err == nil {
				winners.Add(1)
				handles <- h
			} else if !errors.Is(err, ErrFenced) {
				t.Errorf("unexpected reserve failure: %v", err)
			}
		}()
	}
	wg.Wait()
	close(handles)
	if winners.Load() != 1 {
		t.Fatalf("reserve winners=%d", winners.Load())
	}
	h := <-handles
	winners.Store(0)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.BeginSigning(ctx, f.request, h); err == nil {
				winners.Add(1)
			} else if !errors.Is(err, ErrConflict) {
				t.Errorf("unexpected signing failure: %v", err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("signing winners=%d", winners.Load())
	}
	if _, err := a.Revoke(h); !errors.Is(err, ErrConflict) {
		t.Fatal("stale revision revoked live transaction")
	}
}

func TestInvalidSimulatedResultFencesWithoutUnauthorizedMutation(t *testing.T) {
	for name, change := range map[string]func(*FakeResult){
		"wrong identity": func(r *FakeResult) { r.SPIFFEID += "-other" }, "wrong CSR": func(r *FakeResult) { r.CSRSHA256 = digest("9") },
		"wrong key": func(r *FakeResult) { r.SPKISHA256 = digest("9") }, "wrong binding": func(r *FakeResult) { r.BindingSHA256 = digest("9") },
		"extended expiry": func(r *FakeResult) { r.NotAfter++ }, "expired": func(r *FakeResult) { r.NotAfter = 1800000000 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			a := f.service(t)
			ctx := context.Background()
			h, _ := a.Reserve(ctx, f.request)
			h, _ = a.BeginSigning(ctx, f.request, h)
			result := f.result(t)
			change(&result)
			if _, err := a.SimulateAcceptance(ctx, f.request, h, result); !errors.Is(err, ErrDenied) {
				t.Fatalf("invalid result accepted: %v", err)
			}
			records := f.store.Transactions(h.StreamSHA256)
			if records[0].Phase != identityv1.GenerationUncertain {
				t.Fatal("invalid possibly-issued result lost uncertainty")
			}
			if _, err := a.SimulateAcceptance(ctx, f.request, records[0].Handle, f.result(t)); !errors.Is(err, ErrConflict) {
				t.Fatal("uncertain generation replayed")
			}
			f.nextBinding(t)
			if _, err := a.Reserve(ctx, f.request); !errors.Is(err, ErrFenced) {
				t.Fatal("uncertainty bypassed")
			}
		})
	}
	f := newFixture(t)
	a := f.service(t)
	ctx := context.Background()
	h, _ := a.Reserve(ctx, f.request)
	h, _ = a.BeginSigning(ctx, f.request, h)
	f.caller.Authenticated = false
	if _, err := a.SimulateAcceptance(ctx, f.request, h, FakeResult{}); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if f.store.Transactions(h.StreamSHA256)[0].Phase != identityv1.GenerationSignRequested {
		t.Fatal("unauthenticated request mutated transaction")
	}
}

func TestFencesSurviveBindingAndRuntimeChanges(t *testing.T) {
	f := newFixture(t)
	a := f.service(t)
	ctx := context.Background()
	h, _ := a.Reserve(ctx, f.request)
	h, _ = a.BeginSigning(ctx, f.request, h)
	h, _ = a.MarkUncertain(h)
	f.nextBinding(t)
	b := f.binding(t)
	b.ActivationEpoch++
	b.RuntimeIncarnation = "new-runtime"
	b.ProcessInstance = digest("9")
	b.Placement.CiscoDeviceUID = uid(90)
	b.Placement.NodeUID = uid(91)
	b.Placement.PlacementRevision++
	f.snapshot.Enrollment.Spec.DeviceRef.UID = types.UID(b.Placement.CiscoDeviceUID)
	f.snapshot.Enrollment.Spec.NodeRef.UID = types.UID(b.Placement.NodeUID)
	f.snapshot.CurrentPlacement = b.Placement
	f.snapshot.Evidence.ActivationEpoch = b.ActivationEpoch
	f.snapshot.Evidence.RuntimeIncarnation = b.RuntimeIncarnation
	f.snapshot.Evidence.ProcessInstance = b.ProcessInstance
	f.caller.Identity.DeviceUID = b.Placement.CiscoDeviceUID
	f.caller.Identity.NodeUID = b.Placement.NodeUID
	f.snapshot.CurrentWorker = f.caller.Identity
	f.setBinding(t, b)
	if key, _ := StreamSHA256(b); key != h.StreamSHA256 {
		t.Fatal("mutable placement/runtime changed stream")
	}
	if _, err := a.Reserve(ctx, f.request); !errors.Is(err, ErrFenced) {
		t.Fatalf("new record/runtime escaped uncertain generation: %v", err)
	}
}

func TestAbsoluteDeadlineRecheckedAtCAS(t *testing.T) {
	for _, operation := range []string{"reserve", "begin", "accept"} {
		t.Run(operation, func(t *testing.T) {
			f := newFixture(t)
			a := f.service(t)
			ctx := context.Background()
			var h Handle
			if operation != "reserve" {
				h, _ = a.Reserve(ctx, f.request)
			}
			if operation == "accept" {
				h, _ = a.BeginSigning(ctx, f.request, h)
			}
			calls := 0
			a.now = func() time.Time {
				calls++
				if calls > 1 {
					return f.snapshot.ValidUntil
				}
				return f.now
			}
			var err error
			switch operation {
			case "reserve":
				_, err = a.Reserve(ctx, f.request)
			case "begin":
				_, err = a.BeginSigning(ctx, f.request, h)
			case "accept":
				_, err = a.SimulateAcceptance(ctx, f.request, h, f.result(t))
			}
			if !errors.Is(err, ErrDenied) {
				t.Fatalf("deadline passed at CAS but accepted: %v", err)
			}
			if operation == "accept" && f.store.Transactions(h.StreamSHA256)[0].Phase != identityv1.GenerationUncertain {
				t.Fatal("late acceptance lost uncertainty")
			}
		})
	}
}

func TestRevocationDoesNotEraseUnresolvedSigningFence(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(fmt.Sprintf("uncertain=%v", uncertain), func(t *testing.T) {
			f := newFixture(t)
			a := f.service(t)
			ctx := context.Background()
			h, err := a.Reserve(ctx, f.request)
			if err != nil {
				t.Fatal(err)
			}
			h, err = a.BeginSigning(ctx, f.request, h)
			if err != nil {
				t.Fatal(err)
			}
			if uncertain {
				h, err = a.MarkUncertain(h)
				if err != nil {
					t.Fatal(err)
				}
			}
			h, err = a.Revoke(h)
			if err != nil {
				t.Fatal(err)
			}
			f.nextBinding(t)
			if _, err = f.service(t).Reserve(ctx, f.request); !errors.Is(err, ErrFenced) {
				t.Fatalf("revocation erased unknown signing outcome: %v", err)
			}
			record := f.store.Transactions(h.StreamSHA256)[0]
			if record.Phase != identityv1.GenerationRevoked || !record.Unresolved {
				t.Fatal("revoked uncertainty tombstone missing")
			}
		})
	}
}

func TestEachSigningBoundaryReauthorizesLiveIntent(t *testing.T) {
	for _, stage := range []string{"reserved", "sign-requested"} {
		for name, change := range map[string]func(*fixture){
			"profile revocation": func(f *fixture) { f.snapshot.Profile.Status.Revoked = true },
			"Pod replacement":    func(f *fixture) { f.snapshot.CurrentPlacement.PodUID = uid(90) },
			"worker replacement": func(f *fixture) { f.snapshot.CurrentWorker.PodUID = uid(90) },
			"runtime restart":    func(f *fixture) { f.snapshot.Evidence.ActivationEpoch++ },
		} {
			t.Run(stage+"/"+name, func(t *testing.T) {
				f := newFixture(t)
				a := f.service(t)
				ctx := context.Background()
				h, err := a.Reserve(ctx, f.request)
				if err != nil {
					t.Fatal(err)
				}
				if stage == "sign-requested" {
					h, err = a.BeginSigning(ctx, f.request, h)
					if err != nil {
						t.Fatal(err)
					}
				}
				result := f.result(t)
				change(f)
				if stage == "reserved" {
					_, err = a.BeginSigning(ctx, f.request, h)
				} else {
					_, err = a.SimulateAcceptance(ctx, f.request, h, result)
				}
				if !errors.Is(err, ErrDenied) {
					t.Fatalf("cached initial authorization used after change: %v", err)
				}
				records := f.store.Transactions(h.StreamSHA256)
				if len(records) != 1 || string(records[0].Phase) != stage {
					t.Fatal("denied transition lost consumed state")
				}
			})
		}
	}
}

func TestRevokingHistoricalAcceptedGenerationDoesNotResetHighWater(t *testing.T) {
	f := newFixture(t)
	a := f.service(t)
	ctx := context.Background()
	h, err := a.Reserve(ctx, f.request)
	if err != nil {
		t.Fatal(err)
	}
	h, err = a.BeginSigning(ctx, f.request, h)
	if err != nil {
		t.Fatal(err)
	}
	h, err = a.SimulateAcceptance(ctx, f.request, h, f.result(t))
	if err != nil {
		t.Fatal(err)
	}
	f.nextBinding(t)
	next, err := a.Reserve(ctx, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Revoke(h); err != nil {
		t.Fatalf("historical accepted generation could not be revoked: %v", err)
	}
	records := f.store.Transactions(next.StreamSHA256)
	if len(records) != 2 || records[0].Phase != identityv1.GenerationRevoked || records[1].Handle != next {
		t.Fatal("revocation reset active generation")
	}
	if _, err = a.Reserve(ctx, f.request); !errors.Is(err, ErrFenced) {
		t.Fatal("high-water fence lost after historical revoke")
	}
}

func TestMissingDependenciesAndCanceledCallsDeny(t *testing.T) {
	if _, err := NewFake(nil, nil, NewMemoryStore(), time.Now); !errors.Is(err, ErrDenied) {
		t.Fatal("missing trust dependencies accepted")
	}
	f := newFixture(t)
	a := f.service(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Reserve(ctx, f.request); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled operation accepted: %v", err)
	}
	if len(f.store.streams) != 0 {
		t.Fatal("canceled operation mutated store")
	}
}

func TestAuthenticationFreshnessDeadlineIsNotExtendedByNewerSnapshot(t *testing.T) {
	f := newFixture(t)
	f.caller.AuthenticatedAt = f.now.Add(-MaxSnapshotAge + time.Second)
	a := f.service(t)
	calls := 0
	a.now = func() time.Time {
		calls++
		if calls > 1 {
			return f.now.Add(time.Second)
		}
		return f.now
	}
	if _, err := a.Reserve(context.Background(), f.request); !errors.Is(err, ErrDenied) {
		t.Fatalf("newer snapshot extended stale authentication: %v", err)
	}
	if len(f.store.streams) != 0 {
		t.Fatal("expired authentication consumed generation")
	}
}
