// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func configureEndpointTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv(envWorkerTokenAudience, "cvk-observability")
	t.Setenv(envWorkerClientCASecret, "endpoint-client-ca")
	t.Setenv(envWorkerClientCAKey, "clients.pem")
	t.Setenv(envWorkerServingCertSecret, "endpoint-server-tls")
}

func assertWorkerEndpointProjection(t *testing.T, pod corev1.PodSpec) {
	t.Helper()
	env := pod.Containers[0].Env
	for name, want := range map[string]string{envWorkerTokenAudience: "cvk-observability", envWorkerClientCAFile: workerClientCAMountPath + "/ca.crt"} {
		got, found := findEnvVar(env, name)
		if !found || got.Value != want || got.ValueFrom != nil {
			t.Fatalf("worker env %s=%+v, want %q", name, got, want)
		}
	}
	for _, want := range []struct {
		volume, secret string
		keys           []string
	}{
		{"worker-client-ca", "endpoint-client-ca", []string{"clients.pem"}},
		{"worker-serving-tls", "endpoint-server-tls", []string{"tls.crt", "tls.key"}},
	} {
		found := false
		for _, volume := range pod.Volumes {
			if volume.Name != want.volume {
				continue
			}
			found = true
			if volume.Secret == nil || volume.ConfigMap != nil || volume.Secret.SecretName != want.secret || len(volume.Secret.Items) != len(want.keys) {
				t.Fatalf("unexpected trust projection: %#v", volume)
			}
			for i, key := range want.keys {
				if volume.Secret.Items[i].Key != key {
					t.Fatalf("unexpected trust key projection: %#v", volume.Secret.Items)
				}
			}
		}
		if !found {
			t.Fatalf("missing %s", want.volume)
		}
	}
	assertReadOnlyMount(t, pod.Containers[0].VolumeMounts, "worker-client-ca", workerClientCAMountPath)
	assertReadOnlyMount(t, pod.Containers[0].VolumeMounts, "worker-serving-tls", workerServingCertMountPath)
	if pod.AutomountServiceAccountToken != nil && !*pod.AutomountServiceAccountToken {
		t.Fatal("endpoint settings disabled the worker's independent API token")
	}
}

func TestWorkerEndpointProjectionOnGeneratedWorkers(t *testing.T) {
	configureEndpointTestEnv(t)
	t.Run("device", func(t *testing.T) {
		device := newDevice("endpoint-device", "devices")
		r := reconcilerFor(t, device)
		if _, err := r.Reconcile(context.Background(), reconcileRequest(device.Namespace, device.Name)); err != nil {
			t.Fatal(err)
		}
		var deployment appsv1.Deployment
		if err := r.Get(context.Background(), client.ObjectKey{Namespace: device.Namespace, Name: device.Name + deploymentSuffix}, &deployment); err != nil {
			t.Fatal(err)
		}
		assertWorkerEndpointProjection(t, deployment.Spec.Template.Spec)
	})
	t.Run("adapter", func(t *testing.T) {
		ensureFoundationTestControllerRegistered()
		controller := validNetworkController("endpoint-adapter", testNetworkControllerType)
		r, kubeClient := newNetworkControllerReconciler(t, controller)
		reconcileNetworkController(t, r, controller)
		var deployment appsv1.Deployment
		if err := kubeClient.Get(context.Background(), client.ObjectKey{Namespace: controller.Namespace, Name: networkControllerWorkerName(controller.Name)}, &deployment); err != nil {
			t.Fatal(err)
		}
		assertWorkerEndpointProjection(t, deployment.Spec.Template.Spec)
		found := false
		for _, volume := range deployment.Spec.Template.Spec.Volumes {
			found = found || volume.Name == "tls-gen" && volume.EmptyDir != nil
		}
		if !found {
			t.Fatal("adapter needs writable generated TLS storage")
		}
	})
}

func TestWorkerEndpointConfigurationRejectsInvalidReferences(t *testing.T) {
	for _, tc := range []struct{ name, variable, value string }{
		{"ca-name", envWorkerClientCASecret, "../other"},
		{"serving-name", envWorkerServingCertSecret, "invalid/name"},
		{"ca-key", envWorkerClientCAKey, "../private.key"},
		{"audience", envWorkerTokenAudience, "two audiences"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configureEndpointTestEnv(t)
			t.Setenv(tc.variable, tc.value)
			pod := corev1.PodSpec{Containers: []corev1.Container{{Name: "worker"}}}
			if err := configureWorkerEndpoints(&pod); err == nil {
				t.Fatal("invalid endpoint configuration accepted")
			}
			if len(pod.Volumes) != 0 || len(pod.Containers[0].Env) != 0 {
				t.Fatal("invalid configuration partially modified worker")
			}
		})
	}
}
