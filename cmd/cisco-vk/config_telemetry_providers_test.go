// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/otelproviders"
)

func TestConfigTelemetryProvidersAllowsInvalidProjectionFallback(t *testing.T) {
	for _, endpoint := range []string{"", "http://127.0.0.1:4317"} {
		t.Run("endpoint="+endpoint, func(t *testing.T) {
			unsetTelemetryDeviceEnv(t)
			t.Setenv(envTelemetryDeviceName, "edge-cr") // Incomplete annotation projection.
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", endpoint)
			ctx := context.Background()
			opts := configReconcilerOptions{
				Spec:            &ciskov1.DeviceSpec{Driver: ciskov1.DeviceDriverXE, Address: "192.0.2.10"},
				DeviceNamespace: "edge", NodeName: "legacy-node", WorkerMode: workerModeNetworkManagement,
			}
			// Reproduce run.go's first attempt. It warns and passes nil providers
			// to IOS-XE bootstrap, which must not turn its rebuild into a fatal
			// controller-startup error for this telemetry-only configuration.
			providers, shutdown, err := buildTelemetryProviders(ctx, "legacy-node", opts)
			if !errors.Is(err, errInvalidTelemetryDeviceIdentity) || providers != nil || shutdown != nil {
				t.Fatalf("initial worker build did not reject the projection: providers=%v err=%v", providers, err)
			}
			opts.TelemetryProviders = providers
			providers, shutdown, err = configTelemetryProviders(ctx, "legacy-node", opts)
			if err != nil || providers != nil || shutdown != nil {
				t.Fatalf("config bootstrap must continue without telemetry: providers=%v err=%v", providers, err)
			}
			if telemetryLoggerProvider(providers) != nil || telemetryMeterProvider(providers) != nil || telemetryTracerProvider(providers) != nil {
				t.Fatal("disabled stack must retain signal-specific noop fallback inputs")
			}
		})
	}
}

func TestConfigTelemetryProvidersRetainsOtherInitializationFailures(t *testing.T) {
	unsetTelemetryDeviceEnv(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4317")
	t.Setenv(envOTELExporterOTLPHeaders, "invalid JSON")
	providers, shutdown, err := configTelemetryProviders(context.Background(), "legacy-node", configReconcilerOptions{
		Spec: &ciskov1.DeviceSpec{Driver: ciskov1.DeviceDriverXE},
	})
	if err == nil || errors.Is(err, errInvalidTelemetryDeviceIdentity) || providers != nil || shutdown != nil ||
		!strings.Contains(err.Error(), "telemetry OTel providers: "+envOTELExporterOTLPHeaders) {
		t.Fatalf("unrelated OTLP configuration error was swallowed or changed: %v", err)
	}
}

func TestConfigTelemetryProvidersPreservesSuppliedBundle(t *testing.T) {
	unsetTelemetryDeviceEnv(t)
	t.Setenv(envTelemetryDeviceName, "incomplete-projection")
	provided := &otelproviders.Providers{}
	providers, shutdown, err := configTelemetryProviders(context.Background(), "legacy-node", configReconcilerOptions{
		Spec: &ciskov1.DeviceSpec{Driver: ciskov1.DeviceDriverXE}, TelemetryProviders: provided,
	})
	if err != nil || providers != provided || shutdown != nil {
		t.Fatalf("bootstrap rebuilt or took ownership of supplied providers: providers=%v err=%v", providers, err)
	}
}
