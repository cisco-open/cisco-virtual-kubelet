// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
)

func renderObservabilityChart(t *testing.T, values string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required for rendered observability regression")
	}
	file := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(file, []byte(values), 0600); err != nil {
		t.Fatal(err)
	}
	return exec.Command("helm", "template", "cvk", "../../charts/cisco-virtual-kubelet", "--namespace", "observability-test", "-f", file).CombinedOutput()
}

type observabilityChart struct {
	manager          appsv1.Deployment
	collector        appsv1.Deployment
	collectorService corev1.Service
	metrics          corev1.Service
	policy           networkingv1.NetworkPolicy
	monitor          struct {
		Spec struct {
			Endpoints []struct{ Port string }
		}
	}
}

func decodeObservabilityChart(t *testing.T, raw []byte) observabilityChart {
	t.Helper()
	var result observabilityChart
	decoder := yamlutil.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		var object map[string]any
		if err := decoder.Decode(&object); err == io.EOF {
			return result
		} else if err != nil {
			t.Fatalf("decode rendered chart: %v", err)
		}
		if object == nil {
			continue
		}
		data, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		var target any
		switch object["kind"] {
		case "Deployment":
			metadata := object["metadata"].(map[string]any)
			if metadata["name"] == "cvk-collector" {
				target = &result.collector
			} else {
				target = &result.manager
			}
		case "Service":
			metadata := object["metadata"].(map[string]any)
			if strings.HasSuffix(metadata["name"].(string), "-controller-metrics") {
				target = &result.metrics
			} else if metadata["labels"].(map[string]any)["app.kubernetes.io/component"] == "otel-collector" {
				target = &result.collectorService
			}
		case "ServiceMonitor":
			target = &result.monitor
		case "NetworkPolicy":
			target = &result.policy
		}
		if target != nil {
			if err := json.Unmarshal(data, target); err != nil {
				t.Fatalf("decode %v: %v", object["kind"], err)
			}
		}
	}
}

func TestChartObservabilityMetricsPorts(t *testing.T) {
	for _, tc := range []struct {
		name, bind string
		port       int32
	}{
		{"default", ":8080", 8080},
		{"custom", ":9090", 9090},
		{"ipv4", "0.0.0.0:9191", 9191},
		{"ipv6", "[::]:9155", 9155},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := renderObservabilityChart(t, "controller:\n  metricsBindAddress: "+strconv.Quote(tc.bind)+"\nserviceMonitor:\n  enabled: true\nnetworkPolicy:\n  enabled: true\n  scraperCIDRs: [10.244.0.0/16]\n")
			if err != nil {
				t.Fatalf("helm: %v\n%s", err, raw)
			}
			chart := decodeObservabilityChart(t, raw)
			manager := chart.manager.Spec.Template.Spec.Containers[0]
			foundPort, foundArg := false, false
			for _, port := range manager.Ports {
				if port.Name == "metrics" {
					foundPort = port.ContainerPort == tc.port && port.Protocol == corev1.ProtocolTCP
				}
			}
			for _, arg := range append(manager.Command, manager.Args...) {
				foundArg = foundArg || arg == "--metrics-bind-address="+tc.bind
			}
			if !foundPort || !foundArg {
				t.Fatalf("listener and named Pod port disagree: %#v", manager)
			}
			ports := chart.metrics.Spec.Ports
			if len(ports) != 1 || ports[0].Name != "metrics" || ports[0].Port != tc.port || ports[0].TargetPort != intstr.FromString("metrics") {
				t.Fatalf("metrics Service must target the named Pod port: %#v", ports)
			}
			if !reflect.DeepEqual(chart.metrics.Spec.Selector, chart.manager.Spec.Selector.MatchLabels) {
				t.Fatal("metrics Service does not select manager Pods")
			}
			if len(chart.monitor.Spec.Endpoints) != 1 || chart.monitor.Spec.Endpoints[0].Port != ports[0].Name {
				t.Fatal("ServiceMonitor endpoint must reference Service port name")
			}
			foundScraper := false
			for _, rule := range chart.policy.Spec.Ingress {
				if len(rule.From) == 1 && rule.From[0].IPBlock != nil && rule.From[0].IPBlock.CIDR == "10.244.0.0/16" {
					foundScraper = len(rule.Ports) == 1 && rule.Ports[0].Port != nil && *rule.Ports[0].Port == intstr.FromInt32(tc.port)
				}
			}
			if !foundScraper {
				t.Fatal("scraper ingress does not match configured metrics port")
			}
		})
	}
	for _, values := range []string{"", "controller:\n  metricsBindAddress: '0'\n", "controller:\n  metricsBindAddress: '127.0.0.1:8080'\n"} {
		raw, err := renderObservabilityChart(t, values)
		if err != nil {
			t.Fatalf("standalone metrics setting: %v\n%s", err, raw)
		}
		chart := decodeObservabilityChart(t, raw)
		if chart.metrics.Name != "" || len(chart.monitor.Spec.Endpoints) != 0 || chart.policy.Name != "" {
			t.Fatal("disabled optional monitoring created resources")
		}
		if strings.Contains(values, "'0'") {
			for _, port := range chart.manager.Spec.Template.Spec.Containers[0].Ports {
				if port.Name == "metrics" {
					t.Fatal("disabled listener still advertises a metrics port")
				}
			}
		}
	}
}

