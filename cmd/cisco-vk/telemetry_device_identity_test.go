// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
)

func unsetTelemetryDeviceEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{envTelemetryDeviceName, envTelemetryDeviceNamespace, envTelemetryDeviceUID} {
		// Setenv registers restoration of the original presence and value.
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveTelemetryDeviceIdentity(t *testing.T) {
	legacy := workerRuntimeIdentity{DeviceName: "virtual-edge", DeviceNamespace: "workers"}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want telemetryDeviceIdentity
	}{
		{"standalone-without-uid", nil, telemetryDeviceIdentity{Name: "virtual-edge", Namespace: "workers"}},
		{"projected-device", map[string]string{
			envTelemetryDeviceName: "edge-cr", envTelemetryDeviceNamespace: "devices", envTelemetryDeviceUID: "opaque-object-uid",
		}, telemetryDeviceIdentity{Name: "edge-cr", Namespace: "devices", UID: "opaque-object-uid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unsetTelemetryDeviceEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			got, err := resolveTelemetryDeviceIdentity(legacy)
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	t.Run("legacy-known-uid", func(t *testing.T) {
		unsetTelemetryDeviceEnv(t)
		legacy.DeviceUID = "legacy-managed-uid"
		got, err := resolveTelemetryDeviceIdentity(legacy)
		if err != nil || got.UID != legacy.DeviceUID {
			t.Fatalf("lost existing runtime UID: %+v, %v", got, err)
		}
	})
}

func TestRejectInvalidTelemetryDeviceProjection(t *testing.T) {
	valid := map[string]string{envTelemetryDeviceName: "edge-cr", envTelemetryDeviceNamespace: "devices", envTelemetryDeviceUID: "opaque-object-uid"}
	for _, tc := range []struct {
		name, key, value string
		absent           bool
	}{
		{"missing-name", envTelemetryDeviceName, "", true},
		{"missing-namespace", envTelemetryDeviceNamespace, "", true},
		{"missing-uid", envTelemetryDeviceUID, "", true},
		{"empty-name", envTelemetryDeviceName, "", false},
		{"empty-namespace", envTelemetryDeviceNamespace, "", false},
		{"empty-uid", envTelemetryDeviceUID, "", false},
		{"invalid-name", envTelemetryDeviceName, "invalid/SECRET", false},
		{"padded-name", envTelemetryDeviceName, " padded-name ", false},
		{"invalid-namespace", envTelemetryDeviceNamespace, "invalid/SECRET", false},
		{"long-name", envTelemetryDeviceName, strings.Repeat("a", 254), false},
		{"long-namespace", envTelemetryDeviceNamespace, strings.Repeat("a", 64), false},
		{"long-uid", envTelemetryDeviceUID, strings.Repeat("a", 129), false},
		{"spaced-uid", envTelemetryDeviceUID, "secret uid", false},
		{"control-uid", envTelemetryDeviceUID, "secret\nuid", false},
		{"invalid-utf8-uid", envTelemetryDeviceUID, "secret\xffuid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unsetTelemetryDeviceEnv(t)
			for key, value := range valid {
				t.Setenv(key, value)
			}
			if tc.absent {
				if err := os.Unsetenv(tc.key); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv(tc.key, tc.value)
			}
			got, err := resolveTelemetryDeviceIdentity(workerRuntimeIdentity{DeviceName: "legacy-fallback"})
			if !errors.Is(err, errInvalidTelemetryDeviceIdentity) || got != (telemetryDeviceIdentity{}) {
				t.Fatalf("invalid projection must not fall back: got %+v, %v", got, err)
			}
			if tc.value != "" && strings.Contains(err.Error(), tc.value) {
				t.Fatalf("error echoes invalid identity: %q", err)
			}
		})
	}
}

func TestInvalidTelemetryProjectionRejectsOnlyWorkerProviders(t *testing.T) {
	// An explicitly empty Downward API projection is distinct from a legacy
	// worker with all three variables absent. Do not silently mislabel signals.
	for _, key := range []string{envTelemetryDeviceName, envTelemetryDeviceNamespace, envTelemetryDeviceUID} {
		t.Setenv(key, "")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	ctx := context.Background()
	spec := &ciskov1.DeviceSpec{Address: "192.0.2.10", Driver: ciskov1.DeviceDriverXE}
	providers, shutdown, err := buildVKProviders(ctx, workerRuntimeIdentity{DeviceName: "virtual-edge"}, spec)
	if err == nil || providers != nil || shutdown != nil {
		t.Fatalf("invalid VK identity should return no providers: %v", err)
	}
	providers, shutdown, err = buildTelemetryProviders(ctx, "virtual-edge", configReconcilerOptions{Spec: spec})
	if err == nil || providers != nil || shutdown != nil {
		t.Fatalf("invalid MDT identity should return no providers: %v", err)
	}
	// Manager telemetry has no per-device projection and must ignore it.
	providers, shutdown, err = buildControllerProviders(ctx)
	if err != nil || providers != nil || shutdown != nil {
		t.Fatalf("worker projection affected disabled manager telemetry: %v", err)
	}
}
