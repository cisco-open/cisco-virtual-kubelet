// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"os"
	"slices"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	corev1 "k8s.io/api/core/v1"
	validation "k8s.io/apimachinery/pkg/util/validation"
)

const (
	envMetricsManagerNamespace  = "CISCO_VK_METRICS_MANAGER_NAMESPACE"
	envMetricsManagerName       = "CISCO_VK_METRICS_MANAGER_NAME"
	envTelemetryDeviceName      = "CISCO_VK_TELEMETRY_DEVICE_NAME"
	envTelemetryDeviceNamespace = "CISCO_VK_TELEMETRY_DEVICE_NAMESPACE"
	envTelemetryDeviceUID       = "CISCO_VK_TELEMETRY_DEVICE_UID"
	metricsWorkerLabel          = "telemetry.cisco.vk/worker"
	metricsWorkerModeLabel      = "telemetry.cisco.vk/worker-mode"
	metricsManagerNamespace     = "telemetry.cisco.vk/manager-namespace"
	metricsManagerName          = "telemetry.cisco.vk/manager-name"
	metricsDeviceName           = "telemetry.cisco.vk/device-name"
	metricsDeviceNamespace      = "telemetry.cisco.vk/device-namespace"
	metricsDeviceUID            = "telemetry.cisco.vk/device-uid"
	metricsVirtualNodeName      = "telemetry.cisco.vk/virtual-node-name"
	metricsControllerName       = "telemetry.cisco.vk/controller-name"
	metricsControllerNamespace  = "telemetry.cisco.vk/controller-namespace"
	metricsControllerUID        = "telemetry.cisco.vk/controller-uid"
	metricsControllerMode       = "controller-adapter"
)

func configureDeviceMetricsDiscovery(template *corev1.PodTemplateSpec, device *ciskov1.CiscoDevice, mode, nodeName string, aggregator bool) error {
	// Placeholder platforms fail before the kubelet listener starts. Use the
	// same registry as the worker runtime instead of inferring support from an
	// enum value or the requested worker mode alone.
	appHosting := (mode == managedprotocol.WorkerModeCombined || mode == managedprotocol.WorkerModeAppHosting) && drivers.Registered(device.Spec.Driver)
	// These are the drivers registered by cmd/cisco-vk's config runtime. Other
	// app-hosting drivers expose resource metrics only; advertising :8080 would
	// discover a listener that is never started.
	configMetrics := !aggregator && mode != managedprotocol.WorkerModeAppHosting && drivers.ConfigDriverRegistered(device.Spec.Driver) &&
		(device.Spec.Driver == ciskov1.DeviceDriverXE || device.Spec.Driver == ciskov1.DeviceDriverNXOS)
	annotations := map[string]string{
		metricsDeviceName:      device.Name,
		metricsDeviceNamespace: device.Namespace,
		metricsDeviceUID:       string(device.UID),
	}
	if appHosting {
		annotations[metricsVirtualNodeName] = nodeName
	}
	if err := configureWorkerMetricsDiscovery(template, "cisco-vk", mode, configMetrics, appHosting, annotations); err != nil {
		return err
	}
	// These projections are consumed only by telemetry resource builders. The
	// operational CISCO_VK_DEVICE_* variables also select reconciliation targets
	// and coordination leases, so changing them would rekey Standard workers.
	container := &template.Spec.Containers[0]
	for _, projection := range []struct{ name, annotation string }{
		{envTelemetryDeviceName, metricsDeviceName},
		{envTelemetryDeviceNamespace, metricsDeviceNamespace},
		{envTelemetryDeviceUID, metricsDeviceUID},
	} {
		container.Env = append(container.Env, corev1.EnvVar{
			Name: projection.name,
			ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
				APIVersion: "v1",
				FieldPath:  "metadata.annotations['" + projection.annotation + "']",
			}},
		})
	}
	return nil
}

func configureControllerMetricsDiscovery(template *corev1.PodTemplateSpec, controller *ciskov1.NetworkController) error {
	return configureWorkerMetricsDiscovery(template, "controller-worker", metricsControllerMode, true, false, map[string]string{
		metricsControllerName:      controller.Name,
		metricsControllerNamespace: controller.Namespace,
		metricsControllerUID:       string(controller.UID),
	})
}

// Discovery metadata belongs only to the PodTemplate. Deployment selectors
// remain immutable, while managed workers include this contract in their
// existing template revision and replacement fencing.
func configureWorkerMetricsDiscovery(template *corev1.PodTemplateSpec, containerName, mode string, processMetrics, resourceMetrics bool, annotations map[string]string) error {
	managerNamespace, managerName := os.Getenv(envMetricsManagerNamespace), os.Getenv(envMetricsManagerName)
	if (managerNamespace == "") != (managerName == "") {
		return fmt.Errorf("%s and %s must both be set or both be empty", envMetricsManagerNamespace, envMetricsManagerName)
	}
	if managerNamespace != "" && (len(validation.IsDNS1123Label(managerNamespace)) != 0 ||
		len(validation.IsDNS1123Subdomain(managerName)) != 0 || len(validation.IsValidLabelValue(managerName)) != 0) {
		return fmt.Errorf("metrics manager namespace and name must be valid Kubernetes names and label values")
	}
	if template == nil || len(template.Spec.Containers) != 1 || template.Spec.Containers[0].Name != containerName {
		return fmt.Errorf("worker metrics discovery requires the sole %q container", containerName)
	}
	// Validate before changing even the in-memory template. In particular, do
	// not mutate the map shared with an older Deployment's selector.
	template.Labels = cloneStringMap(template.Labels)
	template.Labels[metricsWorkerLabel] = "true"
	template.Labels[metricsWorkerModeLabel] = mode
	delete(template.Labels, metricsManagerNamespace)
	delete(template.Labels, metricsManagerName)
	if managerNamespace != "" {
		template.Labels[metricsManagerNamespace] = managerNamespace
		template.Labels[metricsManagerName] = managerName
	}
	template.Annotations = cloneStringMap(template.Annotations)
	for _, key := range []string{metricsDeviceName, metricsDeviceNamespace, metricsDeviceUID, metricsVirtualNodeName,
		metricsControllerName, metricsControllerNamespace, metricsControllerUID} {
		delete(template.Annotations, key)
	}
	for key, value := range annotations {
		template.Annotations[key] = value
	}
	container := &template.Spec.Containers[0]
	// Drop stale or duplicate reserved projections before the device path adds
	// the authoritative annotation references. Controller adapters must never
	// retain a device identity projection.
	container.Env = slices.DeleteFunc(container.Env, func(env corev1.EnvVar) bool {
		switch env.Name {
		case envTelemetryDeviceName, envTelemetryDeviceNamespace, envTelemetryDeviceUID:
			return true
		default:
			return false
		}
	})
	container.Ports = slices.DeleteFunc(container.Ports, func(port corev1.ContainerPort) bool {
		return port.Name == "metrics" || port.Name == "kubelet"
	})
	if processMetrics {
		container.Ports = append(container.Ports, corev1.ContainerPort{Name: "metrics", ContainerPort: 8080, Protocol: corev1.ProtocolTCP})
	}
	if resourceMetrics {
		container.Ports = append(container.Ports, corev1.ContainerPort{Name: "kubelet", ContainerPort: 10250, Protocol: corev1.ProtocolTCP})
	}
	return nil
}
