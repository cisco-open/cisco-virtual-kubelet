// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	// Match the executable's app-hosting and config driver registrations.
	_ "github.com/cisco/virtual-kubelet-cisco/internal/drivers/ap"
	_ "github.com/cisco/virtual-kubelet-cisco/internal/drivers/fake"
	_ "github.com/cisco/virtual-kubelet-cisco/internal/drivers/iosxe"
	_ "github.com/cisco/virtual-kubelet-cisco/internal/drivers/nxos"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func configureDiscoveryTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv(envMetricsManagerNamespace, "cvk-system")
	t.Setenv(envMetricsManagerName, "cvk-controller")
}

func assertDeviceMetricsDiscovery(t *testing.T, deployment *appsv1.Deployment, device *ciskov1.CiscoDevice, mode string, wantPorts map[string]int32) {
	t.Helper()
	template := deployment.Spec.Template
	assertWorkerTelemetryDeviceIdentity(t, template)
	for key, value := range map[string]string{metricsWorkerLabel: "true", metricsWorkerModeLabel: mode,
		metricsManagerNamespace: "cvk-system", metricsManagerName: "cvk-controller"} {
		if template.Labels[key] != value {
			t.Fatalf("discovery label %s=%q, want %q", key, template.Labels[key], value)
		}
		if _, present := deployment.Spec.Selector.MatchLabels[key]; present {
			t.Fatalf("discovery label %s changed the immutable selector", key)
		}
	}
	for key, value := range map[string]string{metricsDeviceName: device.Name, metricsDeviceNamespace: device.Namespace, metricsDeviceUID: string(device.UID)} {
		if template.Annotations[key] != value {
			t.Fatalf("discovery identity %s=%q, want %q", key, template.Annotations[key], value)
		}
	}
	if _, resourceMetrics := wantPorts["kubelet"]; !resourceMetrics {
		if _, present := template.Annotations[metricsVirtualNodeName]; present {
			t.Fatal("worker without a resource endpoint claims a virtual Node")
		}
	} else if template.Annotations[metricsVirtualNodeName] != resolvedNodeName(device) {
		t.Fatal("virtual Node identity does not reflect the app-hosting Node")
	}
	gotPorts := map[string]int32{}
	for _, port := range template.Spec.Containers[0].Ports {
		if port.Name == "health" {
			continue
		}
		if port.Protocol != corev1.ProtocolTCP {
			t.Fatalf("unexpected protocol: %#v", port)
		}
		gotPorts[port.Name] = port.ContainerPort
	}
	if !reflect.DeepEqual(gotPorts, wantPorts) {
		t.Fatalf("discovered ports=%v, want %v", gotPorts, wantPorts)
	}
}

func TestWorkerMetricsDiscoveryGeneratedCombined(t *testing.T) {
	configureDiscoveryTestEnv(t)
	for _, driver := range []ciskov1.DeviceDriver{ciskov1.DeviceDriverXE, ciskov1.DeviceDriverNXOS,
		ciskov1.DeviceDriverAP, ciskov1.DeviceDriverXR, ciskov1.DeviceDriverOPENCONFIG, ciskov1.DeviceDriverFAKE} {
		t.Run(string(driver), func(t *testing.T) {
			device := newDevice("metrics-device", "edge")
			device.UID, device.Spec.Driver, device.Spec.NodeName = "metrics-device-uid", driver, "virtual-device"
			r := reconcilerFor(t, device)
			if _, err := r.Reconcile(context.Background(), reconcileRequest(device.Namespace, device.Name)); err != nil {
				t.Fatal(err)
			}
			var deployment appsv1.Deployment
			if err := r.Get(context.Background(), client.ObjectKey{Namespace: device.Namespace, Name: device.Name + deploymentSuffix}, &deployment); err != nil {
				t.Fatal(err)
			}
			ports := map[string]int32{}
			if driver != ciskov1.DeviceDriverXR && driver != ciskov1.DeviceDriverOPENCONFIG {
				ports["kubelet"] = 10250
			}
			if driver == ciskov1.DeviceDriverXE || driver == ciskov1.DeviceDriverNXOS {
				ports["metrics"] = 8080
			}
			assertDeviceMetricsDiscovery(t, &deployment, device, managedprotocol.WorkerModeCombined, ports)
			if !reflect.DeepEqual(deployment.Spec.Selector.MatchLabels, perDeviceDeploymentLabels(device.Name)) {
				t.Fatal("existing Deployment selector changed")
			}
		})
	}
}

