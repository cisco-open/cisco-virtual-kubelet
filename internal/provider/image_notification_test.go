// SPDX-License-Identifier: Apache-2.0
package provider

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"testing"
)

func TestPublishesChangedInstalledImage(t *testing.T) {
	p := &AppHostingProvider{}
	first := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "alpha", Image: "https://packages.example.com/v1.tar"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "alpha", Image: "https://packages.example.com/v1.tar", ImageID: "https://packages.example.com/v1.tar",
			Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}}},
	}
	if !p.shouldNotifyPodStatus(first) {
		t.Fatal("expected initial notification")
	}
	if p.shouldNotifyPodStatus(first.DeepCopy()) {
		t.Fatal("duplicate observation should be suppressed")
	}
	second := first.DeepCopy()
	second.Spec.Containers[0].Image = "https://packages.example.com/v2.tar"
	second.Status.ContainerStatuses[0].Image = second.Spec.Containers[0].Image
	second.Status.ContainerStatuses[0].ImageID = second.Spec.Containers[0].Image
	if !p.shouldNotifyPodStatus(second) {
		t.Error("a running-to-running update with a different image identity was suppressed")
	}
}

func TestRecoveryMetadataChecksDeviceInputs(t *testing.T) {
	pod := &corev1.Pod{}
	pod.Spec.Containers = []corev1.Container{{Env: []corev1.EnvVar{
		{Name: "FROM_LABEL", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels['tenant']"}}},
		{Name: "FROM_ANNOTATION", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.annotations['example.org/region']"}}},
	}}}
	// The controller can resolve the values in its callback copy.
	callback := pod.DeepCopy()
	callback.Spec.Containers[0].Env = nil
	for _, tc := range []struct {
		key         string
		label, want bool
	}{
		{"example.org/ticket", false, false},
		{"unrelated", true, false},
		{"tenant", true, true},
		{"example.org/region", false, true},
		{"cisco.io/apphost-package-dest", false, true},
		{"cisco.io/apphost-package-timeout", false, true},
		{"ops.cisco.vk/drain-session", false, true},
		{"topology.cisco.vk/device-uid", false, true},
	} {
		current := pod.DeepCopy()
		if tc.label {
			current.Labels = map[string]string{tc.key: "new"}
		} else {
			current.Annotations = map[string]string{tc.key: "new"}
		}
		if recoveryMetadataChanged(callback, current) != tc.want {
			t.Errorf("wrong decision for %s", tc.key)
		}
	}
}
