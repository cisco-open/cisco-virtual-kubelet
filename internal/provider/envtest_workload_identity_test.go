// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build envtest

package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// This qualifies rejection against API-assigned UID and updated intent. It is
// not the profile-use admission/authorization suite required before issuance.
func TestEnvtest_WorkloadIdentityQueuedPodUsesCurrentSelection(t *testing.T) {
	c, stop := startEnvtest(t)
	defer stop()
	ctx := context.Background()
	envtestNamespace(t, c, "identity-selection")
	pod := notifierPod("selected", "")
	pod.Namespace = "identity-selection"
	pod.Spec.Containers[0].Image = "example.invalid/app:qualified"
	if err := c.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if pod.UID == "" {
		t.Fatal("API did not assign Pod UID")
	}
	// Start from a persisted, previously healthy ordinary workload. The
	// rejection must survive API status validation and replace stale Ready,
	// not only look correct as an in-memory provider result.
	pod.Status = notifierPodStatus(v1.PodRunning, true)
	started := metav1.Now()
	pod.Status.StartTime = &started
	pod.Status.ContainerStatuses[0].Image = pod.Spec.Containers[0].Image
	if err := c.Status().Update(ctx, pod); err != nil {
		t.Fatalf("seed running Pod status: %v", err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(pod), pod); err != nil {
		t.Fatal(err)
	}
	if pod.Status.Phase != v1.PodRunning || pod.Status.StartTime == nil || !pod.Status.ContainerStatuses[0].Ready {
		t.Fatalf("running/Ready fixture was not persisted: %+v", pod.Status)
	}
	queued := pod.DeepCopy()
	lister, indexer := podListerWithIndexer(t, queued)
	pod.Annotations = map[string]string{workloadidentity.ProfileAnnotation: "pilot"}
	if err := c.Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	current := &v1.Pod{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(pod), current); err != nil {
		t.Fatal(err)
	}
	if err := indexer.Update(current); err != nil {
		t.Fatal(err)
	}
	d := &identityGuardDriver{uidInventory: true}
	p, err := NewAppHostingProvider(ctx, &v1alpha1.DeviceSpec{}, nodeutil.ProviderConfig{Pods: lister}, d, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.currentPodForForwardMutation(queued); !errors.Is(err, workloadidentity.ErrDisabled) {
		t.Fatalf("queued intent bypassed reserved selection: %v", err)
	}
	status, err := p.statusOrReconcilePod(ctx, queued)
	if err != nil || status == nil {
		t.Fatalf("status recovery did not publish rejection: %v", err)
	}
	assertIdentityNotReady(t, &status.Status)
	if status.UID != current.UID {
		t.Fatal("rejection changed the API-assigned workload UID")
	}
	if err := c.Status().Update(ctx, status); err != nil {
		t.Fatalf("persist selection rejection: %v", err)
	}
	persisted := &v1.Pod{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(current), persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.UID != current.UID {
		t.Fatal("status publication changed the workload UID")
	}
	assertIdentityNotReady(t, &persisted.Status)
	if d.calls != 0 || d.deployCalls != 0 || d.updates != 0 {
		t.Fatal("selected API Pod reached driver")
	}
	if err = p.DeletePod(ctx, current); err != nil {
		t.Fatalf("selection blocked cleanup: %v", err)
	}
}
