// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	v1 "k8s.io/api/core/v1"
)

// guardedPodStatus must also guard observation: some drivers recover missing
// apps or advance STOPPED/ACTIVATED apps while reporting status. A rejected
// selection must never enter those ordinary startup paths. Deletion remains
// available so an unsupported request cannot strand an existing device app.
func (p *AppHostingProvider) guardedPodStatus(ctx context.Context, pod *v1.Pod) (*v1.Pod, error) {
	if pod == nil || pod.DeletionTimestamp == nil {
		if rejected := rejectedWorkloadIdentityPod(pod); rejected != nil {
			return rejected, nil
		}
		if pod != nil && pod.UID != "" && p.podsLister != nil {
			if current, err := p.podsLister.Pods(pod.Namespace).Get(pod.Name); err == nil && current.UID == pod.UID {
				if workloadidentity.RejectSelection(current) != nil {
					// The current Pod may have begun deletion while this ordinary
					// snapshot was queued. Never pass the old non-deleting snapshot
					// to a driver's status-driven startup path in that case.
					return workloadIdentityDeniedStatus(current), nil
				}
			}
		}
	}
	return p.driver.GetPodStatus(ctx, pod)
}

func (p *AppHostingProvider) rejectWorkloadIdentitySelection(pod *v1.Pod) error {
	if err := workloadidentity.RejectSelection(pod); err != nil {
		return err
	}
	// A queued notification or mutation may carry an older annotation snapshot.
	// Only the same UID is this workload; a name alone is not an identity.
	if pod != nil && pod.UID != "" && p.podsLister != nil {
		if current, err := p.podsLister.Pods(pod.Namespace).Get(pod.Name); err == nil && current.UID == pod.UID {
			return workloadidentity.RejectSelection(current)
		}
	}
	return nil
}

// Rejected inventory entries remain visible without inheriting RUNNING/Ready
// from an unprotected app. One rejected entry must not hide unrelated apps or
// prevent dangling-workload cleanup from observing the rest of the inventory.
func rejectedWorkloadIdentityPod(pod *v1.Pod) *v1.Pod {
	if pod == nil || pod.DeletionTimestamp != nil || workloadidentity.RejectSelection(pod) == nil {
		return nil
	}
	return workloadIdentityDeniedStatus(pod)
}

func workloadIdentityDeniedStatus(pod *v1.Pod) *v1.Pod {
	rejected := pod.DeepCopy()
	rejected.Status = v1.PodStatus{
		Phase: v1.PodPending, Reason: workloadidentity.ReasonDisabled,
		Message: workloadidentity.ErrDisabled.Error(),
		Conditions: []v1.PodCondition{
			{Type: v1.PodReady, Status: v1.ConditionFalse, Reason: workloadidentity.ReasonDisabled},
			{Type: v1.ContainersReady, Status: v1.ConditionFalse, Reason: workloadidentity.ReasonDisabled},
		},
	}
	for _, container := range pod.Spec.Containers {
		rejected.Status.ContainerStatuses = append(rejected.Status.ContainerStatuses, v1.ContainerStatus{
			Name: container.Name, Image: container.Image,
			State: v1.ContainerState{Waiting: &v1.ContainerStateWaiting{
				Reason: workloadidentity.ReasonDisabled, Message: workloadidentity.ErrDisabled.Error(),
			}},
		})
	}
	return rejected
}
