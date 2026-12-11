// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"reflect"
	"slices"
	"testing"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func telemetryIdentityProjectionNames() map[string]string {
	return map[string]string{
		"CISCO_VK_TELEMETRY_DEVICE_NAME":      "telemetry.cisco.vk/device-name",
		"CISCO_VK_TELEMETRY_DEVICE_NAMESPACE": "telemetry.cisco.vk/device-namespace",
		"CISCO_VK_TELEMETRY_DEVICE_UID":       "telemetry.cisco.vk/device-uid",
	}
}

// Shared by the public classic/managed reconciliation tests and the native
// API-server round-trip test, so every generated worker plane proves the same
// annotation-to-environment contract used by runtime telemetry initialization.
func assertWorkerTelemetryDeviceIdentity(t *testing.T, template corev1.PodTemplateSpec) {
	t.Helper()
	remaining := telemetryIdentityProjectionNames()
	for _, env := range template.Spec.Containers[0].Env {
		annotation, reserved := telemetryIdentityProjectionNames()[env.Name]
		if !reserved {
			continue
		}
		if _, present := remaining[env.Name]; !present {
			t.Fatalf("duplicate telemetry identity projection %s", env.Name)
		}
		want := corev1.EnvVar{Name: env.Name, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
			APIVersion: "v1", FieldPath: "metadata.annotations['" + annotation + "']",
		}}}
		if !reflect.DeepEqual(env, want) {
			t.Fatalf("telemetry identity %s=%#v, want annotation projection %#v", env.Name, env, want)
		}
		if _, present := template.Annotations[annotation]; !present {
			t.Fatalf("telemetry identity %s references absent annotation %s", env.Name, annotation)
		}
		delete(remaining, env.Name)
	}
	if len(remaining) != 0 {
		t.Fatalf("missing telemetry identity projections: %v", remaining)
	}
}

func assertNoWorkerTelemetryDeviceIdentity(t *testing.T, container corev1.Container) {
	t.Helper()
	for _, env := range container.Env {
		if _, reserved := telemetryIdentityProjectionNames()[env.Name]; reserved {
			t.Fatalf("controller adapter retained device identity projection %s", env.Name)
		}
	}
}

func TestWorkerTelemetryIdentityProjectionRepairsStaleInputs(t *testing.T) {
	configureDiscoveryTestEnv(t)
	for _, tc := range []struct {
		mode       string
		aggregator bool
	}{
		{managedprotocol.WorkerModeCombined, false},
		{managedprotocol.WorkerModeCombined, true},
		{managedprotocol.WorkerModeAppHosting, false},
		{managedprotocol.WorkerModeNetworkManagement, false},
	} {
		name := tc.mode
		if tc.aggregator {
			name += "-aggregator"
		}
		t.Run(name, func(t *testing.T) {
			device := newDevice("edge-cr", "edge")
			device.UID, device.Spec.NodeName = "current-device-uid", "custom-node"
			preserved := []corev1.EnvVar{
				{Name: "CISCO_VK_DEVICE_NAME", Value: "existing-operational-name"},
				{Name: "CISCO_VK_DEVICE_NAMESPACE", Value: "existing-namespace"},
				{Name: "CISCO_VK_DEVICE_UID", Value: "existing-operational-uid"},
				{Name: "CISCO_VK_MANAGED_TOPOLOGY", Value: "false"},
				{Name: "CISCO_VK_NODE_NAME", Value: "custom-node"},
				{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "collector:4317"},
			}
			template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "cisco-vk", Args: []string{"run", "--nodename", "custom-node"},
				Env: append(slices.Clone(preserved),
					corev1.EnvVar{Name: "CISCO_VK_TELEMETRY_DEVICE_NAME", Value: "stale-device"},
					corev1.EnvVar{Name: "CISCO_VK_TELEMETRY_DEVICE_NAME", Value: "duplicate-device"},
					corev1.EnvVar{Name: "CISCO_VK_TELEMETRY_DEVICE_NAMESPACE", Value: "stale-namespace"},
					corev1.EnvVar{Name: "CISCO_VK_TELEMETRY_DEVICE_UID", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: "metadata.uid",
					}}},
				),
			}}}}
			if err := configureDeviceMetricsDiscovery(&template, device, tc.mode, device.Spec.NodeName, tc.aggregator); err != nil {
				t.Fatal(err)
			}
			assertWorkerTelemetryDeviceIdentity(t, template)
			container := template.Spec.Containers[0]
			withoutProjection := slices.DeleteFunc(slices.Clone(container.Env), func(env corev1.EnvVar) bool {
				_, reserved := telemetryIdentityProjectionNames()[env.Name]
				return reserved
			})
			if !reflect.DeepEqual(withoutProjection, preserved) || !reflect.DeepEqual(container.Args, []string{"run", "--nodename", "custom-node"}) {
				t.Fatal("telemetry projection changed operational identity or worker arguments")
			}
			before := template.DeepCopy()
			if err := configureDeviceMetricsDiscovery(&template, device, tc.mode, device.Spec.NodeName, tc.aggregator); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, &template) {
				t.Fatal("repeated discovery changed the template")
			}
		})
	}
}

