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
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	configv1alpha1 "github.com/cisco/virtual-kubelet-cisco/api/config/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/classifier"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/mapper"
	gpb "github.com/openconfig/gnmi/proto/gnmi"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"sigs.k8s.io/yaml"
)

const dashboardRepoRoot = "../../.."

type mdtDashboard struct {
	UID    string `json:"uid"`
	Panels []struct {
		ID         int                  `json:"id"`
		Title      string               `json:"title"`
		Type       string               `json:"type"`
		Datasource struct{ UID string } `json:"datasource"`
		Targets    []struct {
			Expr         string `json:"expr"`
			LegendFormat string `json:"legendFormat"`
			RefID        string `json:"refId"`
		} `json:"targets"`
	} `json:"panels"`
	Templating struct {
		List []struct {
			Name       string          `json:"name"`
			Type       string          `json:"type"`
			Query      json.RawMessage `json:"query"`
			Definition string          `json:"definition"`
			Multi      bool            `json:"multi"`
			IncludeAll bool            `json:"includeAll"`
			AllValue   string          `json:"allValue"`
		} `json:"list"`
	} `json:"templating"`
}

func readMDTDashboard(t *testing.T) mdtDashboard {
	t.Helper()
	path := filepath.Join(dashboardRepoRoot, "charts/cisco-virtual-kubelet/dashboards/grafana/cvk-mdt-overview.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var dashboard mdtDashboard
	if err := json.Unmarshal(data, &dashboard); err != nil {
		t.Fatal(err)
	}
	return dashboard
}

func TestMDTDashboardSelectors(t *testing.T) {
	dashboard := readMDTDashboard(t)
	if dashboard.UID != "cvk-mdt-overview" {
		t.Fatalf("dashboard import must retain its UID: %q", dashboard.UID)
	}
	variables := map[string]bool{}
	for _, variable := range dashboard.Templating.List {
		variables[variable.Name] = true
		if variable.Type == "datasource" {
			if string(variable.Query) != `"prometheus"` {
				t.Errorf("datasource query = %s", variable.Query)
			}
			continue
		}
		if !variable.Multi || !variable.IncludeAll || variable.AllValue != ".*" {
			t.Errorf("%s must support regex multi-selection and All", variable.Name)
		}
		var query struct{ Query string }
		if err := json.Unmarshal(variable.Query, &query); err != nil || query.Query != variable.Definition {
			t.Errorf("%s query/definition mismatch: %s", variable.Name, variable.Query)
		}
		if variable.Name != "device" && !strings.Contains(query.Query, `device=~"$device"`) {
			t.Errorf("%s discovery is not device-scoped", variable.Name)
		}
	}
	for _, name := range []string{"DS_PROMETHEUS", "device", "container", "interface"} {
		if !variables[name] {
			t.Errorf("missing variable %q", name)
		}
	}
	selectors := regexp.MustCompile(`\{([^{}]*)\}`)
	for _, panel := range dashboard.Panels {
		for _, target := range panel.Targets {
			if panel.Datasource.UID != "${DS_PROMETHEUS}" {
				t.Errorf("%s has a fixed datasource", panel.Title)
			}
			for _, selector := range selectors.FindAllStringSubmatch(target.Expr, -1) {
				if !strings.Contains(selector[1], `device=~"$device"`) {
					t.Errorf("%s: unscoped selector %s", panel.Title, selector[0])
				}
			}
			if panel.Type != "table" && (!strings.Contains(target.LegendFormat, "{{device}}") || !strings.Contains(target.LegendFormat, "{{subscription}}")) {
				t.Errorf("%s legend hides device or subscription identity", panel.Title)
			}
			if strings.Contains(target.Expr, "cvk_app_hosting") || strings.Contains(target.Expr, "cisco_device_name") {
				t.Errorf("%s still depends on legacy names or optional resource promotion", panel.Title)
			}
			if strings.Contains(target.Expr, "rate(") && !strings.Contains(target.Expr, "[$__rate_interval]") {
				t.Errorf("%s rate must use the datasource scrape interval", panel.Title)
			}
		}
	}
}

type dashboardInputSeries struct {
	Series string `json:"series"`
	Values string `json:"values"`
}

type dashboardSample struct {
	Labels string  `json:"labels"`
	Value  float64 `json:"value"`
}

type dashboardQueryTest struct {
	Expr       string            `json:"expr"`
	EvalTime   string            `json:"eval_time"`
	ExpSamples []dashboardSample `json:"exp_samples"`
}

// Exercise the actual dashboard queries against actual Mapper -> OTel SDK
// output. The fixture models standard Prometheus underscore translation and
// counter suffixes, the explicit dashboard contract, not custom exporter
// namespaces or resource-to-telemetry conversion. promtool parses and evaluates
// PromQL; no query evaluator is reimplemented in this test.
func TestMDTDashboardPromQL(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		if os.Getenv("CVK_REQUIRE_PROMTOOL") == "1" {
			t.Fatal("promtool is required by CVK_REQUIRE_PROMTOOL=1")
		}
		t.Skip("install promtool to execute dashboard queries (required in CI)")
	}
	dashboard := readMDTDashboard(t)
	for _, layout := range []string{"native", "openconfig", "example-aliases"} {
		t.Run(layout, func(t *testing.T) {
			series := dashboardFixture(t, layout)
			var queries []dashboardQueryTest
			for _, selection := range []struct {
				device, app, iface string
				devices            []string
				appScale, ifScale  float64
			}{
				{`edge\\.1`, `demo\\.v1`, "GigabitEthernet1/0/1", []string{"edge.1"}, 1, 1},
				{"edge-2", `demo\\.v1`, "GigabitEthernet1/0/1", []string{"edge-2"}, 1, 1},
				{`(edge\\.1|edge-2)`, `demo\\.v1`, "GigabitEthernet1/0/1", []string{"edge.1", "edge-2"}, 1, 1},
				{".*", "(demo\\\\.v1|auxiliary)", "(GigabitEthernet1/0/1|Loopback0)", []string{"edge.1", "edge-2"}, 1.5, 1.5},
				{".*", ".*", ".*", []string{"edge.1", "edge-2"}, 1.5, 1.5},
				{"missing", ".*", ".*", nil, 1.5, 1.5},
			} {
				interpolate := func(expr string) string {
					return strings.NewReplacer("$__rate_interval", "5m", "$device", selection.device, "$container", selection.app, "$interface", selection.iface).Replace(expr)
				}
				for _, panel := range dashboard.Panels {
					for _, target := range panel.Targets {
						expr := interpolate(target.Expr)
						if strings.Contains(expr, "$") {
							t.Fatalf("unhandled dashboard variable: %s", expr)
						}
						// Every panel must return independent device series. Two
						// identical app/interface names must never collapse fleet data.
						count := dashboardQueryTest{Expr: "count by (device) (count by (device) (" + expr + "))", EvalTime: "5m"}
						for _, device := range selection.devices {
							count.ExpSamples = append(count.ExpSamples, dashboardSample{Labels: fmt.Sprintf(`{device=%q}`, device), Value: 1})
						}
						queries = append(queries, count)
						// Independent expected values catch wrong app/interface labels,
						// cross-device memory ratios and unfiltered auxiliary entities.
						if base, ok := dashboardExpected(panel.ID, target.RefID); ok {
							values := dashboardQueryTest{Expr: "sum by (device) (" + expr + ")", EvalTime: "5m"}
							for _, device := range selection.devices {
								factor := 1.0
								if device == "edge-2" {
									factor = 2
								}
								value := base * factor
								if panel.ID >= 110 && panel.ID <= 180 {
									value *= selection.appScale
								}
								if panel.ID == 220 {
									value *= selection.ifScale
								}
								if panel.ID == 210 {
									value = 100 - 25*factor
								}
								values.ExpSamples = append(values.ExpSamples, dashboardSample{Labels: fmt.Sprintf(`{device=%q}`, device), Value: value})
							}
							queries = append(queries, values)
						}
					}
				}
				// Grafana label_values is not PromQL. Evaluate its selector in
				// Prometheus and assert the labels offered by each dropdown.
				for _, variable := range dashboard.Templating.List {
					if variable.Type != "query" {
						continue
					}
					query := interpolate(variable.Definition)
					body := strings.TrimSuffix(strings.TrimPrefix(query, "label_values("), ")")
					split := strings.LastIndex(body, ",")
					if split < 0 {
						t.Fatalf("unsupported variable query: %s", query)
					}
					selector, label := body[:split], strings.TrimSpace(body[split+1:])
					check := dashboardQueryTest{Expr: "group by (" + label + ") (" + selector + ")", EvalTime: "5m"}
					var labels []string
					switch variable.Name {
					case "device":
						labels = []string{"edge.1", "edge-2"}
					case "container":
						if len(selection.devices) > 0 {
							labels = []string{"demo.v1", "auxiliary"}
						}
					case "interface":
						if len(selection.devices) > 0 {
							labels = []string{"GigabitEthernet1/0/1", "Loopback0"}
						}
					default:
						t.Fatalf("variable %s has no fixture expectation", variable.Name)
					}
					for _, value := range labels {
						check.ExpSamples = append(check.ExpSamples, dashboardSample{Labels: fmt.Sprintf("{%s=%q}", label, value), Value: 1})
					}
					queries = append(queries, check)
				}
			}
			input := map[string]any{"rule_files": []string{}, "evaluation_interval": "1m", "tests": []any{map[string]any{"interval": "1m", "input_series": series, "promql_expr_test": queries}}}
			data, err := json.Marshal(input) // JSON is valid YAML for promtool.
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "dashboard.test.yml")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if output, err := exec.CommandContext(context.Background(), promtool, "test", "rules", path).CombinedOutput(); err != nil {
				t.Fatalf("dashboard PromQL (%d checks): %v\n%s", len(queries), err, output)
			}
			t.Logf("evaluated %d query assertions against %d emitted series", len(queries), len(series))
		})
	}
}