func TestChartObservabilityOtlpEgress(t *testing.T) {
	for _, tc := range []struct {
		name, values, endpoint, insecure string
		peers                            int
		bundled                          bool
	}{
		{"policy-only", "networkPolicy:\n  enabled: true\n", "", "false", 0, false},
		{"bundled-without-egress", "collector:\n  enabled: true\nnetworkPolicy:\n  enabled: true\n", "cvk-collector.observability-test.svc:4317", "true", 0, true},
		{"bundled", "fullnameOverride: manager-custom\ncollector:\n  enabled: true\nnetworkPolicy:\n  enabled: true\n  otlpEgress:\n    enabled: true\n", "cvk-collector.observability-test.svc:4317", "true", 1, true},
		{"external-overrides-bundled", "collector:\n  enabled: true\ntelemetry:\n  otlp:\n    endpoint: https://otel.observability:4317\n    insecure: false\nnetworkPolicy:\n  enabled: true\n  otlpEgress:\n    enabled: true\n    peers:\n      - namespaceSelector:\n          matchLabels: {kubernetes.io/metadata.name: observability}\n        podSelector:\n          matchLabels: {app: otel}\n    ports: [4317]\n", "https://otel.observability:4317", "false", 1, false},
		{"external-cidr-ipv6", "telemetry:\n  otlp:\n    endpoint: https://[2001:db8::1]:443\nnetworkPolicy:\n  enabled: true\n  otlpEgress:\n    enabled: true\n    peers:\n      - ipBlock: {cidr: '2001:db8::/64'}\n    ports: [443]\n", "https://[2001:db8::1]:443", "false", 1, false},
		{"same-namespace", "telemetry:\n  otlp:\n    endpoint: otel:4317\n    insecure: true\nnetworkPolicy:\n  enabled: true\n  otlpEgress:\n    enabled: true\n    peers:\n      - podSelector:\n          matchLabels: {app: otel}\n    ports: [4317]\n", "otel:4317", "true", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := renderObservabilityChart(t, tc.values)
			if err != nil {
				t.Fatalf("helm: %v\n%s", err, raw)
			}
			chart := decodeObservabilityChart(t, raw)
			if chart.policy.Spec.PodSelector.MatchLabels["app.kubernetes.io/component"] != "controller" {
				t.Fatal("policy must select only manager Pods")
			}
			env := map[string]string{}
			for _, item := range chart.manager.Spec.Template.Spec.Containers[0].Env {
				env[item.Name] = item.Value
			}
			if env["OTEL_EXPORTER_OTLP_ENDPOINT"] != tc.endpoint || env["OTEL_EXPORTER_OTLP_INSECURE"] != tc.insecure {
				t.Fatalf("wrong effective endpoint/TLS: %s %s", env["OTEL_EXPORTER_OTLP_ENDPOINT"], env["OTEL_EXPORTER_OTLP_INSECURE"])
			}
			if tc.bundled {
				service := chart.collectorService
				ports := service.Spec.Ports
				if service.Name == "" || service.Namespace != "observability-test" || len(ports) != 1 || ports[0].Port != 4317 || ports[0].TargetPort != intstr.FromString("otlp-grpc") || ports[0].Protocol != corev1.ProtocolTCP {
					t.Fatalf("missing bundled collector Service or unexpected namespace/port: %#v", service)
				}
				wantEndpoint := service.Name + "." + service.Namespace + ".svc:" + strconv.Itoa(int(ports[0].Port))
				if env["OTEL_EXPORTER_OTLP_ENDPOINT"] != wantEndpoint || !reflect.DeepEqual(service.Spec.Selector, chart.collector.Spec.Template.Labels) {
					t.Fatal("bundled endpoint must resolve the collector Service from workers in other namespaces")
				}
			}
			wantRules := 2 + tc.peers // existing API and DNS allowances
			if len(chart.policy.Spec.Egress) != wantRules {
				t.Fatalf("got %d egress rules, want %d", len(chart.policy.Spec.Egress), wantRules)
			}
			if tc.peers == 0 {
				return
			}
			rule := chart.policy.Spec.Egress[2]
			if len(rule.To) != 1 || len(rule.Ports) != 1 || rule.Ports[0].Port == nil || rule.Ports[0].Port.Type != intstr.Int || rule.Ports[0].Protocol == nil || *rule.Ports[0].Protocol != corev1.ProtocolTCP {
				t.Fatalf("OTLP allowance must be one bounded peer and numeric TCP port: %#v", rule)
			}
			if tc.bundled {
				if rule.To[0].NamespaceSelector != nil || rule.To[0].PodSelector == nil || !reflect.DeepEqual(rule.To[0].PodSelector.MatchLabels, chart.collector.Spec.Selector.MatchLabels) || rule.Ports[0].Port.IntVal != 4317 {
					t.Fatalf("bundled allowance does not exactly select its collector: %#v", rule)
				}
			} else if tc.name == "external-overrides-bundled" {
				peer := rule.To[0]
				if peer.NamespaceSelector == nil || peer.PodSelector == nil || peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "observability" || peer.PodSelector.MatchLabels["app"] != "otel" {
					t.Fatal("external namespace and Pod constraints must be ANDed in one peer")
				}
			} else if tc.name == "external-cidr-ipv6" {
				if rule.To[0].IPBlock == nil || rule.To[0].IPBlock.CIDR != "2001:db8::/64" || rule.Ports[0].Port.IntVal != 443 {
					t.Fatal("external CIDR/port was not preserved")
				}
			} else if rule.To[0].PodSelector == nil || rule.To[0].NamespaceSelector != nil {
				t.Fatal("same-namespace peer widened its scope")
			}
		})
	}
}

