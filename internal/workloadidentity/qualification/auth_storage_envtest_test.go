// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build envtest

package qualification

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	deviceapi "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity/authority"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity/workerauth"
	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// This suite composes real API-issued Pod-bound tokens, live worker authentication,
// protected API records and durable local transactions. Runtime/verifier intent
// remains explicitly synthetic; no workload, helper, device or issuer is started.
func TestEnvtest_WorkerAuthenticationAndDurableAuthority(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	no := false
	env := &envtest.Environment{UseExistingCluster: &no, ErrorIfCRDPathMissing: true, CRDDirectoryPaths: []string{
		filepath.Join(root, "config/identity/crds"), filepath.Join(root, "config/crd/cisco.vk_ciscodevices.yaml"),
	}}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = identity.AddToScheme(scheme)
	_ = deviceapi.AddToScheme(scheme)
	bootstrap, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	api, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ctx = privateIdentityTestContext(t, ctx)
	applyFile(t, ctx, bootstrap, filepath.Join(root, "config/identity/rbac.yaml"))
	applyFile(t, ctx, bootstrap, filepath.Join(root, "config/identity/worker-auth-rbac.yaml"))
	workers := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "auth-workers"}}
	workloads := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "auth-workloads"}}
	mustCreate(t, ctx, bootstrap, workers)
	mustCreate(t, ctx, bootstrap, workloads)
	device := &deviceapi.CiscoDevice{ObjectMeta: metav1.ObjectMeta{Name: "qualified-device", Namespace: workers.Name}, Spec: deviceapi.DeviceSpec{Driver: deviceapi.DeviceDriverXE, Address: "device.invalid", Username: "qualification", NodeName: "qualified-virtual-node", XE: &deviceapi.XEConfig{}}}
	mustCreate(t, ctx, bootstrap, device)
	virtualNode := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: device.Spec.NodeName}}
	physicalNode := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "physical-worker-host"}}
	mustCreate(t, ctx, bootstrap, virtualNode)
	mustCreate(t, ctx, bootstrap, physicalNode)
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "qualified-worker", Namespace: workers.Name, OwnerReferences: []metav1.OwnerReference{controllerOwner("cisco.vk/v1alpha1", "CiscoDevice", device)}}, AutomountServiceAccountToken: ptr.To(false)}
	appSA := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: workloads.Name}, AutomountServiceAccountToken: ptr.To(false)}
	mustCreate(t, ctx, bootstrap, sa)
	mustCreate(t, ctx, bootstrap, appSA)
	labels := map[string]string{"app.kubernetes.io/name": "cisco-vk", "app.kubernetes.io/instance": device.Name, "app.kubernetes.io/managed-by": "ciscodevice-controller", "telemetry.cisco.vk/worker-mode": "combined"}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{ServiceAccountName: sa.Name, AutomountServiceAccountToken: ptr.To(false), NodeName: physicalNode.Name, Containers: []corev1.Container{{Name: "cisco-vk", Image: "example.invalid/never-started@sha256:" + strings.Repeat("a", 64)}}}}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: device.Name + "-vk", Namespace: workers.Name, OwnerReferences: []metav1.OwnerReference{controllerOwner("cisco.vk/v1alpha1", "CiscoDevice", device)}}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To(int32(1)), Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: template}}
	mustCreate(t, ctx, bootstrap, deployment)
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: deployment.Name + "-fixture", Namespace: workers.Name, OwnerReferences: []metav1.OwnerReference{controllerOwner("apps/v1", "Deployment", deployment)}}, Spec: appsv1.ReplicaSetSpec{Replicas: ptr.To(int32(1)), Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: template}}
	mustCreate(t, ctx, bootstrap, rs)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "qualified-worker-pod", Namespace: workers.Name, Labels: labels, OwnerReferences: []metav1.OwnerReference{controllerOwner("apps/v1", "ReplicaSet", rs)}}, Spec: template.Spec}
	mustCreate(t, ctx, bootstrap, pod)
	pod.Status.Phase = corev1.PodRunning
	if err := bootstrap.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	// Hash API-defaulted live objects, never the desired pre-admission template.
	for _, obj := range []client.Object{workers, sa, pod, rs, deployment, device, virtualNode} {
		mustGet(t, ctx, bootstrap, obj)
	}
	pin := func(obj runtime.Object) workerauth.ObjectPin {
		p, e := workerauth.PinObject(obj)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	specHash, err := workerauth.PodSpecSHA256(pod)
	if err != nil {
		t.Fatal(err)
	}
	approval := workerauth.Approval{Namespace: pin(workers), ServiceAccount: pin(sa), Pod: pin(pod), ReplicaSet: pin(rs), Deployment: pin(deployment), Device: pin(device), Node: pin(virtualNode), Revision: "sha256:" + strings.Repeat("d", 64), PodSpecSHA256: specHash, ExpiresAt: time.Now().Add(10 * time.Minute)}
	approvals, err := workerauth.NewStaticApprovals([]workerauth.Approval{approval})
	if err != nil {
		t.Fatal(err)
	}
	authCfg := rest.CopyConfig(cfg)
	authCfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + protectedNS + ":cvk-identity-fake-authority"}
	authenticator, err := workerauth.NewAuthenticator(authCfg, approvals, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	mint := func(audience string, bound bool) string {
		request := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{audience}, ExpirationSeconds: ptr.To(int64(600))}}
		if bound {
			request.Spec.BoundObjectRef = &authenticationv1.BoundObjectReference{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}
		}
		token, e := api.CoreV1().ServiceAccounts(workers.Name).CreateToken(ctx, sa.Name, request, metav1.CreateOptions{})
		if e != nil {
			t.Fatal(e)
		}
		return token.Status.Token // Deliberately never logged or written to disk.
	}
	token := mint(authority.Audience, true)
	metricsToken := mint("cisco-vk-worker", true)
	unboundToken := mint(authority.Audience, false)
	caller, err := authenticator.Authenticate(ctx, token)
	if err != nil {
		t.Fatalf("valid dedicated Pod-bound token: %v", err)
	}
	if caller.Identity.PodUID != string(pod.UID) || caller.Identity.NodeUID != string(virtualNode.UID) || caller.Identity.DeviceUID != string(device.UID) || caller.Identity.NodeUID == string(physicalNode.UID) {
		t.Fatal("authenticated worker identity crossed device or physical/virtual Node boundaries")
	}

	t.Run("real tokens enforce audience and Pod binding", func(t *testing.T) {
		for _, invalid := range []string{metricsToken, unboundToken, "not-a-token"} {
			if _, e := authenticator.Authenticate(ctx, invalid); !errors.Is(e, authority.ErrDenied) {
				t.Fatalf("invalid credential accepted: %v", e)
			}
		}
	})
	t.Run("worker specification mutation invalidates a still signed token", func(t *testing.T) {
		original := pod.Spec.Containers[0].Image
		pod.Spec.Containers[0].Image = "example.invalid/unapproved:test"
		if err := bootstrap.Update(ctx, pod); err != nil {
			t.Fatal(err)
		}
		if _, err := authenticator.Authenticate(ctx, token); !errors.Is(err, authority.ErrDenied) {
			t.Fatalf("changed worker spec authenticated: %v", err)
		}
		pod.Spec.Containers[0].Image = original
		if err := bootstrap.Update(ctx, pod); err != nil {
			t.Fatal(err)
		}
		if _, err := authenticator.Authenticate(ctx, token); err != nil {
			t.Fatalf("restored approved spec: %v", err)
		}
	})

	// Enrollment-audience minting stays closed even while existing credentials can
	// be reviewed. These tokens were issued only by the isolated test bootstrap.
	applyFile(t, ctx, bootstrap, filepath.Join(root, "config/identity/admission.yaml"))
	awaitDenial(t, func() error {
		_, e := api.CoreV1().ServiceAccounts(workers.Name).CreateToken(ctx, sa.Name, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{authority.Audience}}}, metav1.CreateOptions{})
		return e
	}, "cvk-identity-closed-audience")
	if _, err := authenticator.Authenticate(ctx, token); err != nil {
		t.Fatalf("policy must not block TokenReview: %v", err)
	}
	t.Run("authenticator RBAC excludes credentials and workload control", func(t *testing.T) {
		authorityAPI, e := kubernetes.NewForConfig(authCfg)
		if e != nil {
			t.Fatal(e)
		}
		for _, attrs := range []authorizationv1.ResourceAttributes{{Verb: "get", Resource: "secrets", Namespace: workers.Name}, {Verb: "create", Resource: "serviceaccounts", Subresource: "token", Namespace: workers.Name, Name: sa.Name}, {Verb: "create", Resource: "pods", Subresource: "exec", Namespace: workers.Name, Name: pod.Name}, {Verb: "impersonate", Resource: "serviceaccounts", Namespace: protectedNS, Name: "cvk-identity-admin"}} {
			review, e := authorityAPI.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attrs}}, metav1.CreateOptions{})
			if e != nil || review.Status.Allowed {
				t.Fatalf("authenticator has an excessive grant: %v", e)
			}
		}
	})
	adminCfg := rest.CopyConfig(cfg)
	adminCfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + protectedNS + ":cvk-identity-admin"}
	admin, e := client.New(adminCfg, client.Options{Scheme: scheme})
	if e != nil {
		t.Fatal(e)
	}
	writer, e := client.New(authCfg, client.Options{Scheme: scheme})
	if e != nil {
		t.Fatal(e)
	}
	application := testPod(workloads.Name, "qualified-application")
	application.Spec.NodeName = virtualNode.Name
	mustCreate(t, ctx, bootstrap, application)
	profile := testProfile("durable-profile")
	profile.Spec.NamespaceUID = string(workloads.UID)
	profile.Spec.ServiceAccountUID = string(appSA.UID)
	mustCreate(t, ctx, admin, profile)
	enrollment := &identity.DeviceIdentityEnrollment{ObjectMeta: recordMeta("durable-enrollment"), Spec: identity.DeviceIdentityEnrollmentSpec{ClusterUID: uuidA, DeviceRef: identity.NamespacedObjectReference{Namespace: workers.Name, Name: device.Name, UID: device.UID}, NodeRef: identity.ObjectReference{Name: virtualNode.Name, UID: virtualNode.UID}, Epoch: 1, PlatformProfile: "iosxe-pilot", ManagementEndpoint: "https://device.invalid", ManagementTrustSHA256: strings.Repeat("a", 64), SUDISHA256: strings.Repeat("b", 64), ReferencePolicySHA256: profile.Spec.ReferencePolicySHA256}}
	mustCreate(t, ctx, admin, enrollment)
	policy, e := profile.Contract()
	if e != nil {
		t.Fatal(e)
	}
	policyHash, e := policy.Digest()
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().Unix()
	contract := workloadidentity.Binding{Version: workloadidentity.Version, ProfileUID: string(profile.UID), ProfileRevision: 1, ProfileSHA256: policyHash, SPIFFEID: policy.SPIFFEID, PlatformProfile: policy.PlatformProfile, Artifacts: policy.Artifacts, ReferencePolicySHA256: policy.ReferencePolicySHA256, Placement: workloadidentity.Placement{ClusterUID: uuidA, NamespaceUID: string(workloads.UID), ServiceAccountUID: string(appSA.UID), PodUID: string(application.UID), ContainerName: "app", ContainerIndex: 0, CiscoDeviceUID: string(device.UID), NodeUID: string(virtualNode.UID), DeviceEnrollmentUID: string(enrollment.UID), DeviceEnrollmentEpoch: 1, PlacementRevision: 1, AppLocator: "qualification-app"}, ActivationEpoch: 1, RuntimeIncarnation: "synthetic-runtime", ProcessInstance: strings.Repeat("e", 64), Generation: 1, AuthorizedAt: now, NotAfter: now + 120}
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	uri, e := url.Parse(contract.SPIFFEID)
	if e != nil {
		t.Fatal(e)
	}
	csr, e := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{URIs: []*url.URL{uri}}, key)
	if e != nil {
		t.Fatal(e)
	}
	parsed, e := x509.ParseCertificateRequest(csr)
	if e != nil {
		t.Fatal(e)
	}
	digest := func(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }
	contract.CSRSHA256 = digest(csr)
	contract.SPKISHA256 = digest(parsed.RawSubjectPublicKeyInfo)
	makeBinding := func(name string) *identity.WorkloadIdentityBinding {
		raw, e := contract.Canonical()
		if e != nil {
			t.Fatal(e)
		}
		hash, e := contract.Digest()
		if e != nil {
			t.Fatal(e)
		}
		record := &identity.WorkloadIdentityBinding{ObjectMeta: recordMeta(name), Spec: identity.WorkloadIdentityBindingSpec{ProfileRef: identity.ObjectReference{Name: profile.Name, UID: profile.UID}, EnrollmentRef: identity.ObjectReference{Name: enrollment.Name, UID: enrollment.UID}, ContractJSON: string(raw), SHA256: hash}}
		mustCreate(t, ctx, writer, record)
		return record
	}
	binding := makeBinding("durable-binding-1")
	resolver := &liveRecordFixture{reader: bootstrap, profile: profile, enrollment: enrollment, contract: contract, worker: caller.Identity}
	private := t.TempDir()
	if e := os.Chmod(private, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(private, "authority.db")
	store, e := authority.CreateDurableStore(path, uuidB, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = store.Close() })
	boundary, e := authority.NewFake(authenticator, resolver, store, time.Now)
	if e != nil {
		t.Fatal(e)
	}
	request := authority.Request{Binding: identity.ObjectReference{Name: binding.Name, UID: binding.UID}, Credential: token, CSRDER: csr}
	handle, e := boundary.Reserve(ctx, request)
	if e != nil {
		t.Fatal(e)
	}
	handle, e = boundary.BeginSigning(ctx, request, handle)
	if e != nil {
		t.Fatal(e)
	}
	if e := store.Close(); e != nil {
		t.Fatal(e)
	}
	store, e = authority.OpenDurableStore(path, uuidB, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	boundary, e = authority.NewFake(authenticator, resolver, store, time.Now)
	if e != nil {
		t.Fatal(e)
	}
	t.Run("durable signing fence survives reopening with authenticated worker", func(t *testing.T) {
		if _, e := boundary.BeginSigning(ctx, request, handle); !errors.Is(e, authority.ErrConflict) {
			t.Fatalf("signing replay after reopen: %v", e)
		}
		result := authority.FakeResult{BindingSHA256: binding.Spec.SHA256, SPIFFEID: contract.SPIFFEID, CSRSHA256: contract.CSRSHA256, SPKISHA256: contract.SPKISHA256, NotAfter: contract.NotAfter}
		var e error
		handle, e = boundary.SimulateAcceptance(ctx, request, handle, result)
		if e != nil {
			t.Fatal(e)
		}
		if credential, e := boundary.Issue(ctx, handle); credential != nil || !errors.Is(e, workloadidentity.ErrUnavailable) {
			t.Fatal("real issuance became available")
		}
	})
	contract.Generation = 2
	resolver.contract = contract
	binding = makeBinding("durable-binding-2")
	request.Binding = identity.ObjectReference{Name: binding.Name, UID: binding.UID}
	handle, e = boundary.Reserve(ctx, request)
	if e != nil {
		t.Fatal(e)
	}
	handle, e = boundary.BeginSigning(ctx, request, handle)
	if e != nil {
		t.Fatal(e)
	}
	handle, e = boundary.MarkUncertain(handle)
	if e != nil {
		t.Fatal(e)
	}
	handle, e = boundary.Revoke(handle)
	if e != nil {
		t.Fatal(e)
	}
	if e := store.Close(); e != nil {
		t.Fatal(e)
	}
	store, e = authority.OpenDurableStore(path, uuidB, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	boundary, e = authority.NewFake(authenticator, resolver, store, time.Now)
	if e != nil {
		t.Fatal(e)
	}
	contract.Generation = 3
	resolver.contract = contract
	binding = makeBinding("durable-binding-3")
	request.Binding = identity.ObjectReference{Name: binding.Name, UID: binding.UID}
	t.Run("uncertain revocation remains fenced across disk reopen", func(t *testing.T) {
		if _, e := boundary.Reserve(ctx, request); !errors.Is(e, authority.ErrFenced) {
			t.Fatalf("unresolved attempt released after reopen: %v", e)
		}
		txs, e := store.Transactions(handle.StreamSHA256)
		if e != nil || len(txs) != 2 || txs[1].Phase != identity.GenerationRevoked || !txs[1].Unresolved {
			t.Fatalf("durable history missing or unresolved fence lost: %v", e)
		}
	})
	t.Run("live policy revocation and Pod deletion are rechecked", func(t *testing.T) {
		profile.Status.Revoked = true
		if e := admin.Status().Update(ctx, profile); e != nil {
			t.Fatal(e)
		}
		if _, e := boundary.Reserve(ctx, request); !errors.Is(e, authority.ErrDenied) {
			t.Fatalf("revoked profile was not rechecked before storage: %v", e)
		}
		if e := bootstrap.Delete(ctx, pod, client.GracePeriodSeconds(0)); e != nil {
			t.Fatal(e)
		}
		if _, e := authenticator.Authenticate(ctx, token); !errors.Is(e, authority.ErrDenied) {
			t.Fatalf("deleted worker retained authentication: %v", e)
		}
	})
}

func controllerOwner(apiVersion, kind string, obj client.Object) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: obj.GetName(), UID: obj.GetUID(), Controller: ptr.To(true), BlockOwnerDeletion: ptr.To(true)}
}