func dashboardExpected(id int, ref string) (float64, bool) {
	base, ok := map[int]float64{110: 2, 120: 30, 130: 100, 140: 2, 150: 256, 160: 512, 170: 40, 180: 10, 210: 75, 220: 10, 230: 35}[id]
	if (id == 180 || id == 220) && ref == "B" {
		base = 5
	}
	return base, ok
}

func dashboardFixture(t *testing.T, layout string) []dashboardInputSeries {
	t.Helper()
	var result []dashboardInputSeries
	for index, device := range []string{"edge.1", "edge-2"} {
		factor := float64(index + 1)
		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
		emitter, self, mapping := NewMetricsEmitter(provider), NewSelfMetrics(provider), mapper.New()
		ctx := mapper.EventContext{Device: device, Subscription: "network/fixture/telemetry", Output: configv1alpha1.OutputConfig{Signal: []string{"metrics"}}}
		// This optional SDK resource identity is deliberately not promoted.
		ctx.ResourceAttributes = map[string]string{"cisco.device.name": device, "service.name": "cisco-vk-telemetry"}
		var inputs []struct {
			path    []*gpb.PathElem
			value   float64
			mapping *configv1alpha1.MappingConfig
			counter bool
		}
		add := func(path []*gpb.PathElem, value float64, cfg *configv1alpha1.MappingConfig, counter bool) {
			inputs = append(inputs, struct {
				path    []*gpb.PathElem
				value   float64
				mapping *configv1alpha1.MappingConfig
				counter bool
			}{path, value, cfg, counter})
		}
		for _, app := range []struct {
			name  string
			scale float64
		}{{"demo.v1", 1}, {"auxiliary", 0.5}} {
			for leaf, base := range map[string]float64{
				"details/health-status": 2, "utilization/cpu-util/actual-application-util": 30,
				"details/resource-reservation/cpu": 100, "details/resource-reservation/vcpu": 2,
				"details/resource-reservation/memory": 256, "details/resource-reservation/disk": 512,
			} {
				add(dashboardPath("Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data", "app", app.name, leaf), base*factor*app.scale, nil, false)
			}
			for _, leaf := range []string{"used", "capacity"} {
				path := dashboardPath("Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data", "app", app.name, "storage-utils")
				path = append(path, &gpb.PathElem{Name: "storage-util", Key: map[string]string{"name": "disk"}}, &gpb.PathElem{Name: leaf})
				value := 100.0
				if leaf == "used" {
					value = 40 * factor * app.scale
				}
				add(path, value, nil, false)
			}
			for leaf, base := range map[string]float64{"rx-bytes": 600, "tx-bytes": 300} {
				path := dashboardPath("Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data", "app", app.name, "network-utils")
				path = append(path, &gpb.PathElem{Name: "network-util", Key: map[string]string{"name": "eth0"}}, &gpb.PathElem{Name: leaf})
				add(path, base*factor*app.scale, nil, true)
			}
		}
		var interfaceMapping, sensorMapping *configv1alpha1.MappingConfig
		if layout == "example-aliases" {
			interfaceMapping = dashboardExampleMapping(t, "c9300x-interfaces-counters.yaml")
			sensorMapping = dashboardExampleMapping(t, "c9300x-environmental.yaml")
		}
		for _, iface := range []struct {
			name  string
			scale float64
		}{{"GigabitEthernet1/0/1", 1}, {"Loopback0", 0.5}} {
			for leaf, base := range map[string]float64{"in-octets": 600, "out-octets": 300} {
				root, prefix := "Cisco-IOS-XE-interfaces-oper:interfaces", "statistics/"
				if layout == "openconfig" {
					root, prefix = "openconfig-interfaces:interfaces", "state/counters/"
				}
				add(dashboardPath(root, "interface", iface.name, prefix+leaf), base*factor*iface.scale, interfaceMapping, true)
			}
		}
		add(dashboardPath("Cisco-IOS-XE-memory-oper:memory-statistics", "memory-statistic", "Processor", "free-memory"), 25*factor, nil, false)
		add(dashboardPath("Cisco-IOS-XE-memory-oper:memory-statistics", "memory-statistic", "Processor", "total-memory"), 100, nil, false)
		sensor := dashboardPath("Cisco-IOS-XE-environment-oper:environment-sensors", "environment-sensor", "Inlet", "current-reading")
		sensor[1].Key["location"] = "R0"
		add(sensor, 35*factor, sensorMapping, false)
		self.AddActiveStreams(context.Background(), 1, device, ctx.Subscription)
		seriesSamples := map[string][]string{}
		// Use six actual cumulative SDK collections, not a fabricated ramp from
		// one data point. The changing device timestamps must not introduce new
		// metric dimensions; native counter values grow by one minute's traffic.
		for sample := 0; sample <= 5; sample++ {
			for _, input := range inputs {
				ctx.Mapping, ctx.Classifier = input.mapping, nil
				if input.mapping != nil {
					ctx.Classifier = classifier.OverrideClassifier(input.mapping.MetricTypeOverrides, classifier.CuratedClassifier())
				}
				value := input.value
				if input.counter {
					value *= float64(sample)
				}
				notification := &gpb.Notification{Timestamp: int64(123+sample*60) * int64(time.Second), Update: []*gpb.Update{{Path: &gpb.Path{Elem: input.path}, Val: &gpb.TypedValue{Value: &gpb.TypedValue_DoubleVal{DoubleVal: value}}}}}
				ctx.ReceiveTime = time.Unix(0, notification.Timestamp).Add(time.Millisecond)
				if got := emitter.Emit(context.Background(), mapping.Process(notification, ctx)); got != 1 {
					t.Fatalf("numeric fixture emitted %d points for %v", got, input.path)
				}
			}
			self.IncStreamReconnects(context.Background(), device, ctx.Subscription)
			self.IncInstrumentCapDrops(context.Background(), device, ctx.Subscription, "fixture")
			for _, point := range dashboardSnapshot(t, collectMetrics(t, reader)) {
				if len(seriesSamples[point.Series]) != sample {
					t.Fatalf("sample %d: metric series appeared late or duplicated: %s", sample, point.Series)
				}
				seriesSamples[point.Series] = append(seriesSamples[point.Series], point.Values)
			}
		}
		for series, values := range seriesSamples {
			if len(values) != 6 {
				t.Fatalf("metric series disappeared between collections: %s", series)
			}
			result = append(result, dashboardInputSeries{Series: series, Values: strings.Join(values, " ")})
		}
	}
	return result
}

