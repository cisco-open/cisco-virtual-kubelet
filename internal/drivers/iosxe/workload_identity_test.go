// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package iosxe

import (
	"context"
	"errors"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestWorkloadIdentitySelectionStopsIOSXEStartupPaths(t *testing.T) {
	for _, annotations := range []map[string]string{
		{workloadidentity.ProfileAnnotation: "pilot"},
		{workloadidentity.ProfileAnnotation: ""},
		{workloadidentity.AnnotationPrefix + "unknown": "value"},
	} {
		for _, operation := range []string{"deploy", "update", "status", "transform", "status-transform", "create-app", "reconcile"} {
			t.Run(operation+"/"+annotations[workloadidentity.ProfileAnnotation], func(t *testing.T) {
				pod := &v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "selected", UID: "123e4567-e89b-12d3-a456-426614174000", Annotations: annotations}, Spec: v1.PodSpec{Containers: []v1.Container{{Name: "app", Image: "https://example.invalid/app.tar"}}}}
				calls := 0
				deny := func(string, any) error { calls++; return errors.New("unexpected device transport") }
				d := &XEDriver{client: &fakeNetworkClient{getHook: deny, postHook: deny, patchHook: deny, putHook: deny, filesystemHook: deny, deleteHook: func(string) error { calls++; return errors.New("unexpected device transport") }}}
				cfg := &AppHostingConfig{Metadata: AppHostingMetadata{AppName: "selected-app", Pod: pod}, Spec: AppHostingSpec{DesiredState: AppDesiredStateRunning, ImagePath: pod.Spec.Containers[0].Image}}
				var err error
				switch operation {
				case "deploy":
					err = d.DeployPod(context.Background(), pod, nil, nil)
				case "update":
					err = d.UpdatePod(context.Background(), pod)
				case "status":
					_, err = d.GetPodStatus(context.Background(), pod)
				case "transform":
					_, err = d.ConvertPodToAppConfigs(pod)
				case "status-transform":
					_, err = statusAppConfig(pod, "app", "selected-app")
				case "create-app":
					err = d.CreateAppHostingApp(context.Background(), cfg)
				case "reconcile":
					d.ReconcileApp(context.Background(), cfg)
					if cfg.Status.Phase != AppPhaseError || cfg.Status.Message != workloadidentity.ErrDisabled.Error() {
						t.Fatalf("unexpected reconcile result: %+v", cfg.Status)
					}
				}
				if operation != "reconcile" && !errors.Is(err, workloadidentity.ErrDisabled) {
					t.Fatalf("want fixed rejection, got %v", err)
				}
				if calls != 0 {
					t.Fatalf("selected workload made %d device calls", calls)
				}
			})
		}
	}
}

func TestWorkloadIdentitySelectionDoesNotBlockIOSXEDeletionObservation(t *testing.T) {
	reads := 0
	d := &XEDriver{client: &fakeNetworkClient{getHook: func(string, any) error { reads++; return errors.New("device unavailable") }}}
	cfg := &AppHostingConfig{
		Metadata: AppHostingMetadata{AppName: "selected-app", Pod: &v1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{workloadidentity.ProfileAnnotation: "pilot"}}}},
		Spec:     AppHostingSpec{DesiredState: AppDesiredStateDeleted},
	}
	d.ReconcileApp(context.Background(), cfg)
	if reads == 0 || cfg.Status.Message == workloadidentity.ErrDisabled.Error() {
		t.Fatalf("selection blocked delete reconciliation: reads=%d status=%+v", reads, cfg.Status)
	}
}