func TestChartObservabilityInvalidValues(t *testing.T) {
	base := "telemetry:\n  otlp:\n    endpoint: otel:4317\nnetworkPolicy:\n  enabled: true\n  otlpEgress:\n    enabled: true\n"
	for name, values := range map[string]string{
		"disabled-monitor":   "controller:\n  metricsBindAddress: '0'\nserviceMonitor:\n  enabled: true\n",
		"disabled-scrape":    "controller:\n  metricsBindAddress: '0'\nnetworkPolicy:\n  enabled: true\n  scraperCIDRs: [10.0.0.0/8]\n",
		"missing-port":       "controller:\n  metricsBindAddress: localhost\n",
		"zero-port":          "controller:\n  metricsBindAddress: ':0'\n",
		"oversized-port":     "controller:\n  metricsBindAddress: ':65536'\n",
		"loopback-monitor":   "controller:\n  metricsBindAddress: '[::1]:8080'\nserviceMonitor:\n  enabled: true\n",
		"policy-disabled":    "collector:\n  enabled: true\nnetworkPolicy:\n  otlpEgress:\n    enabled: true\n",
		"missing-endpoint":   "networkPolicy:\n  enabled: true\n  otlpEgress:\n    enabled: true\n",
		"missing-peers":      base + "    ports: [4317]\n",
		"empty-peer":         base + "    peers: [{}]\n    ports: [4317]\n",
		"empty-selector":     base + "    peers: [{podSelector: {matchLabels: {}}}]\n    ports: [4317]\n",
		"namespace-only":     base + "    peers: [{namespaceSelector: {matchLabels: {team: telemetry}}}]\n    ports: [4317]\n",
		"split-or-selectors": base + "    peers: [{namespaceSelector: {matchLabels: {team: telemetry}}}, {podSelector: {matchLabels: {app: otel}}}]\n    ports: [4317]\n",
		"unbounded-ipv4":     base + "    peers: [{ipBlock: {cidr: 0.0.0.0/0}}]\n    ports: [4317]\n",
		"unbounded-ipv6":     base + "    peers: [{ipBlock: {cidr: '::/0'}}]\n    ports: [4317]\n",
		"malformed-cidr":     base + "    peers: [{ipBlock: {cidr: '999.1.1.1/24'}}]\n    ports: [4317]\n",
		"mixed-peer":         base + "    peers: [{ipBlock: {cidr: 192.0.2.0/24}, podSelector: {matchLabels: {app: otel}}}]\n    ports: [4317]\n",
		"named-port":         base + "    peers: [{ipBlock: {cidr: 192.0.2.0/24}}]\n    ports: [otlp-grpc]\n",
		"zero-egress-port":   base + "    peers: [{ipBlock: {cidr: 192.0.2.0/24}}]\n    ports: [0]\n",
		"wrong-port":         base + "    peers: [{ipBlock: {cidr: 192.0.2.0/24}}]\n    ports: [4318]\n",
		"ambiguous-bundled":  "collector:\n  enabled: true\nnetworkPolicy:\n  enabled: true\n  otlpEgress:\n    enabled: true\n    ports: [4317]\n",
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := renderObservabilityChart(t, values)
			if err == nil {
				t.Fatalf("invalid configuration rendered successfully:\n%s", raw)
			}
			if !bytes.Contains(raw, []byte("Error")) {
				t.Fatalf("expected a Helm configuration error, got %v: %s", err, raw)
			}
		})
	}
}
