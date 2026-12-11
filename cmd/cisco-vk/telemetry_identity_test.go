// Copyright 2026 Cisco Systems Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/otelproviders"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/emit"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/mapper"
	gpb "github.com/openconfig/gnmi/proto/gnmi"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/grpc"
)

// Capture actual SDK resources on all three OTLP signals: testing only the
// attribute map would miss SDK/environment precedence and exporter wiring.
func TestWorkerTelemetryResourceIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, namespace, uid  string
		mode                  workerMode
		vk, mdt, kubernetes   bool
		overrides, projection bool
	}{
		{name: "combined-custom-node", namespace: "blue", uid: "device-blue", mode: workerModeCombined, vk: true, mdt: true, kubernetes: true},
		{name: "split-apphosting", namespace: "blue", uid: "device-blue", mode: workerModeAppHosting, vk: true, kubernetes: true},
		{name: "split-network", namespace: "blue", uid: "device-blue", mode: workerModeNetworkManagement, mdt: true, kubernetes: true},
		{name: "same-device-name-other-namespace", namespace: "green", uid: "device-green", mode: workerModeNetworkManagement, mdt: true, kubernetes: true},
		{name: "standalone-without-object-uid", mode: workerModeCombined, vk: true, mdt: true},
		{name: "projection-precedes-extra-attributes", namespace: "blue", uid: "legacy-blue", mode: workerModeCombined, vk: true, mdt: true, kubernetes: true, overrides: true, projection: true},
		{name: "runtime-precedes-extra-attributes", namespace: "blue", uid: "device-blue", mode: workerModeCombined, vk: true, mdt: true, kubernetes: true, overrides: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unsetTelemetryDeviceEnv(t)
			if tc.projection {
				t.Setenv(envTelemetryDeviceName, "actual-cr")
				t.Setenv(envTelemetryDeviceNamespace, "actual-namespace")
				t.Setenv(envTelemetryDeviceUID, "actual-object-uid")
			}
			capture, endpoint := newTelemetryIdentityReceiver(t)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+endpoint)
			t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
			t.Setenv(envOTELExporterOTLPHeaders, "")
			t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
			t.Setenv("OTEL_SERVICE_NAME", "")
			t.Setenv(envCVKResourceAttributes, "")
			for _, env := range []string{"POD_NAME", "POD_UID", "POD_NAMESPACE", "NODE_NAME"} {
				t.Setenv(env, "")
			}
			identity := workerRuntimeIdentity{
				DeviceName: "edge-01", DeviceNamespace: tc.namespace, DeviceUID: tc.uid,
				NodeName: "virtual-custom-edge", WorkerMode: tc.mode,
			}
			// The worker namespace need not be the device namespace in the
			// standalone builder contract; these represent different objects.
			podUID := "worker-" + tc.name
			if tc.kubernetes {
				t.Setenv("NODE_NAME", "physical-worker-node")
				t.Setenv("POD_NAME", "cvk-worker")
				t.Setenv("POD_UID", podUID)
				t.Setenv("POD_NAMESPACE", "workers")
			}
			if tc.overrides {
				t.Setenv("OTEL_SERVICE_NAME", "wrong-service-name-variable")
				t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "service.name=wrong-sdk-service,service.instance.id=wrong-sdk-instance,cisco.device.name=wrong-sdk-device,host.name=wrong-sdk-host,k8s.node.name=wrong-sdk-node,site.id=sdk-site,otel.only=retained")
				extra := map[string]string{
					"service.name": "wrong-service", "service.instance.id": "wrong-instance", "host.name": "wrong-host", "net.peer.name": "wrong-peer",
					"cisco.device.name": "wrong-device", "cisco.device.namespace": "wrong-namespace", "cisco.device.uid": "wrong-device-uid", "cisco.device.address": "wrong-address",
					"cvk.virtual_node.name": "wrong-virtual-node", "cvk.worker.mode": "unbounded-mode", "cvk.process.role": "wrong-role", "cvk.driver.kind": "wrong-driver",
					"k8s.node.name": "wrong-node", "k8s.namespace.name": "wrong-pod-namespace", "k8s.pod.name": "wrong-pod", "k8s.pod.uid": "wrong-pod-uid",
					"site.id": "cvk-site", "team": "network",
				}
				encoded, err := json.Marshal(extra)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv(envCVKResourceAttributes, string(encoded))
			}
			spec := &ciskov1.DeviceSpec{Address: "192.0.2.10", Driver: ciskov1.DeviceDriverXE}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			services := map[string]string{}
			if tc.vk {
				providers, shutdown, err := buildVKProviders(ctx, identity, spec)
				if err != nil {
					t.Fatal(err)
				}
				emitIdentitySignals(t, ctx, providers, shutdown)
				services["cisco-vk-vk"] = processRoleVKProvider
			}
			if tc.mdt {
				providers, shutdown, err := buildTelemetryProviders(ctx, identity.DeviceName, configReconcilerOptions{
					Spec: spec, DeviceNamespace: identity.DeviceNamespace, DeviceUID: identity.DeviceUID,
					NodeName: identity.NodeName, WorkerMode: identity.WorkerMode,
				})
				if err != nil {
					t.Fatal(err)
				}
				emitIdentitySignals(t, ctx, providers, shutdown)
				services["cisco-vk-telemetry"] = processRoleTelemetryEmitter
			}
			host, err := os.Hostname()
			if err != nil {
				t.Fatal(err)
			}
			if tc.kubernetes {
				host = "physical-worker-node"
			}
			for service, role := range services {
				want := map[string]string{
					"service.name": service, "cvk.process.role": role, "host.name": host,
					"cisco.device.name": "edge-01", "cisco.device.address": "192.0.2.10", "net.peer.name": "192.0.2.10",
					"cvk.worker.mode": string(tc.mode), "cvk.driver.kind": string(ciskov1.DeviceDriverXE),
				}
				if tc.mode != workerModeNetworkManagement {
					want["cvk.virtual_node.name"] = "virtual-custom-edge"
				}
				if tc.namespace != "" {
					want["cisco.device.namespace"] = tc.namespace
				}
				if tc.uid != "" {
					want["cisco.device.uid"] = tc.uid
				}
				if tc.projection {
					want["cisco.device.name"] = "actual-cr"
					want["cisco.device.namespace"] = "actual-namespace"
					want["cisco.device.uid"] = "actual-object-uid"
				}
				if tc.kubernetes {
					want["k8s.node.name"], want["k8s.namespace.name"] = "physical-worker-node", "workers"
					want["k8s.pod.name"], want["k8s.pod.uid"] = "cvk-worker", podUID
					want["service.instance.id"] = podUID
					if service == "cisco-vk-telemetry" {
						want["service.instance.id"] += ":edge-01"
					}
				} else if service == "cisco-vk-vk" {
					want["service.instance.id"] = "virtual-custom-edge"
				} else {
					want["service.instance.id"] = "edge-01:edge-01"
				}
				if tc.overrides {
					want["site.id"], want["team"], want["otel.only"] = "cvk-site", "network", "retained"
				}
				for _, signal := range []string{"traces", "metrics", "logs"} {
					resources := capture.resources(signal, service)
					if len(resources) == 0 {
						t.Fatalf("no %s resource exported for %s", signal, service)
					}
					for _, attrs := range resources {
						for key, value := range want {
							if attrs[key] != value {
								t.Errorf("%s/%s %s=%q, want %q", signal, service, key, attrs[key], value)
							}
						}
						absent := []string{"k8s.cluster.uid", "k8s.cluster.name", "k8s.node.uid"}
						if tc.mode == workerModeNetworkManagement {
							absent = append(absent, "cvk.virtual_node.name")
						}
						if tc.uid == "" {
							absent = append(absent, "cisco.device.uid")
						}
						if tc.namespace == "" {
							absent = append(absent, "cisco.device.namespace")
						}
						if !tc.kubernetes {
							absent = append(absent, "k8s.node.name", "k8s.pod.name", "k8s.pod.uid", "k8s.namespace.name")
						}
						for _, key := range absent {
							if _, present := attrs[key]; present {
								t.Errorf("%s/%s invented identity %s=%q", signal, service, key, attrs[key])
							}
						}
					}
				}
			}
		})
	}
}

