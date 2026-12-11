// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package iosxe

import corev1listers "k8s.io/client-go/listers/core/v1"

// SetPodResourceListers supplies informer listers for updates and recovery,
// including after worker restart. Every lookup is scoped to the current Pod's
// namespace by podResourceListers; no callback selects a shared current namespace.
func (d *XEDriver) SetPodResourceListers(secrets corev1listers.SecretLister, configMaps corev1listers.ConfigMapLister) {
	if d == nil {
		return
	}
	d.resourceMu.Lock()
	d.secretLister = secrets
	d.configMapLister = configMaps
	d.resourceMu.Unlock()
}

// rememberPodResourceListers supports callers that supply only the existing
// namespace-scoped DeployPod callbacks. A callback can update only its own
// namespace's entry; concurrent Pods in another namespace cannot replace it.
func (d *XEDriver) rememberPodResourceListers(namespace string, secrets corev1listers.SecretNamespaceLister, configMaps corev1listers.ConfigMapNamespaceLister) {
	if d == nil || namespace == "" {
		return
	}
	d.resourceMu.Lock()
	defer d.resourceMu.Unlock()
	if secrets != nil {
		if d.namespaceSecretListers == nil {
			d.namespaceSecretListers = make(map[string]corev1listers.SecretNamespaceLister)
		}
		d.namespaceSecretListers[namespace] = secrets
	}
	if configMaps != nil {
		if d.namespaceConfigListers == nil {
			d.namespaceConfigListers = make(map[string]corev1listers.ConfigMapNamespaceLister)
		}
		d.namespaceConfigListers[namespace] = configMaps
	}
}

func (d *XEDriver) podResourceListers(namespace string) (corev1listers.SecretNamespaceLister, corev1listers.ConfigMapNamespaceLister) {
	if d == nil || namespace == "" {
		return nil, nil
	}
	d.resourceMu.RLock()
	secrets := d.secretLister
	configMaps := d.configMapLister
	namespaceSecrets := d.namespaceSecretListers[namespace]
	namespaceConfigMaps := d.namespaceConfigListers[namespace]
	d.resourceMu.RUnlock()
	if secrets != nil {
		namespaceSecrets = secrets.Secrets(namespace)
	}
	if configMaps != nil {
		namespaceConfigMaps = configMaps.ConfigMaps(namespace)
	}
	return namespaceSecrets, namespaceConfigMaps
}

func (d *XEDriver) hasPodResourceListers(namespace string) bool {
	secrets, configMaps := d.podResourceListers(namespace)
	return secrets != nil && configMaps != nil
}
