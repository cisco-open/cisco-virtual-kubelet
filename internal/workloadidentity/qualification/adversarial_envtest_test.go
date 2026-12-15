// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build envtest

package qualification

import (
	"context"
	"strings"
	"testing"
	"time"

	identity "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The extra grants are deliberately test-only. They prove admission still
// rejects protected operations even when RBAC would allow them; they are never
// copied into a chart or the qualification RBAC manifest. They grant neither
// impersonation nor writes to admission policies/bindings.
func testAdversarialAdmission(t *testing.T, ctx context.Context, bootstrap client.Client, cfg *rest.Config, scheme *runtime.Scheme, protectedPod *corev1.Pod) {
	t.Helper()
	const account = "adversarial"
	const namespace = "identity-workers"
	const roleName = "cvk-identity-adversarial-test-only"
	mustCreate(t, ctx, bootstrap, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: account, Namespace: namespace}})
	subject := []rbacv1.Subject{{Kind: "ServiceAccount", Name: account, Namespace: namespace}}
	mustCreate(t, ctx, bootstrap, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: roleName + "-standard"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cisco-virtual-kubelet"}, Subjects: subject,
	})
	mustCreate(t, ctx, bootstrap, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: roleName}, Rules: []rbacv1.PolicyRule{
		{APIGroups: []string{"identity.cisco.vk"}, Resources: []string{"deviceidentityenrollments", "deviceidentityenrollments/status", "workloadidentityprofiles", "workloadidentityprofiles/status", "workloadidentitybindings", "workloadidentitybindings/status", "workloadidentitygenerations", "workloadidentitygenerations/status"}, Verbs: []string{"get", "create", "update", "patch", "delete"}},
		{APIGroups: []string{""}, Resources: []string{"namespaces"}, ResourceNames: []string{protectedNS}, Verbs: []string{"get", "delete"}},
		{APIGroups: []string{""}, Resources: []string{"serviceaccounts"}, ResourceNames: []string{"cvk-identity-admin", "cvk-identity-fake-authority"}, Verbs: []string{"get", "update", "patch", "delete"}},
		{APIGroups: []string{""}, Resources: []string{"serviceaccounts/token"}, Verbs: []string{"create"}},
		{APIGroups: []string{""}, Resources: []string{"pods", "pods/status", "pods/ephemeralcontainers", "pods/resize", "pods/exec", "pods/attach", "pods/portforward"}, Verbs: []string{"get", "create", "update", "patch", "delete"}},
		{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles", "clusterrolebindings"}, ResourceNames: []string{"cvk-identity-record-admin", "cvk-identity-fake-authority", "cvk-identity-worker-authenticator"}, Verbs: []string{"get", "delete"}},
	}})
	mustCreate(t, ctx, bootstrap, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: roleName},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: roleName}, Subjects: subject,
	})
	actorCfg := rest.CopyConfig(cfg)
	actorCfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + namespace + ":" + account}
	actor, err := client.New(actorCfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	actorAPI, err := kubernetes.NewForConfig(actorCfg)
	if err != nil {
		t.Fatal(err)
	}
	// Positive RBAC control: do not mistake stale authorization caches for
	// policy denials. This GET has no validating admission hook.
	if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		err := actor.Get(ctx, client.ObjectKey{Name: protectedNS}, &corev1.Namespace{})
		if apierrors.IsForbidden(err) {
			return false, nil
		}
		return err == nil, err
	}); err != nil {
		t.Fatalf("test-only adversarial grants did not become effective: %v", err)
	}

	t.Run("admission holds despite additional identity and namespace grants", func(t *testing.T) {
		admissionDenied(t, actor.Create(ctx, testProfile("adversarial-profile"), client.DryRunAll), "cvk-identity-record-writers")
		for _, record := range []client.Object{
			&identity.DeviceIdentityEnrollment{ObjectMeta: metav1.ObjectMeta{Name: "device-enrollment"}},
			&identity.WorkloadIdentityProfile{ObjectMeta: metav1.ObjectMeta{Name: "app-profile"}},
			&identity.WorkloadIdentityBinding{ObjectMeta: metav1.ObjectMeta{Name: "binding"}},
			&identity.WorkloadIdentityGeneration{ObjectMeta: metav1.ObjectMeta{Name: "generation-1"}},
		} {
			mustGet(t, ctx, bootstrap, record)
			admissionDenied(t, actor.Delete(ctx, record, client.DryRunAll), "cvk-identity-record-writers")
			// Changing only metadata avoids a CRD spec-immutability denial masking
			// the native admission writer/status protection being tested.
			record.SetAnnotations(map[string]string{"qualification.invalid/takeover": "true"})
			admissionDenied(t, actor.Update(ctx, record, client.DryRunAll), "cvk-identity-record-writers")
			admissionDenied(t, actor.Status().Update(ctx, record, client.DryRunAll), "cvk-identity-record-writers")
		}
		admissionDenied(t, actor.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: protectedNS}}, client.DryRunAll), "cvk-identity-protected-namespace")
		for _, name := range []string{"cvk-identity-admin", "cvk-identity-fake-authority"} {
			sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: protectedNS}}
			mustGet(t, ctx, bootstrap, sa)
			sa.Annotations = map[string]string{"qualification.invalid/takeover": "true"}
			admissionDenied(t, actor.Update(ctx, sa, client.DryRunAll), "cvk-identity-protected-namespace")
		}
		admissionDenied(t, actor.Delete(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "cvk-identity-fake-authority"}}, client.DryRunAll), "cvk-identity-protected-namespace")
		admissionDenied(t, actor.Delete(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "cvk-identity-worker-authenticator"}}, client.DryRunAll), "cvk-identity-protected-namespace")
		admissionDenied(t, actor.Delete(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "cvk-identity-worker-authenticator"}}, client.DryRunAll), "cvk-identity-protected-namespace")
	})

	t.Run("closed selector applies to empty unknown and status-injected claims", func(t *testing.T) {
		for _, claims := range []map[string]string{{profileAnnotation: ""}, {"workload-identity.cisco.vk/unrecognized": "claim"}} {
			pod := testPod("identity-workloads", "adversarial-selected")
			pod.Annotations = claims
			admissionDenied(t, actor.Create(ctx, pod, client.DryRunAll), "cvk-identity-closed-selection")
		}
		ordinary := testPod("identity-workloads", "adversarial-ordinary")
		mustCreate(t, ctx, actor, ordinary)
		selected := ordinary.DeepCopy()
		selected.Annotations = map[string]string{profileAnnotation: "copied"}
		admissionDenied(t, actor.Status().Update(ctx, selected, client.DryRunAll), "cvk-identity-closed-selection")
		admissionDenied(t, actor.Update(ctx, selected, client.DryRunAll), "cvk-identity-closed-selection")
		// Positive control: normal status updates and deletion stay available.
		ordinary.Status.Phase = corev1.PodPending
		if err := actor.Status().Update(ctx, ordinary); err != nil {
			t.Fatalf("ordinary status was blocked: %v", err)
		}
		if err := actor.Delete(ctx, ordinary); err != nil {
			t.Fatalf("ordinary deletion was blocked: %v", err)
		}
	})

	t.Run("protected namespace CONNECT denial is independent of RBAC", func(t *testing.T) {
		for _, subresource := range []string{"exec", "attach", "portforward"} {
			t.Run(subresource, func(t *testing.T) {
				request := actorAPI.CoreV1().RESTClient().Post().Namespace(protectedNS).Resource("pods").Name(protectedPod.Name).SubResource(subresource)
				switch subresource {
				case "exec":
					request = request.Param("container", "app").Param("command", "true").Param("stdout", "true")
				case "attach":
					request = request.Param("container", "app").Param("stdout", "true")
				case "portforward":
					request = request.Param("ports", "8080")
				}
				// No workload or kubelet is running in this isolated control plane.
				// Only the named policy's denial counts; routing/upgrade errors fail.
				admissionDenied(t, request.Do(ctx).Error(), "cvk-identity-protected-namespace")
			})
		}
	})

	t.Run("token minting and projection remain closed with explicit grants", func(t *testing.T) {
		request := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{"cvk-workload-identity"}}}
		_, err := actorAPI.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, account, request, metav1.CreateOptions{})
		admissionDenied(t, err, "cvk-identity-closed-audience")
		// Outside the closed audience, the protected namespace still refuses a
		// broad worker's attempt to mint a protected authority account token.
		request = &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{"identity-qualification-api-only"}}}
		_, err = actorAPI.CoreV1().ServiceAccounts(protectedNS).CreateToken(ctx, "cvk-identity-fake-authority", request, metav1.CreateOptions{})
		admissionDenied(t, err, "cvk-identity-protected-namespace")
		pod := testPod("identity-workloads", "adversarial-projection")
		pod.Spec.Volumes = []corev1.Volume{{Name: "identity-token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "cvk-workload-identity", Path: "token"}}}}}}}
		admissionDenied(t, actor.Create(ctx, pod, client.DryRunAll), "cvk-identity-closed-selection")
		// Positive control for the TokenRequest resource type. The short-lived
		// token has no enrollment audience and is discarded without logging.
		bootstrapAPI, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		expiry := int64(600)
		result, err := bootstrapAPI.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, account, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{"identity-qualification-api-only"}, ExpirationSeconds: &expiry}}, metav1.CreateOptions{})
		if err != nil || result.Status.Token == "" {
			t.Fatalf("non-enrollment TokenRequest positive control failed: %v", err)
		}
	})

	t.Run("actual Standard role cannot impersonate protected service accounts", func(t *testing.T) {
		standardCfg := rest.CopyConfig(cfg)
		standardCfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:identity-workers:standard"}
		standardAPI, err := kubernetes.NewForConfig(standardCfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"cvk-identity-admin", "cvk-identity-fake-authority"} {
			review, err := standardAPI.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: protectedNS, Verb: "impersonate", Resource: "serviceaccounts", Name: name}}}, metav1.CreateOptions{})
			if err != nil || review.Status.Allowed {
				t.Fatalf("Standard worker can impersonate protected ServiceAccount %s: %v", name, err)
			}
		}
	})
}

func admissionDenied(t *testing.T, err error, policy string) {
	t.Helper()
	if (!apierrors.IsForbidden(err) && !apierrors.IsInvalid(err)) || !strings.Contains(err.Error(), policy) {
		t.Fatalf("expected denial by admission policy %s, got %v", policy, err)
	}
}