func dashboardSnapshot(t *testing.T, rm metricdata.ResourceMetrics) []dashboardInputSeries {
	t.Helper()
	var result []dashboardInputSeries
	for _, scope := range rm.ScopeMetrics {
		for _, metric := range scope.Metrics {
			switch data := metric.Data.(type) {
			case metricdata.Gauge[float64]:
				for _, point := range data.DataPoints {
					result = append(result, dashboardSeries(t, metric.Name, point.Attributes, point.Value, false))
				}
			case metricdata.Sum[float64]:
				for _, point := range data.DataPoints {
					result = append(result, dashboardSeries(t, metric.Name, point.Attributes, point.Value, data.IsMonotonic))
				}
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					result = append(result, dashboardSeries(t, metric.Name, point.Attributes, float64(point.Value), data.IsMonotonic))
				}
			default:
				t.Fatalf("unexpected fixture aggregation %T", metric.Data)
			}
		}
	}
	return result
}

func dashboardExampleMapping(t *testing.T, name string) *configv1alpha1.MappingConfig {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dashboardRepoRoot, "examples/iosxetelemetry", name))
	if err != nil {
		t.Fatal(err)
	}
	var telemetry configv1alpha1.IOSXETelemetry
	if err := yaml.Unmarshal(data, &telemetry); err != nil {
		t.Fatal(err)
	}
	if telemetry.Spec.Mapping == nil {
		t.Fatal("example must specify its mapping")
	}
	return telemetry.Spec.Mapping
}

