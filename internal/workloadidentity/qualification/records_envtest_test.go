// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build envtest

package qualification

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const protectedNS = "cvk-identity-system"
const retainFinalizer = "workload-identity.cisco.vk/retain"
const profileAnnotation = "workload-identity.cisco.vk/profile"
const uuidA = "123e4567-e89b-12d3-a456-426614174000"
const uuidB = "223e4567-e89b-12d3-a456-426614174000"

func TestEnvtest_IdentityRecordsAndClosedAuthorizationBoundary(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	no := false
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join(root, "config/identity/crds")}, ErrorIfCRDPathMissing: true, UseExistingCluster: &no}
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
	bootstrap, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ctx = privateIdentityTestContext(t, ctx)
	applyFile(t, ctx, bootstrap, filepath.Join(root, "config/identity/rbac.yaml"))
	applyFile(t, ctx, bootstrap, filepath.Join(root, "config/identity/worker-auth-rbac.yaml"))
	for _, name := range []string{"identity-workloads", "identity-workers"} {
		mustCreate(t, ctx, bootstrap, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	}
	for _, item := range []struct{ ns, name string }{{"identity-workloads", "app"}, {"identity-workers", "standard"}} {
		mustCreate(t, ctx, bootstrap, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: item.name, Namespace: item.ns}})
	}
	legacy := testPod("identity-workloads", "previous-selection")
	legacy.Annotations = map[string]string{profileAnnotation: "copied"}
	mustCreate(t, ctx, bootstrap, legacy)
	mustCreate(t, ctx, bootstrap, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "identity-test-node"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "127.0.0.1"}}}})
	protectedPod := testPod(protectedNS, "authority-fixture")
	protectedPod.Spec.ServiceAccountName = "cvk-identity-fake-authority"
	mustCreate(t, ctx, bootstrap, protectedPod)
	applyStandardWorkerRole(t, ctx, bootstrap, root)
	actor := func(name string) (client.Client, *kubernetes.Clientset) {
		config := rest.CopyConfig(cfg)
		config.Impersonate = rest.ImpersonationConfig{UserName: name}
		c, e := client.New(config, client.Options{Scheme: scheme})
		if e != nil {
			t.Fatal(e)
		}
		k, e := kubernetes.NewForConfig(config)
		if e != nil {
			t.Fatal(e)
		}
		return c, k
	}
	admin, _ := actor("system:serviceaccount:" + protectedNS + ":cvk-identity-admin")
	authority, authorityAPI := actor("system:serviceaccount:" + protectedNS + ":cvk-identity-fake-authority")
	worker, workerAPI := actor("system:serviceaccount:identity-workers:standard")
	applyFile(t, ctx, bootstrap, filepath.Join(root, "config/identity/admission.yaml"))
	// Actual dry-run denials warm the admission/RBAC caches without storing an
	// unauthorized object while the API's policy informers initialize.
	awaitDenial(t, func() error { return bootstrap.Create(ctx, testProfile("probe"), client.DryRunAll) }, "cvk-identity-record-writers")
	awaitDenial(t, func() error { return worker.Create(ctx, testPod(protectedNS, "probe"), client.DryRunAll) }, "cvk-identity-protected-namespace")
	selected := testPod("identity-workloads", "probe")
	selected.Annotations = map[string]string{profileAnnotation: "copied"}
	awaitDenial(t, func() error { return bootstrap.Create(ctx, selected.DeepCopy(), client.DryRunAll) }, "cvk-identity-closed-selection")
	tokenPod := testPod("identity-workloads", "token-probe")
	tokenPod.Spec.Volumes = []corev1.Volume{{Name: "token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "cvk-workload-identity", Path: "token"}}}}}}}
	awaitDenial(t, func() error { return bootstrap.Create(ctx, tokenPod.DeepCopy(), client.DryRunAll) }, "cvk-identity-closed-selection")
	profile := testProfile("app-profile")
	mustCreate(t, ctx, admin, profile)
	enrollment := &identity.DeviceIdentityEnrollment{ObjectMeta: recordMeta("device-enrollment"), Spec: identity.DeviceIdentityEnrollmentSpec{ClusterUID: uuidA, DeviceRef: identity.NamespacedObjectReference{Namespace: "devices", Name: "lab", UID: types.UID(uuidB)}, NodeRef: identity.ObjectReference{Name: "virtual-node", UID: types.UID(uuidA)}, Epoch: 1, PlatformProfile: "iosxe-pilot", ManagementEndpoint: "https://10.1.1.1:443", ManagementTrustSHA256: strings.Repeat("a", 64), SUDISHA256: strings.Repeat("b", 64), ReferencePolicySHA256: strings.Repeat("c", 64)}}
	mustCreate(t, ctx, admin, enrollment)
	policy, err := profile.Contract()
	if err != nil {
		t.Fatal(err)
	}
	policyDigest, err := policy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	contract := workloadidentity.Binding{Version: workloadidentity.Version, ProfileUID: string(profile.UID), ProfileRevision: uint64(profile.Spec.Revision), ProfileSHA256: policyDigest, SPIFFEID: policy.SPIFFEID, PlatformProfile: policy.PlatformProfile, Artifacts: policy.Artifacts, ReferencePolicySHA256: policy.ReferencePolicySHA256, Placement: workloadidentity.Placement{ClusterUID: uuidA, NamespaceUID: uuidA, ServiceAccountUID: uuidB, PodUID: uuidA, ContainerName: "app", ContainerIndex: 0, CiscoDeviceUID: uuidB, NodeUID: uuidA, DeviceEnrollmentUID: string(enrollment.UID), DeviceEnrollmentEpoch: 1, PlacementRevision: 1, AppLocator: "qualified-app"}, ActivationEpoch: 1, RuntimeIncarnation: "runtime-one", ProcessInstance: strings.Repeat("1", 64), Generation: 1, CSRSHA256: strings.Repeat("2", 64), SPKISHA256: strings.Repeat("3", 64), AuthorizedAt: now, NotAfter: now + 120}
	canonical, err := contract.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	digest, err := contract.Digest()
	if err != nil {
		t.Fatal(err)
	}
	binding := &identity.WorkloadIdentityBinding{ObjectMeta: recordMeta("binding"), Spec: identity.WorkloadIdentityBindingSpec{ProfileRef: identity.ObjectReference{Name: profile.Name, UID: profile.UID}, EnrollmentRef: identity.ObjectReference{Name: enrollment.Name, UID: enrollment.UID}, ContractJSON: string(canonical), SHA256: digest}}
	// Stored bindings are strictly decoded independently at the fake authority;
	// the API envelope does not attest or authorize these synthetic values.
	mustCreate(t, ctx, authority, binding)
	generation := &identity.WorkloadIdentityGeneration{ObjectMeta: recordMeta("generation-1"), Spec: identity.WorkloadIdentityGenerationSpec{StreamSHA256: strings.Repeat("e", 64), Generation: 1, BindingRef: identity.ObjectReference{Name: binding.Name, UID: binding.UID}, BindingSHA256: binding.Spec.SHA256}}
	mustCreate(t, ctx, authority, generation)

	t.Run("reserved writers and metadata", func(t *testing.T) {
		requireDenied(t, worker.Create(ctx, testProfile("worker-profile")), "worker created policy")
		requireDenied(t, authority.Create(ctx, testProfile("authority-profile")), "authority created policy")
		clone := binding.DeepCopy()
		clone.Name = "admin-binding"
		clone.UID = ""
		clone.ResourceVersion = ""
		requireDenied(t, admin.Create(ctx, clone), "admin created a binding")
		for _, caller := range []client.Client{bootstrap, admin, authority, worker} {
			copy := profile.DeepCopy()
			copy.Spec.SPIFFEID = "spiffe://cvk.example/forged"
			requireDenied(t, caller.Update(ctx, copy), "immutable policy rewritten")
			copy = profile.DeepCopy()
			copy.Finalizers = nil
			requireDenied(t, caller.Update(ctx, copy), "retention finalizer removed")
			requireDenied(t, caller.Delete(ctx, profile.DeepCopy()), "record deleted")
		}
		copy := profile.DeepCopy()
		copy.Annotations = map[string]string{"forged": "metadata"}
		// CRD status handling strips metadata changes before validation. Check
		// persisted state instead of claiming admission rejected the request.
		if err := admin.Status().Update(ctx, copy); err != nil {
			t.Fatal(err)
		}
		mustGet(t, ctx, bootstrap, profile)
		if len(profile.Annotations) != 0 {
			t.Fatal("status updated protected metadata")
		}
		copy = profile.DeepCopy()
		copy.Status.Revoked = true
		requireDenied(t, authority.Status().Update(ctx, copy), "authority revoked admin policy")
		copy = profile.DeepCopy()
		copy.Status.Revoked = true
		requireDenied(t, worker.Status().Update(ctx, copy), "ordinary worker wrote status")
		malformed := testProfile("missing-retention")
		malformed.Finalizers = nil
		requireDenied(t, admin.Create(ctx, malformed), "missing retention finalizer accepted")
		malformed = testProfile("owner-ref")
		malformed.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Namespace", Name: "identity-workloads", UID: types.UID(uuidA)}}
		requireDenied(t, admin.Create(ctx, malformed), "GC owner reference accepted")
	})
	t.Run("irreversible revocation and stale status writers", func(t *testing.T) {
		mustGet(t, ctx, bootstrap, profile)
		stale := profile.DeepCopy()
		profile.Status.Revoked = true
		if err := admin.Status().Update(ctx, profile); err != nil {
			t.Fatal(err)
		}
		stale.Status.Revoked = true
		if err := admin.Status().Update(ctx, stale); !apierrors.IsConflict(err) {
			t.Fatalf("stale status writer was not fenced: %v", err)
		}
		profile.Status.Revoked = false
		requireDenied(t, admin.Status().Update(ctx, profile), "revocation was cleared")
	})
	t.Run("generation transitions and retained uncertain fence", func(t *testing.T) {
		generation.Status.Phase = identity.GenerationPhase("accepted")
		requireDenied(t, authority.Status().Update(ctx, generation), "unsigned generation accepted")
		for _, phase := range []identity.GenerationPhase{"reserved", "sign-requested", "uncertain", "revoked"} {
			mustGet(t, ctx, bootstrap, generation)
			generation.Status.Phase = phase
			if err := authority.Status().Update(ctx, generation); err != nil {
				t.Fatalf("phase %s: %v", phase, err)
			}
		}
		generation.Status.Phase = "reserved"
		requireDenied(t, authority.Status().Update(ctx, generation), "spent generation reused")
		requireDenied(t, authority.Delete(ctx, generation), "generation tombstone deleted")
	})
	t.Run("closed selection cannot be copied or removed", func(t *testing.T) {
		requireDenied(t, worker.Create(ctx, selected.DeepCopy()), "copied selection admitted")
		current := legacy.DeepCopy()
		mustGet(t, ctx, bootstrap, current)
		current.Annotations = nil
		requireDenied(t, worker.Update(ctx, current), "selection removed")
		current = legacy.DeepCopy()
		mustGet(t, ctx, bootstrap, current)
		current.Annotations = nil
		requireDenied(t, worker.Status().Update(ctx, current), "selection removed through status")
		current = legacy.DeepCopy()
		mustGet(t, ctx, bootstrap, current)
		current.Status.Phase = corev1.PodPending
		if err := worker.Status().Update(ctx, current); err != nil {
			t.Fatalf("ordinary status cleanup blocked: %v", err)
		}
		if err := worker.Delete(ctx, current); err != nil {
			t.Fatalf("selected Pod deletion blocked: %v", err)
		}
		ordinary := testPod("identity-workloads", "ordinary")
		mustCreate(t, ctx, worker, ordinary)
		if err := worker.Delete(ctx, ordinary); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("standard worker cannot seize protected namespace", func(t *testing.T) {
		requireDenied(t, worker.Create(ctx, testPod(protectedNS, "stolen-token")), "protected Pod creation")
		copy := protectedPod.DeepCopy()
		mustGet(t, ctx, bootstrap, copy)
		copy.Labels = map[string]string{"takeover": "true"}
		requireDenied(t, worker.Update(ctx, copy), "protected Pod mutation")
		requireDenied(t, worker.Delete(ctx, copy), "protected Pod deletion")
		// The actual shipped worker can exec. Admission must reject CONNECT before
		// API-server proxying, even though no kubelet exists in this isolated test.
		err := workerAPI.CoreV1().RESTClient().Post().Namespace(protectedNS).Resource("pods").Name(protectedPod.Name).SubResource("exec").Param("container", "app").Param("command", "true").Param("stdout", "true").Do(ctx).Error()
		requireDenied(t, err, "protected Pod exec")
		requireDenied(t, worker.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: protectedNS}}), "protected namespace deletion")
		// Explicitly document the existing read boundary: no real issuer keys are
		// deployed here, and a namespace cannot defeat cluster-wide Secret reads.
		review, err := workerAPI.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: protectedNS, Verb: "get", Resource: "secrets"}}}, metav1.CreateOptions{})
		if err != nil || !review.Status.Allowed {
			t.Fatalf("shipped broad Secret read premise changed: %v %+v", err, review)
		}
		review, err = workerAPI.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: protectedNS, Verb: "impersonate", Resource: "serviceaccounts", Name: "cvk-identity-fake-authority"}}}, metav1.CreateOptions{})
		if err != nil || review.Status.Allowed {
			t.Fatalf("worker may impersonate protected caller: %v %+v", err, review)
		}
		_, err = authorityAPI.CoreV1().Secrets(protectedNS).List(ctx, metav1.ListOptions{})
		requireDenied(t, err, "fake authority read Secrets")
	})
	t.Run("reserved audience remains unavailable", func(t *testing.T) {
		requireDenied(t, worker.Create(ctx, tokenPod.DeepCopy()), "worker projected enrollment token")
		bootstrapAPI, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = bootstrapAPI.CoreV1().ServiceAccounts(protectedNS).CreateToken(ctx, "cvk-identity-fake-authority", &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{"cvk-workload-identity"}}}, metav1.CreateOptions{})
		requireDenied(t, err, "enrollment audience minted even by bootstrap admin")
	})
	testAdversarialAdmission(t, ctx, bootstrap, cfg, scheme, protectedPod)
	t.Run("namespace termination leaves retained cluster records", func(t *testing.T) {
		if err := bootstrap.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "identity-workloads"}}); err != nil {
			t.Fatal(err)
		}
		ns := &corev1.Namespace{}
		if err := bootstrap.Get(ctx, client.ObjectKey{Name: "identity-workloads"}, ns); err != nil {
			t.Fatal(err)
		}
		if ns.DeletionTimestamp == nil {
			t.Fatal("namespace not terminating")
		}
		for _, record := range []client.Object{profile, enrollment, binding, generation} {
			mustGet(t, ctx, bootstrap, record)
			if record.GetDeletionTimestamp() != nil || len(record.GetOwnerReferences()) != 0 {
				t.Fatal("record followed namespace deletion")
			}
		}
	})
}

