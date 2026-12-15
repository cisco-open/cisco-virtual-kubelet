// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// Package authority models a non-issuing authorization boundary with memory or
// durable local state. It has no listener, verifier, signer or product startup
// path. The separate workerauth adapter can authenticate Kubernetes callers;
// injected observation fixtures are not protected intent or TAM/PCR verification.
package authority

import (
	"context"
	"errors"
	"regexp"
	"time"

	identityv1 "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
)

const Audience = "cvk-workload-identity"
const MaxSnapshotAge = 30 * time.Second
const StandardWorker = "standard"

var (
	ErrDenied   = errors.New("WorkloadIdentityDenied: authorization denied")
	ErrConflict = errors.New("WorkloadIdentityConflict: stale transaction or replay")
	ErrFenced   = errors.New("WorkloadIdentityFenced: prior generation requires reconciliation")
)

// Request contains no attestation result, entitlement, SPIFFE ID, deadline or
// stream key. Credential is opaque to this package and must never be logged.
// The workerauth adapter validates a dedicated-audience Pod-bound token. An
// injected Authenticator remains part of the authority's trusted construction.
type Request struct {
	Binding    identityv1.ObjectReference
	Credential string
	CSRDER     []byte
}

type WorkerIdentity struct {
	NamespaceUID      string
	ServiceAccountUID string
	PodUID            string
	OwnerUID          string
	Revision          string
	DeviceUID         string
	NodeUID           string
	Mode              string
}

type Caller struct {
	Authenticated   bool
	PodBound        bool
	Audience        string
	Identity        WorkerIdentity
	AuthenticatedAt time.Time
	ExpiresAt       time.Time
}

type Authenticator interface {
	Authenticate(context.Context, string) (Caller, error)
}

type Resolver interface {
	// Resolve returns one coherent owned snapshot, independently of request
	// claims. Implementations must not return concurrently mutable objects.
	Resolve(context.Context, identityv1.ObjectReference) (Snapshot, error)
}

// Entitlement is obtained from the resolver, never from a workload annotation.
// It binds the exact workload incarnation and complete protected profile.
type Entitlement struct {
	ProfileUID        string
	ProfileSHA256     string
	NamespaceUID      string
	ServiceAccountUID string
	PodUID            string
}

// Evidence is a simulated trusted verifier response. Enrollment configuration
// alone is not evidence; both the independently resolved approval and every
// relevant device/runtime digest must agree with the protected records.
type Evidence struct {
	Approved              bool
	EnrollmentUID         string
	EnrollmentEpoch       uint64
	PlatformProfile       string
	ManagementEndpoint    string
	ManagementTrustSHA256 string
	SUDISHA256            string
	ReferencePolicySHA256 string
	ActivationEpoch       uint64
	RuntimeIncarnation    string
	ProcessInstance       string
}

type Snapshot struct {
	Binding          *identityv1.WorkloadIdentityBinding
	Profile          *identityv1.WorkloadIdentityProfile
	Enrollment       *identityv1.DeviceIdentityEnrollment
	CurrentPlacement workloadidentity.Placement
	CurrentWorker    WorkerIdentity
	WorkerLive       bool
	WorkloadLive     bool
	Entitlement      Entitlement
	Evidence         Evidence
	ObservedAt       time.Time
	ValidUntil       time.Time
}

// Fake remains unavailable to production construction. MemoryStore is ephemeral;
// DurableStore qualifies single-authority local persistence without enabling issuance.
type Fake struct {
	auth     Authenticator
	resolver Resolver
	store    Store
	now      func() time.Time
}

func NewFake(auth Authenticator, resolver Resolver, store Store, now func() time.Time) (*Fake, error) {
	if auth == nil || resolver == nil || store == nil || !store.initialized() || now == nil {
		return nil, ErrDenied
	}
	return &Fake{auth: auth, resolver: resolver, store: store, now: now}, nil
}

