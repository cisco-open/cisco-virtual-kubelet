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

package emit

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	configv1alpha1 "github.com/cisco/virtual-kubelet-cisco/api/config/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/classifier"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/mapper"
	gpb "github.com/openconfig/gnmi/proto/gnmi"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestMetricsDeviceTimestampDoesNotSplitSeries(t *testing.T) {
	emitter, reader := newTestMetricsEmitter(t)
	mapping := mapper.New()
	ec := mapper.EventContext{Device: "edge-01", Subscription: "network/fixture/interfaces"}
	counterValues := []float64{100, 160, 20, 45}
	wantCumulative := []float64{100, 160, 160, 185}
	for sample, value := range counterValues {
		timestamp := int64(sample+1) * int64(time.Second)
		ec.ReceiveTime = time.Unix(0, timestamp).Add(time.Millisecond)
		// Operator resource mappings can supply the Prometheus spelling too.
		ec.ResourceAttributes = map[string]string{"cisco_device_timestamp": strconv.FormatInt(timestamp, 10)}
		notification := &gpb.Notification{Timestamp: timestamp}
		for index, name := range []string{"GigabitEthernet1/0/1", "GigabitEthernet1/0/2"} {
			counter := value
			if index == 1 {
				counter = 400 + float64(sample)*30
			}
			for leaf, number := range map[string]float64{"statistics/in-octets": counter, "state/mtu": 1500 + float64(sample+index)} {
				notification.Update = append(notification.Update, &gpb.Update{
					Path: &gpb.Path{Elem: dashboardPath("Cisco-IOS-XE-interfaces-oper:interfaces", "interface", name, leaf)},
					Val:  &gpb.TypedValue{Value: &gpb.TypedValue_DoubleVal{DoubleVal: number}},
				})
			}
		}
		events := mapping.Process(notification, ec)
		wantEmitted := 4
		if sample == 2 { // A reset is tracked, never emitted as a negative delta.
			wantEmitted--
		}
		if got := emitter.Emit(context.Background(), events); got != wantEmitted {
			t.Fatalf("sample %d emitted %d, want %d", sample, got, wantEmitted)
		}
		rm := collectMetrics(t, reader)
		var counters []metricdata.DataPoint[float64]
		var gauges []metricdata.DataPoint[float64]
		for _, scope := range rm.ScopeMetrics {
			for _, metric := range scope.Metrics {
				switch metric.Name {
				case "statistics_in_octets":
					counters = metric.Data.(metricdata.Sum[float64]).DataPoints
				case "state_mtu":
					gauges = metric.Data.(metricdata.Gauge[float64]).DataPoints
				}
			}
		}
		if len(counters) != 2 || len(gauges) != 2 {
			t.Fatalf("sample %d: counters=%d gauges=%d, want one stable series per interface", sample, len(counters), len(gauges))
		}
		for _, points := range [][]metricdata.DataPoint[float64]{counters, gauges} {
			for _, point := range points {
				assertNoMetricDeviceTimestamp(t, point.Attributes)
				if attrString(point.Attributes, "device") != ec.Device || attrString(point.Attributes, "subscription") != ec.Subscription {
					t.Fatalf("metric lost source identity: %v", point.Attributes)
				}
			}
		}
		for _, point := range counters {
			want := wantCumulative[sample]
			if attrString(point.Attributes, "name") == "GigabitEthernet1/0/2" {
				want = 400 + float64(sample)*30
			}
			if point.Value != want {
				t.Fatalf("sample %d counter %s=%g, want cumulative %g", sample, attrString(point.Attributes, "name"), point.Value, want)
			}
		}
		for _, point := range gauges {
			want := 1500 + float64(sample)
			if attrString(point.Attributes, "name") == "GigabitEthernet1/0/2" {
				want++
			}
			if point.Value != want {
				t.Fatalf("sample %d gauge %s=%g, want latest %g", sample, attrString(point.Attributes, "name"), point.Value, want)
			}
		}
		if sample >= 2 {
			point, ok := intSumPoint(rm, counterResetsSelfMetric)
			if !ok || point.Value != 1 {
				t.Fatalf("sample %d resets=%+v, want exactly one", sample, point)
			}
		}
	}
}