func TestWorkerMetricsDiscoveryAggregatorAndPlaneTransitions(t *testing.T) {
	configureDiscoveryTestEnv(t)
	device := newDevice("metrics-device", "edge")
	device.UID = "first-uid"
	selector := perDeviceDeploymentLabels(device.Name)
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: selector}, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "cisco-vk", Ports: []corev1.ContainerPort{{Name: "health", ContainerPort: 8081, Protocol: corev1.ProtocolTCP}}}},
	}}
	for _, tc := range []struct {
		mode       string
		aggregator bool
		ports      map[string]int32
	}{
		{managedprotocol.WorkerModeCombined, false, map[string]int32{"metrics": 8080, "kubelet": 10250}},
		{managedprotocol.WorkerModeCombined, true, map[string]int32{"kubelet": 10250}},
		{managedprotocol.WorkerModeNetworkManagement, false, map[string]int32{"metrics": 8080}},
		{managedprotocol.WorkerModeAppHosting, false, map[string]int32{"kubelet": 10250}},
	} {
		if err := configureDeviceMetricsDiscovery(&template, device, tc.mode, device.Name, tc.aggregator); err != nil {
			t.Fatal(err)
		}
		deployment := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: selector}, Template: template}}
		assertDeviceMetricsDiscovery(t, deployment, device, tc.mode, tc.ports)
		if !reflect.DeepEqual(selector, perDeviceDeploymentLabels(device.Name)) || template.Spec.Containers[0].Ports[0].Name != "health" {
			t.Fatal("discovery changed the selector or existing health port")
		}
	}
	before, _ := managedWorkerPodTemplateRevision(&template)
	device.UID = "replacement-uid"
	if err := configureDeviceMetricsDiscovery(&template, device, managedprotocol.WorkerModeAppHosting, device.Name, false); err != nil {
		t.Fatal(err)
	}
	after, _ := managedWorkerPodTemplateRevision(&template)
	if before == after || template.Annotations[metricsDeviceUID] != "replacement-uid" {
		t.Fatal("device recreation did not change revisioned discovery identity")
	}
}

func TestWorkerMetricsDiscoveryGeneratedAdapter(t *testing.T) {
	configureDiscoveryTestEnv(t)
	ensureFoundationTestControllerRegistered()
	controller := validNetworkController("metrics-adapter", testNetworkControllerType)
	r, kubeClient := newNetworkControllerReconciler(t, controller)
	reconcileNetworkController(t, r, controller)
	var deployment appsv1.Deployment
	if err := kubeClient.Get(context.Background(), client.ObjectKey{Namespace: controller.Namespace, Name: networkControllerWorkerName(controller.Name)}, &deployment); err != nil {
		t.Fatal(err)
	}
	template := deployment.Spec.Template
	assertNoWorkerTelemetryDeviceIdentity(t, template.Spec.Containers[0])
	if template.Labels[metricsWorkerLabel] != "true" || template.Labels[metricsWorkerModeLabel] != metricsControllerMode ||
		template.Labels[metricsManagerNamespace] != "cvk-system" || template.Labels[metricsManagerName] != "cvk-controller" {
		t.Fatalf("adapter discovery labels=%v", template.Labels)
	}
	if !reflect.DeepEqual(deployment.Spec.Selector.MatchLabels, networkControllerWorkerLabels(networkControllerWorkerName(controller.Name))) {
		t.Fatal("adapter immutable selector changed")
	}
	for key, value := range map[string]string{metricsControllerName: controller.Name, metricsControllerNamespace: controller.Namespace, metricsControllerUID: string(controller.UID)} {
		if template.Annotations[key] != value {
			t.Fatalf("adapter identity %s=%q, want %q", key, template.Annotations[key], value)
		}
	}
	for _, key := range []string{metricsVirtualNodeName, metricsDeviceName, metricsDeviceNamespace, metricsDeviceUID} {
		if _, present := template.Annotations[key]; present {
			t.Fatalf("adapter incorrectly claims %s", key)
		}
	}
	ports := map[string]int32{}
	for _, port := range template.Spec.Containers[0].Ports {
		ports[port.Name] = port.ContainerPort
	}
	if !reflect.DeepEqual(ports, map[string]int32{"metrics": 8080, "health": 8081}) {
		t.Fatalf("adapter ports=%v", ports)
	}
}

func TestWorkerMetricsDiscoveryOwnerValidation(t *testing.T) {
	for _, tc := range []struct{ namespace, name string }{
		{"", "manager"}, {"cvk-system", ""}, {"bad/namespace", "manager"}, {"cvk-system", "bad/name"}, {"cvk-system", strings.Repeat("a", 64)},
	} {
		t.Run(tc.namespace+"-"+tc.name, func(t *testing.T) {
			t.Setenv(envMetricsManagerNamespace, tc.namespace)
			t.Setenv(envMetricsManagerName, tc.name)
			template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "cisco-vk"}}}}
			before := template.DeepCopy()
			if err := configureDeviceMetricsDiscovery(&template, newDevice("device", "edge"), managedprotocol.WorkerModeCombined, "device", false); err == nil {
				t.Fatal("invalid manager identity accepted")
			}
			if !reflect.DeepEqual(&template, before) {
				t.Fatal("invalid discovery configuration partially changed the template")
			}
		})
	}
	t.Setenv(envMetricsManagerNamespace, "")
	t.Setenv(envMetricsManagerName, "")
	template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "cisco-vk"}}}}
	if err := configureDeviceMetricsDiscovery(&template, newDevice("device", "edge"), managedprotocol.WorkerModeCombined, "device", false); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{metricsManagerNamespace, metricsManagerName} {
		if _, present := template.Labels[key]; present {
			t.Fatalf("standalone worker invented owner label %s", key)
		}
	}
}