func TestWorkerTelemetryIdentityProjectionRepairsGeneratedStandardWorker(t *testing.T) {
	configureDiscoveryTestEnv(t)
	device := newDevice("edge-cr", "edge")
	device.UID, device.Spec.NodeName = "device-uid", "custom-node"
	r := reconcilerFor(t, device)
	ctx := context.Background()
	request := reconcileRequest(device.Namespace, device.Name)
	key := client.ObjectKey{Namespace: device.Namespace, Name: device.Name + deploymentSuffix}
	if _, err := r.Reconcile(ctx, request); err != nil {
		t.Fatal(err)
	}
	var initial appsv1.Deployment
	if err := r.Get(ctx, key, &initial); err != nil {
		t.Fatal(err)
	}
	assertWorkerTelemetryDeviceIdentity(t, initial.Spec.Template)
	for _, env := range initial.Spec.Template.Spec.Containers[0].Env {
		switch env.Name {
		case "CISCO_VK_DEVICE_NAME", "CISCO_VK_DEVICE_NAMESPACE", "CISCO_VK_DEVICE_UID", "CISCO_VK_MANAGED_TOPOLOGY", "CISCO_VK_NODE_NAME":
			t.Fatalf("Standard telemetry projection introduced operational identity %s", env.Name)
		}
	}
	if !slices.Equal(initial.Spec.Template.Spec.Containers[0].Args, vkContainerArgs("custom-node", device.Spec.LogLevel)) {
		t.Fatal("Standard worker lost its custom Node argument")
	}

	stale := initial.DeepCopy()
	stale.Spec.Template.Annotations[metricsDeviceName] = "wrong-device"
	stale.Spec.Template.Spec.Containers[0].Env = append(stale.Spec.Template.Spec.Containers[0].Env,
		corev1.EnvVar{Name: "CISCO_VK_TELEMETRY_DEVICE_UID", Value: "stale-uid"})
	if err := r.Update(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, request); err != nil {
		t.Fatal(err)
	}
	var repaired appsv1.Deployment
	if err := r.Get(ctx, key, &repaired); err != nil {
		t.Fatal(err)
	}
	assertWorkerTelemetryDeviceIdentity(t, repaired.Spec.Template)
	if !reflect.DeepEqual(initial.Spec, repaired.Spec) {
		t.Fatal("repair did not restore the exact generated workload contract")
	}
	if _, err := r.Reconcile(ctx, request); err != nil {
		t.Fatal(err)
	}
	var unchanged appsv1.Deployment
	if err := r.Get(ctx, key, &unchanged); err != nil {
		t.Fatal(err)
	}
	if unchanged.ResourceVersion != repaired.ResourceVersion {
		t.Fatal("healthy telemetry projection caused a repeated Deployment update")
	}
}

func TestWorkerTelemetryIdentityProjectionRemovedFromAdapter(t *testing.T) {
	configureDiscoveryTestEnv(t)
	template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
		Name: "controller-worker", Env: []corev1.EnvVar{{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "collector:4317"}},
	}}}}
	for name := range telemetryIdentityProjectionNames() {
		template.Spec.Containers[0].Env = append(template.Spec.Containers[0].Env, corev1.EnvVar{Name: name, Value: "stale"})
	}
	controller := &ciskov1.NetworkController{ObjectMeta: metav1.ObjectMeta{Name: "adapter", Namespace: "edge", UID: "controller-uid"}}
	if err := configureControllerMetricsDiscovery(&template, controller); err != nil {
		t.Fatal(err)
	}
	assertNoWorkerTelemetryDeviceIdentity(t, template.Spec.Containers[0])
	if !reflect.DeepEqual(template.Spec.Containers[0].Env, []corev1.EnvVar{{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "collector:4317"}}) {
		t.Fatal("adapter cleanup changed unrelated environment")
	}
}