// TokenRequest responses and TokenReview bodies contain bearer credentials.
// Keep even verbose client-go logging silent for the isolated qualification.
func privateIdentityTestContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	ctx = klog.NewContext(ctx, logr.Discard())
	if klog.FromContext(ctx).GetSink() != nil {
		t.Fatal("private token qualification requires contextual logging")
	}
	return ctx
}

// Only the protected records are live here. Approval/evidence/current runtime
// fields are test fixtures and must not be mistaken for product intent resolution.
type liveRecordFixture struct {
	reader     client.Reader
	profile    *identity.WorkloadIdentityProfile
	enrollment *identity.DeviceIdentityEnrollment
	contract   workloadidentity.Binding
	worker     authority.WorkerIdentity
}

func (r *liveRecordFixture) Resolve(ctx context.Context, ref identity.ObjectReference) (authority.Snapshot, error) {
	b := &identity.WorkloadIdentityBinding{}
	p := &identity.WorkloadIdentityProfile{}
	e := &identity.DeviceIdentityEnrollment{}
	for _, entry := range []struct {
		name string
		obj  client.Object
	}{{ref.Name, b}, {r.profile.Name, p}, {r.enrollment.Name, e}} {
		if err := r.reader.Get(ctx, client.ObjectKey{Name: entry.name}, entry.obj); err != nil {
			return authority.Snapshot{}, err
		}
	}
	now := time.Now()
	c := r.contract
	return authority.Snapshot{Binding: b, Profile: p, Enrollment: e, CurrentPlacement: c.Placement, CurrentWorker: r.worker, WorkerLive: true, WorkloadLive: true, ObservedAt: now, ValidUntil: now.Add(10 * time.Second), Entitlement: authority.Entitlement{ProfileUID: string(p.UID), ProfileSHA256: c.ProfileSHA256, NamespaceUID: c.Placement.NamespaceUID, ServiceAccountUID: c.Placement.ServiceAccountUID, PodUID: c.Placement.PodUID}, Evidence: authority.Evidence{Approved: true, EnrollmentUID: string(e.UID), EnrollmentEpoch: 1, PlatformProfile: e.Spec.PlatformProfile, ManagementEndpoint: e.Spec.ManagementEndpoint, ManagementTrustSHA256: e.Spec.ManagementTrustSHA256, SUDISHA256: e.Spec.SUDISHA256, ReferencePolicySHA256: e.Spec.ReferencePolicySHA256, ActivationEpoch: c.ActivationEpoch, RuntimeIncarnation: c.RuntimeIncarnation, ProcessInstance: c.ProcessInstance}}, nil
}
