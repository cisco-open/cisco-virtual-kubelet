// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	configv1alpha1 "github.com/cisco/virtual-kubelet-cisco/api/config/v1alpha1"
	opsv1alpha1 "github.com/cisco/virtual-kubelet-cisco/api/ops/v1alpha1"
	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/config"
	"github.com/cisco/virtual-kubelet-cisco/internal/controller"
	"github.com/cisco/virtual-kubelet-cisco/internal/devicecoordination"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/iosxe/configdriver/engine"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

var generatedTelemetryDeviceEnv = []string{
	"CISCO_VK_TELEMETRY_DEVICE_NAME",
	"CISCO_VK_TELEMETRY_DEVICE_NAMESPACE",
	"CISCO_VK_TELEMETRY_DEVICE_UID",
}

// Exercise the real controller-to-CLI boundary before capturing actual SDK
// resources. Hand-constructing workerRuntimeIdentity would miss a projection
// absent from Standard Deployments, even when the resource builder is correct.
func TestGeneratedStandardWorkerTelemetryIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, namespace, deviceUID, podUID string
		driver                             ciskov1.DeviceDriver
	}{
		{"custom-node-xe", "blue", "device-blue-original", "pod-blue-original", ciskov1.DeviceDriverXE},
		{"same-name-other-namespace", "green", "device-green", "pod-green", ciskov1.DeviceDriverXE},
		{"recreated-device", "blue", "device-blue-replacement", "pod-blue-replacement", ciskov1.DeviceDriverXE},
		{"custom-node-nxos", "blue", "device-nxos", "pod-nxos", ciskov1.DeviceDriverNXOS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearWorkerIdentityEnv(t)
			for _, name := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_INSECURE", "OTEL_RESOURCE_ATTRIBUTES", "OTEL_SERVICE_NAME", envOTELExporterOTLPHeaders, envCVKResourceAttributes,
				"CISCO_VK_WORKER_MODE", "CISCO_VK_WORKER_ACCESS", "CISCO_VK_EXPECTED_WORKER_USERNAME", "POD_NAME", "POD_UID", "NODE_NAME"} {
				t.Setenv(name, "")
			}
			for _, name := range generatedTelemetryDeviceEnv {
				t.Setenv(name, "")
				if err := os.Unsetenv(name); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("CISCO_VK_METRICS_MANAGER_NAMESPACE", "cvk-system")
			t.Setenv("CISCO_VK_METRICS_MANAGER_NAME", "cvk-controller")
			device := &ciskov1.CiscoDevice{
				ObjectMeta: metav1.ObjectMeta{Name: "edge-cr", Namespace: tc.namespace, UID: types.UID(tc.deviceUID)},
				Spec:       ciskov1.DeviceSpec{Driver: tc.driver, NodeName: "virtual-custom-edge", Address: "192.0.2.10", Username: "test-user", MaxPods: 16},
			}
			pod, generatedSpec := reconcileStandardIdentityPod(t, device, tc.podUID)
			container := pod.Spec.Containers[0]
			projected := make(map[string]string)
			for _, env := range container.Env {
				if strings.HasPrefix(env.Name, "CISCO_VK_DEVICE_") {
					t.Fatalf("Standard telemetry changed operational identity projection %s", env.Name)
				}
				value := generatedIdentityEnvValue(t, pod, env)
				if strings.HasPrefix(env.Name, "CISCO_VK_TELEMETRY_DEVICE_") {
					if _, duplicate := projected[env.Name]; duplicate {
						t.Fatalf("duplicate telemetry projection %s", env.Name)
					}
					projected[env.Name] = value
					continue
				}
				t.Setenv(env.Name, value)
			}
			var nodeFlag string
			for i, arg := range container.Args {
				if arg == "--nodename" && i+1 < len(container.Args) {
					nodeFlag = container.Args[i+1]
				} else if value, ok := strings.CutPrefix(arg, "--nodename="); ok {
					nodeFlag = value
				}
			}
			if nodeFlag != device.Spec.NodeName {
				t.Fatalf("generated Node flag=%q, want %q", nodeFlag, device.Spec.NodeName)
			}
			resolve := func() workerRuntimeIdentity {
				identity, err := resolveWorkerRuntimeIdentity(nodeFlag, generatedSpec)
				if err != nil {
					t.Fatal(err)
				}
				profile, err := resolveWorkerRuntimeProfile("", "", identity.ManagedTopology)
				if err != nil {
					t.Fatal(err)
				}
				identity.WorkerMode = profile.Mode
				return identity
			}
			// Capture the legacy control identity before installing the telemetry-
			// only projection, including the names used by coordination and leases.
			before := resolve()
			beforeKey := devicecoordination.DeviceKey(before.DeviceNamespace, before.DeviceName)
			beforeLease := engine.LeaseName(before.DeviceName, "interfaces")
			if before.ManagedTopology || before.DeviceName != nodeFlag || before.DeviceUID != "" || before.DeviceNamespace != tc.namespace {
				t.Fatalf("unexpected Standard control identity: %+v", before)
			}
			if len(projected) != len(generatedTelemetryDeviceEnv) {
				t.Fatalf("generated worker has incomplete telemetry projection: %v", projected)
			}
			for _, name := range generatedTelemetryDeviceEnv {
				value, present := projected[name]
				if !present || value == "" {
					t.Fatalf("missing nonempty generated telemetry identity %s", name)
				}
				t.Setenv(name, value)
			}
			after := resolve()
			if !reflect.DeepEqual(after, before) || devicecoordination.DeviceKey(after.DeviceNamespace, after.DeviceName) != beforeKey || engine.LeaseName(after.DeviceName, "interfaces") != beforeLease {
				t.Fatalf("telemetry projection changed control/lease identity: before=%+v after=%+v", before, after)
			}

			capture, endpoint := newTelemetryIdentityReceiver(t)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+endpoint)
			t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			providers, shutdown, err := buildVKProviders(ctx, after, generatedSpec)
			if err != nil {
				t.Fatal(err)
			}
			emitIdentitySignals(t, ctx, providers, shutdown)
			providers, shutdown, err = buildTelemetryProviders(ctx, after.DeviceName, configReconcilerOptions{
				Spec: generatedSpec, DeviceNamespace: after.DeviceNamespace, DeviceUID: after.DeviceUID,
				NodeName: after.NodeName, WorkerMode: after.WorkerMode,
			})
			if err != nil {
				t.Fatal(err)
			}
			emitIdentitySignals(t, ctx, providers, shutdown)
			for _, service := range []string{"cisco-vk-vk", "cisco-vk-telemetry"} {
				want := map[string]string{
					"cisco.device.name":      pod.Annotations["telemetry.cisco.vk/device-name"],
					"cisco.device.namespace": pod.Annotations["telemetry.cisco.vk/device-namespace"],
					"cisco.device.uid":       pod.Annotations["telemetry.cisco.vk/device-uid"],
					"cvk.virtual_node.name":  nodeFlag, "cvk.worker.mode": string(workerModeCombined),
					"service.instance.id": tc.podUID, "host.name": pod.Spec.NodeName, "k8s.node.name": pod.Spec.NodeName,
					"k8s.pod.uid": tc.podUID, "k8s.pod.name": pod.Name, "k8s.namespace.name": pod.Namespace,
				}
				if service == "cisco-vk-telemetry" {
					// Existing MDT instance IDs use the operational name suffix.
					want["service.instance.id"] += ":" + before.DeviceName
				}
				if want["cisco.device.name"] != device.Name || want["cisco.device.namespace"] != tc.namespace || want["cisco.device.uid"] != tc.deviceUID {
					t.Fatalf("controller scrape metadata differs from real CiscoDevice: %v", want)
				}
				for _, signal := range []string{"traces", "metrics", "logs"} {
					resources := capture.resources(signal, service)
					if len(resources) == 0 {
						t.Fatalf("no real OTLP resource for %s/%s", service, signal)
					}
					for _, attrs := range resources {
						for key, value := range want {
							if attrs[key] != value {
								t.Errorf("%s/%s %s=%q, want %q", service, signal, key, attrs[key], value)
							}
						}
					}
				}
			}
			if final := resolve(); !reflect.DeepEqual(final, before) {
				t.Fatalf("provider construction changed the operational identity: %+v", final)
			}
		})
	}
}