func TestMetricTimestampAliasesAreNotDimensions(t *testing.T) {
	for _, key := range []string{"cisco.device.timestamp", "cisco_device_timestamp"} {
		for _, source := range []string{"resource", "attributes"} {
			t.Run(key+"/"+source, func(t *testing.T) {
				emitter, reader := newTestMetricsEmitter(t)
				for sample, value := range []float64{100, 160} {
					event := metricEvent("counter", classifier.MetricKindSum, value, "stable-series")
					kv := mapper.KeyValue{Key: key, Value: strconv.Itoa(sample + 1)}
					if source == "resource" {
						event.Resource = append(event.Resource, kv)
					} else {
						event.Attributes = append(event.Attributes, kv)
					}
					emitter.Emit(context.Background(), []mapper.MappedEvent{event})
				}
				rm := collectMetrics(t, reader)
				for _, scope := range rm.ScopeMetrics {
					for _, metric := range scope.Metrics {
						if metric.Name != "counter" {
							continue
						}
						points := metric.Data.(metricdata.Sum[float64]).DataPoints
						if len(points) != 1 || points[0].Value != 160 {
							t.Fatalf("counter split across timestamp dimensions: %+v", points)
						}
						assertNoMetricDeviceTimestamp(t, points[0].Attributes)
						return
					}
				}
				t.Fatal("counter not emitted")
			})
		}
	}
}

func TestMetricTimestampFilteringPreservesOtherSignals(t *testing.T) {
	metrics, _ := newTestMetricsEmitter(t)
	logs, logExporter := newCaptureEmitter(t)
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	transitions := []configv1alpha1.Transition{operStatusTransition()}
	traces := NewTracesEmitter(provider, nil, transitions)
	mapping := mapper.New()
	receiveTime := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for sample, state := range []string{"down", "up"} {
		timestamp := int64(sample+1) * int64(time.Second)
		notification := &gpb.Notification{Timestamp: timestamp, Update: []*gpb.Update{
			{Path: &gpb.Path{Elem: dashboardPath("interfaces", "interface", "Gi1", "state/oper-status")}, Val: &gpb.TypedValue{Value: &gpb.TypedValue_StringVal{StringVal: state}}},
			{Path: &gpb.Path{Elem: dashboardPath("interfaces", "interface", "Gi1", "state/counters/in-octets")}, Val: &gpb.TypedValue{Value: &gpb.TypedValue_UintVal{UintVal: uint64(sample+1) * 100}}},
		}}
		events := mapping.Process(notification, mapper.EventContext{
			Device: "edge-01", Subscription: "interfaces", ReceiveTime: receiveTime.Add(time.Duration(sample) * time.Second),
			Mapping: &configv1alpha1.MappingConfig{Transitions: transitions},
		})
		metrics.Emit(context.Background(), events)
		// Metric filtering must not mutate the events shared with other emitters.
		for _, event := range events {
			if got := attrValue(event.Attributes, "cisco.device.timestamp"); got != strconv.FormatInt(timestamp, 10) {
				t.Fatalf("%s event timestamp=%q, want device timestamp retained", event.Signal, got)
			}
		}
		logs.Emit(context.Background(), events)
		traces.Emit(context.Background(), events)
	}
	records := logExporter.Records()
	if len(records) != 2 {
		t.Fatalf("logs=%d, want two state observations", len(records))
	}
	for sample, record := range records {
		want := fmt.Sprint(int64(sample+1) * int64(time.Second))
		if got := logAttr(record, "cisco.device.timestamp"); got != want {
			t.Fatalf("log timestamp=%q, want %q", got, want)
		}
	}
	spans := recorder.Ended()
	if len(spans) != 1 || !spans[0].StartTime().Equal(receiveTime) || !spans[0].EndTime().Equal(receiveTime.Add(time.Second)) {
		t.Fatalf("transition trace timing changed: %+v", spans)
	}
}

func assertNoMetricDeviceTimestamp(t *testing.T, attrs attribute.Set) {
	t.Helper()
	for _, key := range []string{"cisco.device.timestamp", "cisco_device_timestamp"} {
		if _, present := attrs.Value(attribute.Key(key)); present {
			t.Fatalf("device sample timestamp must not be a metric dimension: %s in %v", key, attrs)
		}
	}
}
