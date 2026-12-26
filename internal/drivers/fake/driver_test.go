// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package fake

import (
	"testing"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodInventory(t *testing.T) {
	ctx := t.Context()
	d, err := NewAppHostingDriver(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	original := &v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "one", Name: "example", UID: "first"}}
	other := original.DeepCopy()
	other.Namespace = "two"
	other.UID = "second"
	replacement := original.DeepCopy()
	replacement.UID = "replacement"
	for _, p := range []*v1.Pod{original, other, replacement} {
		if err := d.DeployPod(ctx, p, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.GetPodStatus(ctx, original); err == nil {
		t.Error("stale UID returned replacement status")
	}
	if err := d.DeletePod(ctx, original); err != nil {
		t.Fatal(err)
	}
	pods, err := d.ListPods(ctx)
	if err != nil || len(pods) != 2 {
		t.Fatalf("expected two pods, got %d: %v", len(pods), err)
	}
	got, err := d.GetPodStatus(ctx, replacement)
	if err != nil || got.UID != replacement.UID {
		t.Fatalf("replacement not found: %v", err)
	}
	for range 2 {
		if err := d.DeletePod(ctx, replacement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.GetPodStatus(ctx, replacement); err == nil {
		t.Error("deleted pod still has status")
	}
	pods, err = d.ListPods(ctx)
	if err != nil || len(pods) != 1 || pods[0].UID != other.UID {
		t.Fatalf("expected only the other namespace's pod: %v", err)
	}
}

func TestPodInventoryReturnsSnapshots(t *testing.T) {
	ctx := t.Context()
	d, err := NewAppHostingDriver(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	pod := &v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "example", Labels: map[string]string{"app": "original"}}}
	if err := d.DeployPod(ctx, pod, nil, nil); err != nil {
		t.Fatal(err)
	}
	pod.Labels["app"] = "caller"
	got, err := d.GetPodStatus(ctx, pod)
	if err != nil {
		t.Fatal(err)
	}
	if got.Labels["app"] != "original" {
		t.Error("deployment retained caller labels")
	}
	got.Labels["app"] = "status"
	pods, err := d.ListPods(ctx)
	if err != nil || len(pods) != 1 {
		t.Fatalf("expected one pod, got %d: %v", len(pods), err)
	}
	if pods[0].Labels["app"] != "original" {
		t.Error("status changed stored labels")
	}
	pods[0].Labels["app"] = "list"
	got, err = d.GetPodStatus(ctx, pod)
	if err != nil || got.Labels["app"] != "original" {
		t.Errorf("listing changed stored labels: %v", err)
	}
}
