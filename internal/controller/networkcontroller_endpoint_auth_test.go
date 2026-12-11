// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"reflect"
	"testing"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func expectedControllerAuthBinding(controller *ciskov1.NetworkController) *rbacv1.ClusterRoleBinding {
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: networkControllerWorkerAuthBindingName(controller)}}
	setNetworkControllerWorkerMetadata(binding, controller, networkControllerWorkerLabels(networkControllerWorkerName(controller.Name)))
	binding.Annotations[networkControllerNamespaceAnnotation] = controller.Namespace
	binding.RoleRef = networkControllerWorkerAuthRoleRef()
	binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: controller.Namespace, Name: networkControllerWorkerName(controller.Name)}}
	return binding
}

func TestNetworkControllerEndpointAuthBindingAndRetirement(t *testing.T) {
	ensureFoundationTestControllerRegistered()
	ctx := context.Background()
	controller := validNetworkController("endpoint-auth", testNetworkControllerType)
	r, kubeClient := newNetworkControllerReconciler(t, controller)
	reconcileNetworkController(t, r, controller)
	key := client.ObjectKey{Name: networkControllerWorkerAuthBindingName(controller)}
	var binding rbacv1.ClusterRoleBinding
	if err := kubeClient.Get(ctx, key, &binding); err != nil {
		t.Fatal(err)
	}
	if err := validateNetworkControllerWorkerAuthBinding(&binding, controller); err != nil {
		t.Fatal(err)
	}
	requests := networkControllerWorkerRequests(ctx, &binding)
	if len(requests) != 1 || requests[0].NamespacedName != client.ObjectKeyFromObject(controller) {
		t.Fatalf("cluster binding event mapped incorrectly: %v", requests)
	}
	if gone, err := r.quiesceWorker(ctx, controller); err != nil || gone {
		t.Fatalf("worker retirement first pass=%v,%v", gone, err)
	}
	if err := kubeClient.Get(ctx, key, &binding); err != nil {
		t.Fatalf("auth revoked before foreground worker deletion: %v", err)
	}
	if gone, err := r.quiesceWorker(ctx, controller); err != nil || gone {
		t.Fatalf("auth revocation pass=%v,%v", gone, err)
	}
	if err := kubeClient.Get(ctx, key, &binding); !apierrors.IsNotFound(err) {
		t.Fatalf("auth binding not revoked: %v", err)
	}
	var account corev1.ServiceAccount
	if err := kubeClient.Get(ctx, client.ObjectKey{Namespace: controller.Namespace, Name: networkControllerWorkerName(controller.Name)}, &account); err != nil {
		t.Fatalf("account removed before confirmed revocation: %v", err)
	}
	for i := 0; i < 3; i++ {
		gone, err := r.quiesceWorker(ctx, controller)
		if err != nil {
			t.Fatal(err)
		}
		if gone {
			return
		}
	}
	t.Fatal("worker retirement did not finish")
}

func TestNetworkControllerEndpointAuthRejectsBindingCollision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*rbacv1.ClusterRoleBinding)
	}{
		{"role", func(b *rbacv1.ClusterRoleBinding) { b.RoleRef.Name = "cluster-admin" }},
		{"subject", func(b *rbacv1.ClusterRoleBinding) { b.Subjects[0].Namespace = "other" }},
		{"uid", func(b *rbacv1.ClusterRoleBinding) { b.Annotations[networkControllerUIDAnnotation] = "old-uid" }},
		{"namespace", func(b *rbacv1.ClusterRoleBinding) { b.Annotations[networkControllerNamespaceAnnotation] = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			controller := validNetworkController("collision-auth", testNetworkControllerType)
			binding := expectedControllerAuthBinding(controller)
			tc.mutate(binding)
			r, kubeClient := newNetworkControllerReconciler(t, controller, binding)
			account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: networkControllerWorkerName(controller.Name), Namespace: controller.Namespace}}
			if err := r.reconcileWorkerEndpointAuth(context.Background(), controller, account); err == nil {
				t.Fatal("foreign binding accepted")
			}
			if _, err := r.revokeWorkerEndpointAuth(context.Background(), controller); err == nil {
				t.Fatal("foreign binding deleted")
			}
			var actual rbacv1.ClusterRoleBinding
			if err := kubeClient.Get(context.Background(), client.ObjectKeyFromObject(binding), &actual); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual.Subjects, binding.Subjects) || actual.RoleRef != binding.RoleRef || !reflect.DeepEqual(actual.Annotations, binding.Annotations) {
				t.Fatal("foreign binding mutated")
			}
		})
	}
}

func TestNetworkControllerEndpointAuthRejectsBroadenedRole(t *testing.T) {
	controller := validNetworkController("broad-auth", testNetworkControllerType)
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: managedprotocol.WorkerEndpointAuthClusterRole}, Rules: managedprotocol.WorkerClusterRoleContracts()[managedprotocol.WorkerEndpointAuthClusterRole]}
	role.Rules = append(role.Rules, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
	r, kubeClient := newNetworkControllerReconciler(t, controller, role)
	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: networkControllerWorkerName(controller.Name), Namespace: controller.Namespace}}
	if err := r.reconcileWorkerEndpointAuth(context.Background(), controller, account); err == nil {
		t.Fatal("broadened auth role accepted")
	}
	var binding rbacv1.ClusterRoleBinding
	if err := kubeClient.Get(context.Background(), client.ObjectKey{Name: networkControllerWorkerAuthBindingName(controller)}, &binding); !apierrors.IsNotFound(err) {
		t.Fatalf("broadened role was bound: %v", err)
	}
}

func TestNetworkControllerEndpointAuthRejectsRecreatedControllerStaleGrant(t *testing.T) {
	ensureFoundationTestControllerRegistered()
	old := validNetworkController("recreated-auth", testNetworkControllerType)
	oldBinding := expectedControllerAuthBinding(old)
	current := old.DeepCopy()
	current.UID = types.UID("new-controller-uid")
	r, kubeClient := newNetworkControllerReconciler(t, current, oldBinding)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(current)}); err == nil {
		t.Fatal("recreated controller reused a ServiceAccount with an old direct grant")
	}
	workerKey := client.ObjectKey{Namespace: current.Namespace, Name: networkControllerWorkerName(current.Name)}
	for _, object := range []client.Object{&corev1.ServiceAccount{}, &appsv1.Deployment{}} {
		if err := kubeClient.Get(context.Background(), workerKey, object); !apierrors.IsNotFound(err) {
			t.Fatalf("stale grant allowed worker identity or Deployment creation (%T): %v", object, err)
		}
	}
	if networkControllerWorkerAuthBindingName(old) == networkControllerWorkerAuthBindingName(current) {
		t.Fatal("recreated controller reused auth binding")
	}
	if gone, err := r.revokeWorkerEndpointAuth(context.Background(), current); err == nil || gone {
		t.Fatal("recreated controller claimed revocation while old grant still authorizes the same ServiceAccount")
	}
	var actual rbacv1.ClusterRoleBinding
	if err := kubeClient.Get(context.Background(), client.ObjectKeyFromObject(oldBinding), &actual); err != nil {
		t.Fatalf("old controller grant changed: %v", err)
	}
	if err := validateNetworkControllerWorkerAuthBinding(&actual, old); err != nil {
		t.Fatal(err)
	}
}