// Reproduce the reconciler's per-event CVK_RESOURCE_ATTRIBUTES merge, whose
// base lacks device UID/namespace. These values must not escape onto datapoint
// labels and impersonate the independently established SDK resource identity.
func TestTelemetryIdentityOverridesDoNotBecomeDataPointAttributes(t *testing.T) {
	unsetTelemetryDeviceEnv(t)
	t.Setenv(envTelemetryDeviceName, "actual-cr")
	t.Setenv(envTelemetryDeviceNamespace, "blue")
	t.Setenv(envTelemetryDeviceUID, "device-blue")
	capture, endpoint := newTelemetryIdentityReceiver(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+endpoint)
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
	t.Setenv(envOTELExporterOTLPHeaders, "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	for _, env := range []string{"POD_NAME", "POD_UID", "POD_NAMESPACE", "NODE_NAME"} {
		t.Setenv(env, "")
	}
	extra := map[string]string{"team": "network"}
	identity := map[string]string{
		"cisco.device.name":      "actual-cr",
		"cisco.device.namespace": "blue", "cisco.device.uid": "device-blue",
		"cvk.virtual_node.name": "virtual-custom-edge", "cvk.worker.mode": string(workerModeCombined),
	}
	for key := range identity {
		extra[key] = "forged"
		extra[strings.ReplaceAll(key, ".", "_")] = "forged-normalized"
	}
	encoded, err := json.Marshal(extra)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envCVKResourceAttributes, string(encoded))
	spec := &ciskov1.DeviceSpec{Address: "192.0.2.10", Driver: ciskov1.DeviceDriverXE}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	providers, shutdown, err := buildTelemetryProviders(ctx, "edge-01", configReconcilerOptions{
		Spec: spec, DeviceNamespace: "blue", DeviceUID: "device-blue",
		NodeName: "virtual-custom-edge", WorkerMode: workerModeCombined,
	})
	if err != nil {
		t.Fatal(err)
	}
	resourceAttrs, err := telemetryResourceAttributes(map[string]string{
		"cisco.device.address": spec.Address, "cisco.device.driver": string(spec.Driver),
	})
	if err != nil {
		t.Fatal(err)
	}
	events := mapper.New().Process(&gpb.Notification{Update: []*gpb.Update{
		{Path: &gpb.Path{Elem: []*gpb.PathElem{{Name: "system"}, {Name: "cpu"}}}, Val: &gpb.TypedValue{Value: &gpb.TypedValue_UintVal{UintVal: 7}}},
		{Path: &gpb.Path{Elem: []*gpb.PathElem{{Name: "system"}, {Name: "state"}}}, Val: &gpb.TypedValue{Value: &gpb.TypedValue_StringVal{StringVal: "ready"}}},
	}}, mapper.EventContext{
		Device: "edge-01", Subscription: "blue/telemetry/system", ResourceAttributes: resourceAttrs, ReceiveTime: time.Now(),
	})
	if count := emit.NewMetricsEmitter(providers.Meter).Emit(ctx, events); count != 1 {
		t.Fatalf("emitted %d metrics, want 1", count)
	}
	if count := emit.NewLogsEmitter(providers.Logger).Emit(ctx, events); count != 1 {
		t.Fatalf("emitted %d logs, want 1", count)
	}
	if err := shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for _, signal := range []string{"metrics", "logs"} {
		resources := capture.resources(signal, "cisco-vk-telemetry")
		if len(resources) == 0 {
			t.Fatalf("missing %s resource", signal)
		}
		for _, attrs := range resources {
			for key, want := range identity {
				if attrs[key] != want {
					t.Errorf("%s resource %s=%q, want %q", signal, key, attrs[key], want)
				}
			}
		}
		withCustomMetadata := 0
		for _, attrs := range capture.points(signal) {
			for key := range identity {
				for _, candidate := range []string{key, strings.ReplaceAll(key, ".", "_")} {
					if value, present := attrs[candidate]; present {
						t.Errorf("%s datapoint relabels resource identity %s=%q", signal, candidate, value)
					}
				}
			}
			if attrs["team"] == "network" && attrs["device"] == "edge-01" {
				withCustomMetadata++
			}
		}
		if withCustomMetadata != 1 {
			t.Errorf("%s exported %d mapped datapoints with retained custom metadata, want 1", signal, withCustomMetadata)
		}
	}
}