func recordMeta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Finalizers: []string{retainFinalizer}}
}
func testProfile(name string) *identity.WorkloadIdentityProfile {
	return &identity.WorkloadIdentityProfile{ObjectMeta: recordMeta(name), Spec: identity.WorkloadIdentityProfileSpec{Revision: 1, NamespaceUID: uuidA, ServiceAccountUID: uuidB, SPIFFEID: "spiffe://cvk.example/app", PlatformProfile: "iosxe-pilot", Artifacts: identity.ArtifactDigests{SourceImageSHA256: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64), HelperManifestSHA256: strings.Repeat("c", 64), EffectiveConfigSHA256: strings.Repeat("d", 64)}, ReferencePolicySHA256: strings.Repeat("c", 64), PeerSPIFFEIDs: []string{}, MaxTTLSeconds: 120}}
}
func testPod(namespace, name string) *corev1.Pod {
	no := false
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Spec: corev1.PodSpec{AutomountServiceAccountToken: &no, ServiceAccountName: "app", NodeName: "identity-test-node", Containers: []corev1.Container{{Name: "app", Image: "example.invalid/never-started:test"}}}}
}
func mustCreate(t *testing.T, ctx context.Context, c client.Client, o client.Object) {
	t.Helper()
	if err := c.Create(ctx, o); err != nil {
		t.Fatalf("create %T/%s: %v", o, o.GetName(), err)
	}
}
func mustGet(t *testing.T, ctx context.Context, c client.Client, o client.Object) {
	t.Helper()
	if err := c.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
		t.Fatal(err)
	}
}
func requireDenied(t *testing.T, err error, label string) {
	t.Helper()
	if !apierrors.IsForbidden(err) && !apierrors.IsInvalid(err) {
		t.Fatalf("%s was not denied: %v", label, err)
	}
}
func awaitDenial(t *testing.T, probe func() error, needle string) {
	t.Helper()
	until := time.Now().Add(15 * time.Second)
	for {
		err := probe()
		if (apierrors.IsForbidden(err) || apierrors.IsInvalid(err)) && strings.Contains(strings.ToLower(err.Error()), needle) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if time.Now().After(until) {
			t.Fatal("admission did not enforce dry-run denial")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
func applyFile(t *testing.T, ctx context.Context, c client.Client, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	applyYAML(t, ctx, c, data, nil)
}
func applyYAML(t *testing.T, ctx context.Context, c client.Client, data []byte, filter func(*unstructured.Unstructured) bool) {
	t.Helper()
	decoder := yamlutil.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	for {
		o := &unstructured.Unstructured{}
		err := decoder.Decode(&o.Object)
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Object) == 0 || filter != nil && !filter(o) {
			continue
		}
		if err := c.Create(ctx, o); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("apply %s %s: %v", o.GetKind(), o.GetName(), err)
		}
	}
}
func applyStandardWorkerRole(t *testing.T, ctx context.Context, c client.Client, root string) {
	t.Helper()
	data, err := exec.CommandContext(ctx, "helm", "template", "cvk", filepath.Join(root, "charts/cisco-virtual-kubelet"), "--namespace", "identity-workers").CombinedOutput()
	if err != nil {
		t.Fatalf("helm: %v %s", err, data)
	}
	found := false
	applyYAML(t, ctx, c, data, func(o *unstructured.Unstructured) bool {
		if o.GetKind() == "ClusterRole" && o.GetName() == "cisco-virtual-kubelet" {
			found = true
			return true
		}
		return false
	})
	if !found {
		t.Fatal("actual Standard worker role missing")
	}
	mustCreate(t, ctx, c, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "identity-standard-worker-test"}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cisco-virtual-kubelet"}, Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "standard", Namespace: "identity-workers"}}})
}
