// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
)

const (
	envWorkerTokenAudience     = "CISCO_VK_WORKER_TOKEN_AUDIENCE"
	envWorkerClientCASecret    = "CISCO_VK_WORKER_CLIENT_CA_SECRET"
	envWorkerClientCAKey       = "CISCO_VK_WORKER_CLIENT_CA_KEY"
	envWorkerClientCAFile      = "CISCO_VK_WORKER_CLIENT_CA_FILE"
	envWorkerServingCertSecret = "CISCO_VK_WORKER_SERVING_CERT_SECRET"
	workerClientCAMountPath    = "/etc/virtual-kubelet/client-ca"
	workerServingCertMountPath = "/etc/virtual-kubelet/tls"
)

// configureWorkerEndpoints projects administrator-selected, namespace-local
// trust material. Client trust is never inferred from serving or device trust.
// The manager needs reference names only; kubelet projects the selected keys.
func configureWorkerEndpoints(spec *corev1.PodSpec) error {
	if len(spec.Containers) == 0 {
		return fmt.Errorf("worker endpoint configuration requires a worker container")
	}
	audience := strings.TrimSpace(os.Getenv(envWorkerTokenAudience))
	if audience == "" {
		audience = "cisco-vk-worker"
	}
	if len(audience) > 256 || strings.ContainsAny(audience, " \t\r\n") {
		return fmt.Errorf("%s must be a non-whitespace audience of at most 256 bytes", envWorkerTokenAudience)
	}
	caName := strings.TrimSpace(os.Getenv(envWorkerClientCASecret))
	secretName := strings.TrimSpace(os.Getenv(envWorkerServingCertSecret))
	for name, value := range map[string]string{envWorkerClientCASecret: caName, envWorkerServingCertSecret: secretName} {
		if value != "" && len(utilvalidation.IsDNS1123Subdomain(value)) != 0 {
			return fmt.Errorf("%s must be a Kubernetes resource name", name)
		}
	}
	caKey := strings.TrimSpace(os.Getenv(envWorkerClientCAKey))
	if caKey == "" {
		caKey = "ca.crt"
	}
	if len(utilvalidation.IsConfigMapKey(caKey)) != 0 {
		return fmt.Errorf("%s must be a Secret data key", envWorkerClientCAKey)
	}
	container := &spec.Containers[0]
	container.Env = append(container.Env, corev1.EnvVar{Name: envWorkerTokenAudience, Value: audience})
	if caName != "" {
		container.Env = append(container.Env, corev1.EnvVar{Name: envWorkerClientCAFile, Value: workerClientCAMountPath + "/ca.crt"})
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{Name: "worker-client-ca", MountPath: workerClientCAMountPath, ReadOnly: true})
		spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "worker-client-ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: caName,
			Items:      []corev1.KeyToPath{{Key: caKey, Path: "ca.crt"}},
		}}})
	}
	if secretName != "" {
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{Name: "worker-serving-tls", MountPath: workerServingCertMountPath, ReadOnly: true})
		spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "worker-serving-tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: secretName,
			Items:      []corev1.KeyToPath{{Key: "tls.crt", Path: "tls.crt"}, {Key: "tls.key", Path: "tls.key"}},
		}}})
	}
	return nil
}