func reconcileStandardIdentityPod(t *testing.T, device *ciskov1.CiscoDevice, podUID string) (*corev1.Pod, *ciskov1.DeviceSpec) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, ciskov1.AddToScheme, configv1alpha1.AddToScheme, opsv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	objects := []client.Object{device}
	for name, rules := range managedprotocol.WorkerClusterRoleContracts() {
		objects = append(objects, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: rules})
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&ciskov1.CiscoDevice{}).WithObjects(objects...).Build()
	reconciler := &controller.CiscoDeviceReconciler{Client: kube, Scheme: scheme, Image: "cisco-vk:test", ServiceAccount: "test-worker"}
	ctx := context.Background()
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(device)}); err != nil {
		t.Fatalf("generate actual Standard worker: %v", err)
	}
	var deployments appsv1.DeploymentList
	if err := kube.List(ctx, &deployments, client.InNamespace(device.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(deployments.Items) != 1 {
		t.Fatalf("Standard worker deployments=%d, want 1", len(deployments.Items))
	}
	template := deployments.Items[0].Spec.Template
	pod := &corev1.Pod{ObjectMeta: *template.ObjectMeta.DeepCopy(), Spec: *template.Spec.DeepCopy()}
	pod.Name, pod.Namespace, pod.UID = "generated-worker", device.Namespace, types.UID(podUID)
	pod.Spec.NodeName = "physical-worker-node"
	pod.Status.PodIP = "192.0.2.30"
	for _, volume := range pod.Spec.Volumes {
		if volume.Name != "device-config" || volume.ConfigMap == nil {
			continue
		}
		var configMap corev1.ConfigMap
		if err := kube.Get(ctx, client.ObjectKey{Namespace: device.Namespace, Name: volume.ConfigMap.Name}, &configMap); err != nil {
			t.Fatal(err)
		}
		var generated config.Config
		if err := yaml.UnmarshalStrict([]byte(configMap.Data["config.yaml"]), &generated); err != nil {
			t.Fatal(err)
		}
		return pod, &generated.Device
	}
	t.Fatal("generated Pod has no device configuration")
	return nil, nil
}

// Materialize the exact field references in the generated template. Kubernetes
// provides these values at Pod startup; this test does not hand-author the
// telemetry environment or silently accept unsupported projection changes.
func generatedIdentityEnvValue(t *testing.T, pod *corev1.Pod, env corev1.EnvVar) string {
	t.Helper()
	if env.ValueFrom == nil {
		return env.Value
	}
	ref := env.ValueFrom.FieldRef
	if ref == nil || ref.APIVersion != "v1" {
		t.Fatalf("unsupported generated environment source for %s: %+v", env.Name, env.ValueFrom)
	}
	switch ref.FieldPath {
	case "metadata.name":
		return pod.Name
	case "metadata.namespace":
		return pod.Namespace
	case "metadata.uid":
		return string(pod.UID)
	case "spec.nodeName":
		return pod.Spec.NodeName
	case "status.podIP":
		return pod.Status.PodIP
	default:
		if key, ok := strings.CutPrefix(ref.FieldPath, "metadata.annotations['"); ok && strings.HasSuffix(key, "']") {
			return pod.Annotations[strings.TrimSuffix(key, "']")]
		}
		t.Fatalf("unsupported generated field path for %s: %s", env.Name, ref.FieldPath)
		return ""
	}
}
