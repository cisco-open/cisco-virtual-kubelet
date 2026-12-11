// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build envtest

package controller

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestEnvtest_WorkerEndpointDelegationUsesClusterScope(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required for native rendered-role regression")
	}
	raw, err := exec.Command("helm", "template", "cvk", "../../charts/cisco-virtual-kubelet", "--namespace", "cvk-system", "--kube-version", "1.35.0", "--set", "topology.enabled=true", "--set", "controller.leaderElect=true", "--set", "rbac.profile=strict").CombinedOutput()
	if err != nil {
		t.Fatalf("helm: %v\n%s", err, raw)
	}
	_, roles := decodeWorkerEndpointChart(t, raw)
	testEnv := &envtest.Environment{}
	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testEnv.Stop(); err != nil {
			t.Error(err)
		}
	})
	admin, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	for _, namespace := range []string{"endpoint-workers", "cvk-system"} {
		if _, err := admin.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	roleNames := []string{managedprotocol.AppHostingReadOnlyClusterRole, managedprotocol.AppHostingReadWriteClusterRole, managedprotocol.NetworkManagementGlobalReadClusterRole, managedprotocol.WorkerEndpointAuthClusterRole}
	for _, name := range append(roleNames, "cisco-virtual-kubelet-controller") {
		role := roles[name]
		if role == nil {
			t.Fatalf("rendered role %s missing", name)
		}
		if _, err := admin.RbacV1().ClusterRoles().Create(ctx, role, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for i, name := range roleNames {
		account := "worker-" + string(rune('a'+i))
		_, err := admin.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: account}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
			Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: "endpoint-workers", Name: account}},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		workerConfig := rest.CopyConfig(cfg)
		workerConfig.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:endpoint-workers:" + account}
		worker, err := kubernetes.NewForConfig(workerConfig)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, err = worker.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: "not-a-real-token", Audiences: []string{"cisco-vk-worker"}}}, metav1.CreateOptions{})
			if err == nil || !time.Now().Before(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("%s cannot perform TokenReview: %v", name, err)
		}
		_, err = worker.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{User: "ungranted-scraper", NonResourceAttributes: &authorizationv1.NonResourceAttributes{Verb: "get", Path: "/metrics"}}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("%s cannot perform SubjectAccessReview: %v", name, err)
		}
		if _, err := worker.CoreV1().Secrets("endpoint-workers").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "cannot-replace-client-ca"}}, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
			t.Fatalf("%s can write client CA Secrets: %v", name, err)
		}
	}
	// The adapter delegation role must be cluster-bound. A namespaced binding
	// alone must not accidentally authorize either cluster-scoped review API.
	_, err = admin.RbacV1().RoleBindings("endpoint-workers").Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "namespace-only"}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: managedprotocol.WorkerEndpointAuthClusterRole}, Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: "endpoint-workers", Name: "namespace-only"}}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	namespaceConfig := rest.CopyConfig(cfg)
	namespaceConfig.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:endpoint-workers:namespace-only"}
	namespaceClient, _ := kubernetes.NewForConfig(namespaceConfig)
	if _, err := namespaceClient.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: "not-a-real-token"}}, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("namespace-only binding granted TokenReview: %v", err)
	}
	// Exercise the manager's native bind escalation check using rendered RBAC.
	_, err = admin.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "test-manager"}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cisco-virtual-kubelet-controller"}, Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: "cvk-system", Name: "manager"}}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	managerConfig := rest.CopyConfig(cfg)
	managerConfig.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:cvk-system:manager"}
	manager, _ := kubernetes.NewForConfig(managerConfig)
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-created-endpoint-auth"}, RoleRef: networkControllerWorkerAuthRoleRef(), Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: "endpoint-workers", Name: "adapter"}}}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err = manager.RbacV1().ClusterRoleBindings().Create(ctx, binding, metav1.CreateOptions{})
		if err == nil || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("manager cannot bind exact auth role: %v", err)
	}
	binding.Name = "manager-cannot-bind-admin"
	binding.RoleRef.Name = "cluster-admin"
	if _, err := manager.RbacV1().ClusterRoleBindings().Create(ctx, binding, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("manager bound unapproved role: %v", err)
	}
}