func emitIdentitySignals(t *testing.T, ctx context.Context, providers *otelproviders.Providers, shutdown func(context.Context) error) {
	t.Helper()
	if providers == nil || shutdown == nil {
		t.Fatal("expected enabled telemetry providers")
	}
	_, span := providers.Tracer.Tracer("identity-test").Start(ctx, "identity-proof")
	span.End()
	counter, err := providers.Meter.Meter("identity-test").Int64Counter("identity_proof_total")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(ctx, 1)
	var record otellog.Record
	record.SetBody(attribute.StringValue("identity proof"))
	providers.Logger.Logger("identity-test").Emit(ctx, record)
	if err := shutdown(ctx); err != nil {
		t.Fatalf("flush telemetry resources: %v", err)
	}
}

type telemetryIdentityCapture struct {
	mu       sync.Mutex
	bySignal map[string][]map[string]string
	byPoint  map[string][]map[string]string
}

func (c *telemetryIdentityCapture) addPoint(signal string, values []*commonpb.KeyValue) {
	attrs := make(map[string]string, len(values))
	for _, attr := range values {
		attrs[attr.GetKey()] = attr.GetValue().GetStringValue()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byPoint[signal] = append(c.byPoint[signal], attrs)
}

func (c *telemetryIdentityCapture) points(signal string) []map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]map[string]string(nil), c.byPoint[signal]...)
}