type authorized struct {
	ctx           context.Context
	binding       workloadidentity.Binding
	bindingRef    identityv1.ObjectReference
	bindingSHA256 string
	worker        WorkerIdentity
	expiresAt     time.Time
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var revisionPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func validWorker(w WorkerIdentity) bool {
	for _, uid := range []string{w.NamespaceUID, w.ServiceAccountUID, w.PodUID, w.OwnerUID, w.DeviceUID, w.NodeUID} {
		if !uuidPattern.MatchString(uid) || uid == "00000000-0000-0000-0000-000000000000" {
			return false
		}
	}
	return w.Mode == StandardWorker && revisionPattern.MatchString(w.Revision)
}

func (f *Fake) authorize(ctx context.Context, req Request) (authorized, error) {
	deny := authorized{}
	if err := ctx.Err(); err != nil {
		return deny, err
	}
	if req.Credential == "" || len(req.Credential) > 16*1024 || len(req.CSRDER) == 0 || len(req.CSRDER) > 64*1024 {
		return deny, ErrDenied
	}
	caller, err := f.auth.Authenticate(ctx, req.Credential)
	if err != nil {
		return deny, ErrDenied
	}
	snapshot, err := f.resolver.Resolve(ctx, req.Binding)
	if err != nil {
		return deny, ErrDenied
	}
	if err = ctx.Err(); err != nil {
		return deny, err
	}
	now := f.now()
	if !caller.Authenticated || !caller.PodBound || caller.Audience != Audience || !validWorker(caller.Identity) ||
		caller.AuthenticatedAt.IsZero() || caller.AuthenticatedAt.After(now) || now.Sub(caller.AuthenticatedAt) > MaxSnapshotAge || !now.Before(caller.ExpiresAt) ||
		!snapshot.WorkerLive || !snapshot.WorkloadLive || caller.Identity != snapshot.CurrentWorker ||
		snapshot.ObservedAt.IsZero() || snapshot.ObservedAt.After(now) || now.Sub(snapshot.ObservedAt) > MaxSnapshotAge ||
		!snapshot.ValidUntil.After(snapshot.ObservedAt) || snapshot.ValidUntil.Sub(snapshot.ObservedAt) > MaxSnapshotAge || !now.Before(snapshot.ValidUntil) ||
		snapshot.Binding == nil || snapshot.Profile == nil || snapshot.Enrollment == nil {
		return deny, ErrDenied
	}
	br, pr, er := snapshot.Binding, snapshot.Profile, snapshot.Enrollment
	if req.Binding.Name != br.Name || req.Binding.UID != br.UID || br.Status.Revoked || pr.Status.Revoked || er.Status.Revoked ||
		br.Spec.ProfileRef.Name != pr.Name || br.Spec.ProfileRef.UID != pr.UID ||
		br.Spec.EnrollmentRef.Name != er.Name || br.Spec.EnrollmentRef.UID != er.UID {
		return deny, ErrDenied
	}
	binding, err := br.Contract()
	if err != nil {
		return deny, ErrDenied
	}
	profile, err := pr.Contract()
	if err != nil || er.Validate() != nil || binding.CheckProfile(profile, now) != nil {
		return deny, ErrDenied
	}
	expectedEntitlement := Entitlement{ProfileUID: profile.UID, ProfileSHA256: binding.ProfileSHA256,
		NamespaceUID: binding.Placement.NamespaceUID, ServiceAccountUID: binding.Placement.ServiceAccountUID, PodUID: binding.Placement.PodUID}
	e := snapshot.Evidence
	if snapshot.Entitlement != expectedEntitlement || snapshot.CurrentPlacement != binding.Placement ||
		caller.Identity.DeviceUID != binding.Placement.CiscoDeviceUID || caller.Identity.NodeUID != binding.Placement.NodeUID ||
		er.Spec.ClusterUID != binding.Placement.ClusterUID || string(er.Spec.DeviceRef.UID) != binding.Placement.CiscoDeviceUID ||
		string(er.Spec.NodeRef.UID) != binding.Placement.NodeUID || er.Spec.Epoch <= 0 || uint64(er.Spec.Epoch) != binding.Placement.DeviceEnrollmentEpoch ||
		er.Spec.PlatformProfile != binding.PlatformProfile || er.Spec.ReferencePolicySHA256 != binding.ReferencePolicySHA256 ||
		!e.Approved || e.EnrollmentUID != string(er.UID) || e.EnrollmentEpoch != uint64(er.Spec.Epoch) ||
		e.PlatformProfile != er.Spec.PlatformProfile || e.ManagementEndpoint != er.Spec.ManagementEndpoint ||
		e.ManagementTrustSHA256 != er.Spec.ManagementTrustSHA256 || e.SUDISHA256 != er.Spec.SUDISHA256 ||
		e.ReferencePolicySHA256 != er.Spec.ReferencePolicySHA256 || e.ActivationEpoch != binding.ActivationEpoch ||
		e.RuntimeIncarnation != binding.RuntimeIncarnation || e.ProcessInstance != binding.ProcessInstance ||
		validateCSR(req.CSRDER, binding) != nil {
		return deny, ErrDenied
	}
	return authorized{ctx: ctx, binding: binding, bindingRef: req.Binding, bindingSHA256: br.Spec.SHA256, worker: caller.Identity, expiresAt: minDeadline(caller.ExpiresAt, caller.AuthenticatedAt.Add(MaxSnapshotAge), snapshot.ValidUntil, time.Unix(binding.NotAfter, 0))}, nil
}

func (f *Fake) Reserve(ctx context.Context, req Request) (Handle, error) {
	a, err := f.authorize(ctx, req)
	if err != nil {
		return Handle{}, err
	}
	return f.store.reserve(a, f.now)
}

// BeginSigning is a durable-boundary model only. It reserves no real CA call
// and returns no credential. Replaying a sign-requested state is always denied.
func (f *Fake) BeginSigning(ctx context.Context, req Request, h Handle) (Handle, error) {
	a, err := f.authorize(ctx, req)
	if err != nil {
		return Handle{}, err
	}
	return f.store.begin(h, a, f.now)
}

// FakeResult is an observation used only to test acceptance constraints. It is
// deliberately not a certificate, trust bundle, credential or bearer grant.
type FakeResult struct {
	BindingSHA256 string
	SPIFFEID      string
	CSRSHA256     string
	SPKISHA256    string
	NotAfter      int64
}

func (f *Fake) SimulateAcceptance(ctx context.Context, req Request, h Handle, result FakeResult) (Handle, error) {
	a, err := f.authorize(ctx, req)
	if err != nil {
		return Handle{}, err
	}
	return f.store.accept(h, a, result, f.now)
}

func minDeadline(times ...time.Time) time.Time {
	deadline := times[0]
	for _, candidate := range times[1:] {
		if candidate.Before(deadline) {
			deadline = candidate
		}
	}
	return deadline
}

func (a authorized) validAt(now time.Time) bool {
	return (a.ctx == nil || a.ctx.Err() == nil) && now.Unix() >= a.binding.AuthorizedAt && now.Before(a.expiresAt)
}

// MarkUncertain and Revoke are privileged test-control operations, not workload
// endpoints. Neither resets a stream, removes a tombstone or frees a generation.
// Revocation never resolves an unknown signing outcome; that fence remains.
func (f *Fake) MarkUncertain(h Handle) (Handle, error) { return f.store.markUncertain(h) }
func (f *Fake) Revoke(h Handle) (Handle, error)        { return f.store.revoke(h) }

// Issue remains unconditionally unavailable, even after simulated acceptance.
func (f *Fake) Issue(context.Context, Handle) ([]byte, error) {
	return nil, workloadidentity.ErrUnavailable
}