func dashboardPath(root, list, name, leaf string) []*gpb.PathElem {
	path := []*gpb.PathElem{{Name: root}, {Name: list, Key: map[string]string{"name": name}}}
	for _, part := range strings.Split(leaf, "/") {
		path = append(path, &gpb.PathElem{Name: part})
	}
	return path
}

var dashboardPrometheusName = regexp.MustCompile(`[^a-zA-Z0-9_]`)

func dashboardSeries(t *testing.T, name string, attrs attribute.Set, value float64, counter bool) dashboardInputSeries {
	t.Helper()
	name = dashboardPrometheusName.ReplaceAllString(name, "_")
	if counter && !strings.HasSuffix(name, "_total") {
		name += "_total"
	}
	var labels []string
	for _, kv := range attrs.ToSlice() {
		key := dashboardPrometheusName.ReplaceAllString(string(kv.Key), "_")
		if key == "cisco_device_name" || key == "service_name" {
			t.Fatalf("fixture unexpectedly depends on forbidden datapoint attribute %s", key)
		}
		labels = append(labels, key+"="+strconv.Quote(kv.Value.AsString()))
	}
	if attrString(attrs, "device") == "" {
		t.Fatalf("metric %s lost its device datapoint label", name)
	}
	sort.Strings(labels)
	return dashboardInputSeries{Series: name + "{" + strings.Join(labels, ",") + "}", Values: strconv.FormatFloat(value, 'g', -1, 64)}
}
