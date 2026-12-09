// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"reflect"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const networkControllerNamespaceAnnotation = "cisco.vk/network-controller-namespace"

func networkControllerWorkerAuthBindingName(controller *ciskov1.NetworkController) string {
	return "cisco-vk-controller-auth-" + string(controller.UID)
}

func networkControllerWorkerAuthRoleRef() rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: managedprotocol.WorkerEndpointAuthClusterRole}
}

func validateNetworkControllerWorkerAuthBinding(binding *rbacv1.ClusterRoleBinding, controller *ciskov1.NetworkController) error {
	wantSubjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: controller.Namespace, Name: networkControllerWorkerName(controller.Name)}}
	if controller.UID == "" || binding.Name != networkControllerWorkerAuthBindingName(controller) ||
		binding.Namespace != "" || len(binding.OwnerReferences) != 0 ||
		binding.Annotations[networkControllerNamespaceAnnotation] != controller.Namespace ||
		binding.Annotations[networkControllerNameAnnotation] != controller.Name ||
		binding.Annotations[networkControllerUIDAnnotation] != string(controller.UID) ||
		binding.RoleRef != networkControllerWorkerAuthRoleRef() || !reflect.DeepEqual(binding.Subjects, wantSubjects) {
		return fmt.Errorf("controller worker endpoint ClusterRoleBinding %q does not match the exact controller identity and grant", binding.Name)
	}
	return nil
}

func (r *NetworkControllerReconciler) endpointAuthReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// Binding names alone do not fence ServiceAccount incarnations: RBAC subjects
// use namespace/name. Refuse stale or additive direct grants before reusing an
// adapter identity, and before claiming that its endpoint delegation is gone.
func (r *NetworkControllerReconciler) auditWorkerEndpointAuthBindings(ctx context.Context, controller *ciskov1.NetworkController, allowCurrent bool) (bool, error) {
	var bindings rbacv1.ClusterRoleBindingList
	if err := r.endpointAuthReader().List(ctx, &bindings); err != nil {
		return false, fmt.Errorf("audit controller worker endpoint grants: %w", err)
	}
	account := networkControllerWorkerName(controller.Name)
	username := "system:serviceaccount:" + controller.Namespace + ":" + account
	found := false
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		matches := false
		for _, subject := range binding.Subjects {
			matches = matches || subject.Kind == rbacv1.ServiceAccountKind && subject.Namespace == controller.Namespace && subject.Name == account ||
				subject.Kind == rbacv1.UserKind && subject.Name == username
		}
		if !matches {
			continue
		}
		if !allowCurrent || binding.Name != networkControllerWorkerAuthBindingName(controller) {
			return false, fmt.Errorf("controller worker ServiceAccount %s/%s has unexpected direct ClusterRoleBinding %s; remove stale or foreign grants before reuse", controller.Namespace, account, binding.Name)
		}
		if err := validateNetworkControllerWorkerAuthBinding(binding, controller); err != nil {
			return false, err
		}
		found = true
	}
	return found, nil
}

func (r *NetworkControllerReconciler) reconcileWorkerEndpointAuth(ctx context.Context, controller *ciskov1.NetworkController, account *corev1.ServiceAccount) error {
	if controller.UID == "" || account.Namespace != controller.Namespace || account.Name != networkControllerWorkerName(controller.Name) {
		return fmt.Errorf("controller worker endpoint authorization requires exact controller and ServiceAccount identity")
	}
	var role rbacv1.ClusterRole
	if err := r.endpointAuthReader().Get(ctx, client.ObjectKey{Name: managedprotocol.WorkerEndpointAuthClusterRole}, &role); err != nil {
		return fmt.Errorf("read controller worker endpoint authorization role: %w", err)
	}
	if err := managedprotocol.ValidateWorkerClusterRole(&role); err != nil {
		return fmt.Errorf("refuse controller worker endpoint authorization role: %w", err)
	}
	if _, err := r.auditWorkerEndpointAuthBindings(ctx, controller, true); err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: networkControllerWorkerAuthBindingName(controller)}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, binding, func() error {
		if binding.ResourceVersion != "" {
			if err := validateNetworkControllerWorkerAuthBinding(binding, controller); err != nil {
				return err
			}
		}
		setNetworkControllerWorkerMetadata(binding, controller, networkControllerWorkerLabels(account.Name))
		binding.Annotations[networkControllerNamespaceAnnotation] = controller.Namespace
		binding.RoleRef = networkControllerWorkerAuthRoleRef()
		binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: account.Namespace, Name: account.Name}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile controller worker endpoint authorization: %w", err)
	}
	if found, err := r.auditWorkerEndpointAuthBindings(ctx, controller, true); err != nil {
		return err
	} else if !found {
		return fmt.Errorf("controller worker endpoint authorization disappeared during post-write audit")
	}
	return nil
}

// Called only after foreground deletion confirms every credentialed worker is
// gone. Confirm revocation before deleting its ServiceAccount or finalizer.
func (r *NetworkControllerReconciler) revokeWorkerEndpointAuth(ctx context.Context, controller *ciskov1.NetworkController) (bool, error) {
	var binding rbacv1.ClusterRoleBinding
	if err := r.endpointAuthReader().Get(ctx, client.ObjectKey{Name: networkControllerWorkerAuthBindingName(controller)}, &binding); err != nil {
		if apierrors.IsNotFound(err) {
			_, err := r.auditWorkerEndpointAuthBindings(ctx, controller, false)
			return err == nil, err
		}
		return false, fmt.Errorf("read controller worker endpoint authorization before revocation: %w", err)
	}
	if err := validateNetworkControllerWorkerAuthBinding(&binding, controller); err != nil {
		return false, err
	}
	if err := r.Delete(ctx, &binding, client.Preconditions{UID: &binding.UID, ResourceVersion: &binding.ResourceVersion}); err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("revoke controller worker endpoint authorization: %w", err)
	}
	return false, nil
}