func (c *telemetryIdentityCapture) add(signal string, resource *resourcepb.Resource) {
	attrs := make(map[string]string, len(resource.GetAttributes()))
	for _, attr := range resource.GetAttributes() {
		attrs[attr.GetKey()] = attr.GetValue().GetStringValue()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bySignal[signal] = append(c.bySignal[signal], attrs)
}

func (c *telemetryIdentityCapture) resources(signal, service string) []map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var result []map[string]string
	for _, attrs := range c.bySignal[signal] {
		if attrs["service.name"] == service {
			result = append(result, attrs)
		}
	}
	return result
}

type telemetryTraceIdentityReceiver struct {
	collectortrace.UnimplementedTraceServiceServer
	capture *telemetryIdentityCapture
}

func (s telemetryTraceIdentityReceiver) Export(_ context.Context, req *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	for _, item := range req.GetResourceSpans() {
		s.capture.add("traces", item.GetResource())
	}
	return &collectortrace.ExportTraceServiceResponse{}, nil
}

type telemetryMetricIdentityReceiver struct {
	collectormetrics.UnimplementedMetricsServiceServer
	capture *telemetryIdentityCapture
}

func (s telemetryMetricIdentityReceiver) Export(_ context.Context, req *collectormetrics.ExportMetricsServiceRequest) (*collectormetrics.ExportMetricsServiceResponse, error) {
	for _, item := range req.GetResourceMetrics() {
		s.capture.add("metrics", item.GetResource())
		for _, scope := range item.GetScopeMetrics() {
			for _, metric := range scope.GetMetrics() {
				for _, point := range metric.GetGauge().GetDataPoints() {
					s.capture.addPoint("metrics", point.GetAttributes())
				}
				for _, point := range metric.GetSum().GetDataPoints() {
					s.capture.addPoint("metrics", point.GetAttributes())
				}
			}
		}
	}
	return &collectormetrics.ExportMetricsServiceResponse{}, nil
}

type telemetryLogIdentityReceiver struct {
	collectorlogs.UnimplementedLogsServiceServer
	capture *telemetryIdentityCapture
}

func (s telemetryLogIdentityReceiver) Export(_ context.Context, req *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	for _, item := range req.GetResourceLogs() {
		s.capture.add("logs", item.GetResource())
		for _, scope := range item.GetScopeLogs() {
			for _, record := range scope.GetLogRecords() {
				s.capture.addPoint("logs", record.GetAttributes())
			}
		}
	}
	return &collectorlogs.ExportLogsServiceResponse{}, nil
}

func newTelemetryIdentityReceiver(t *testing.T) (*telemetryIdentityCapture, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	capture := &telemetryIdentityCapture{bySignal: map[string][]map[string]string{}, byPoint: map[string][]map[string]string{}}
	server := grpc.NewServer()
	collectortrace.RegisterTraceServiceServer(server, telemetryTraceIdentityReceiver{capture: capture})
	collectormetrics.RegisterMetricsServiceServer(server, telemetryMetricIdentityReceiver{capture: capture})
	collectorlogs.RegisterLogsServiceServer(server, telemetryLogIdentityReceiver{capture: capture})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		<-done
	})
	return capture, listener.Addr().String()
}
