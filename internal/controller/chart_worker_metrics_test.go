// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
)

// No Operator dependency is required to exercise the chart/runtime discovery
// contract. Decode the fields used here, then apply Kubernetes label selectors
// and the emitted keep/replacement rules to actual worker template metadata.
type workerPodMonitor struct {
	metav1.ObjectMeta `json:"metadata"`
	Spec              struct {
		ScrapeClass       string               `json:"scrapeClass"`
		Selector          metav1.LabelSelector `json:"selector"`
		NamespaceSelector struct {
			Any        bool     `json:"any"`
			MatchNames []string `json:"matchNames"`
		} `json:"namespaceSelector"`
		Endpoints []workerMonitorEndpoint `json:"podMetricsEndpoints"`
	} `json:"spec"`
}

type workerMonitorEndpoint struct {
	Port, Path, Scheme, Interval, ScrapeTimeout string
	FollowRedirects, FilterRunning, HonorLabels bool
	Authorization                               map[string]any
	TLSConfig                                   struct {
		ServerName         string
		InsecureSkipVerify bool
		CA                 struct{ Secret corev1.SecretKeySelector }
	}
	Relabelings []struct {
		Action, Regex, TargetLabel, Replacement string
		SourceLabels                            []string
	}
}

func workerMetricsValues() map[string]any {
	return map[string]any{"workerMetrics": map[string]any{"podMonitor": map[string]any{
		"enabled": true, "scrapeClass": "cvk-workers",
		"tls": map[string]any{"serverName": "workers.example.internal", "caSecret": map[string]any{"name": "worker-serving-ca", "key": "ca.crt"}},
	}}}
}

func setWorkerMetricValue(t *testing.T, values map[string]any, value any, fields ...string) {
	t.Helper()
	if err := unstructured.SetNestedField(values, value, append([]string{"workerMetrics", "podMonitor"}, fields...)...); err != nil {
		t.Fatal(err)
	}
}

func renderWorkerMetricsChart(t *testing.T, namespace string, values map[string]any) ([]map[string]any, []byte, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required for worker discovery chart regression")
	}
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "values.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("helm", "template", "cvk", "../../charts/cisco-virtual-kubelet", "--namespace", namespace, "--kube-version", "1.35.0", "-f", path).CombinedOutput()
	if err != nil {
		return nil, output, err
	}
	var objects []map[string]any
	decoder := yamlutil.NewYAMLOrJSONDecoder(bytes.NewReader(output), 4096)
	for {
		var obj map[string]any
		if err := decoder.Decode(&obj); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if len(obj) > 0 {
			objects = append(objects, obj)
		}
	}
	return objects, output, nil
}

func workerMonitors(t *testing.T, objects []map[string]any) map[string]workerPodMonitor {
	t.Helper()
	out := map[string]workerPodMonitor{}
	for _, obj := range objects {
		if obj["kind"] != "PodMonitor" {
			continue
		}
		var monitor workerPodMonitor
		raw, _ := json.Marshal(obj)
		if err := json.Unmarshal(raw, &monitor); err != nil {
			t.Fatal(err)
		}
		if len(monitor.Spec.Endpoints) != 1 {
			t.Fatalf("monitor %s endpoints=%d, want one", monitor.Name, len(monitor.Spec.Endpoints))
		}
		out[monitor.Spec.Endpoints[0].Port] = monitor
	}
	return out
}

func TestChartWorkerMetricsDefaultsAndManagerFence(t *testing.T) {
	for _, namespace := range []string{"cvk-system", "other-installation"} {
		objects, output, err := renderWorkerMetricsChart(t, namespace, map[string]any{})
		if err != nil {
			t.Fatalf("helm: %v\n%s", err, output)
		}
		if len(workerMonitors(t, objects)) != 0 || bytes.Contains(output, []byte("kind: ServiceAccount\nmetadata:\n  name: cvk-worker-scraper")) {
			t.Fatal("default chart must not install worker discovery or a scraper identity")
		}
		manager, roles := decodeWorkerEndpointChart(t, output)
		for name, want := range map[string]string{envMetricsManagerNamespace: namespace, envMetricsManagerName: "cvk-cisco-virtual-kubelet"} {
			got, found := findEnvVar(manager.Spec.Template.Spec.Containers[0].Env, name)
			if !found || got.Value != want || got.ValueFrom != nil {
				t.Fatalf("manager discovery fence %s=%+v, want %q", name, got, want)
			}
		}
		for name := range roles {
			if strings.HasSuffix(name, "-worker-metrics-reader") {
				t.Fatal("default chart must not grant worker scrape permissions")
			}
		}
	}
}

func TestChartWorkerMetricsDiscoveryMatchesRuntime(t *testing.T) {
	values := workerMetricsValues()
	setWorkerMetricValue(t, values, []any{"devices", "controllers"}, "namespaces")
	setWorkerMetricValue(t, values, true, "kubeletResources", "enabled")
	setWorkerMetricValue(t, values, []any{"edge.node"}, "kubeletResources", "nodeNames")
	objects, output, err := renderWorkerMetricsChart(t, "cvk-system", values)
	if err != nil {
		t.Fatalf("helm: %v\n%s", err, output)
	}
	monitors := workerMonitors(t, objects)
	if len(monitors) != 2 {
		t.Fatalf("monitors=%d, want process and resource monitors", len(monitors))
	}
	for _, monitor := range monitors {
		endpoint := monitor.Spec.Endpoints[0]
		if monitor.Spec.ScrapeClass != "cvk-workers" || monitor.Spec.NamespaceSelector.Any ||
			!reflect.DeepEqual(monitor.Spec.NamespaceSelector.MatchNames, []string{"devices", "controllers"}) {
			t.Fatalf("unexpected class or namespace fence: %+v", monitor.Spec)
		}
		if endpoint.Scheme != "https" || endpoint.FollowRedirects || endpoint.HonorLabels || !endpoint.FilterRunning || endpoint.Authorization != nil ||
			endpoint.TLSConfig.ServerName != "workers.example.internal" || endpoint.TLSConfig.InsecureSkipVerify ||
			endpoint.TLSConfig.CA.Secret.Name != "worker-serving-ca" || endpoint.TLSConfig.CA.Secret.Key != "ca.crt" {
			t.Fatalf("unsafe endpoint configuration: %+v", endpoint)
		}
		wantPath := map[string]string{"metrics": "/metrics", "kubelet": "/metrics/resource"}[endpoint.Port]
		if endpoint.Path != wantPath || endpoint.Interval != "30s" || endpoint.ScrapeTimeout != "10s" {
			t.Fatalf("unexpected scrape endpoint: %+v", endpoint)
		}
	}
	t.Setenv(envMetricsManagerNamespace, "cvk-system")
	t.Setenv(envMetricsManagerName, "cvk-cisco-virtual-kubelet")
	for _, tc := range []struct {
		name, mode             string
		driver                 ciskov1.DeviceDriver
		aggregator, controller bool
		mutate                 func(*corev1.Pod)
		process, resources     bool
	}{
		{name: "combined-iosxe", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverXE, process: true, resources: true},
		{name: "combined-nxos", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverNXOS, process: true, resources: true},
		{name: "app-hosting", mode: managedprotocol.WorkerModeAppHosting, driver: ciskov1.DeviceDriverXE, resources: true},
		{name: "network-management", mode: managedprotocol.WorkerModeNetworkManagement, driver: ciskov1.DeviceDriverXE, process: true},
		{name: "access-point", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverAP, resources: true},
		{name: "fake-driver", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverFAKE, resources: true},
		{name: "xr-placeholder", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverXR},
		{name: "openconfig-placeholder", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverOPENCONFIG},
		{name: "aggregator", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverXE, aggregator: true, resources: true},
		{name: "controller-adapter", controller: true, process: true},
		{name: "namespace-fence", controller: true, mutate: func(p *corev1.Pod) { p.Namespace = "unselected" }},
		{name: "manager-name-fence", controller: true, mutate: func(p *corev1.Pod) { p.Labels[metricsManagerName] = "other-manager" }},
		{name: "manager-namespace-fence", controller: true, mutate: func(p *corev1.Pod) { p.Labels[metricsManagerNamespace] = "other-installation" }},
		{name: "unmarked-pod", controller: true, mutate: func(p *corev1.Pod) { delete(p.Labels, metricsWorkerLabel) }},
		{name: "pending", controller: true, mutate: func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending }},
		{name: "completed", controller: true, mutate: func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }},
		{name: "unready-running", controller: true, process: true, mutate: func(p *corev1.Pod) {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
		}},
		{name: "sidecar-port", controller: true, mutate: func(p *corev1.Pod) { p.Spec.Containers[0].Name = "unrelated-sidecar" }},
		{name: "missing-port", controller: true, mutate: func(p *corev1.Pod) { p.Spec.Containers[0].Ports = nil }},
		{name: "node-name-literal", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverXE, process: true, mutate: func(p *corev1.Pod) { p.Annotations[metricsVirtualNodeName] = "edgeXnode" }},
		{name: "missing-node-identity", mode: managedprotocol.WorkerModeCombined, driver: ciskov1.DeviceDriverXE, process: true, mutate: func(p *corev1.Pod) { delete(p.Annotations, metricsVirtualNodeName) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "cisco-vk"}}}}
			namespace := "devices"
			if tc.controller {
				namespace = "controllers"
				template.Spec.Containers[0].Name = "controller-worker"
				err = configureControllerMetricsDiscovery(&template, &ciskov1.NetworkController{ObjectMeta: metav1.ObjectMeta{Name: "controller-01", Namespace: namespace, UID: "controller-uid"}})
			} else {
				err = configureDeviceMetricsDiscovery(&template, &ciskov1.CiscoDevice{ObjectMeta: metav1.ObjectMeta{Name: "edge-01", Namespace: namespace, UID: "device-uid"}, Spec: ciskov1.DeviceSpec{Driver: tc.driver}}, tc.mode, "edge.node", tc.aggregator)
			}
			if err != nil {
				t.Fatal(err)
			}
			pod := corev1.Pod{ObjectMeta: template.ObjectMeta, Spec: template.Spec, Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "2001:db8::1"}}
			pod.Name, pod.Namespace = "worker", namespace
			if tc.mutate != nil {
				tc.mutate(&pod)
			}
			for port, want := range map[string]bool{"metrics": tc.process, "kubelet": tc.resources} {
				targets := selectedWorkerMetricTargets(t, monitors[port], &pod)
				if (len(targets) > 0) != want || len(targets) > 1 {
					t.Fatalf("%s selected %d targets, want selected=%t", port, len(targets), want)
				}
				for _, target := range targets {
					wantPort := map[string]string{"metrics": "8080", "kubelet": "10250"}[port]
					if target["__address__"] != "[2001:db8::1]:"+wantPort {
						t.Fatalf("discovered IPv6 address was rewritten: %+v", target)
					}
					if tc.controller {
						if target["cvk_controller_uid"] != "controller-uid" || target["cvk_device_uid"] != "" {
							t.Fatalf("controller identity became device identity: %+v", target)
						}
					} else if target["cvk_device_uid"] != "device-uid" || target["cvk_device_namespace"] != namespace {
						t.Fatalf("device identity absent: %+v", target)
					}
				}
			}
		})
	}
}

// Evaluate the chart's intentionally small relabel vocabulary with Prometheus'
// full-string regex matching. Unexpected rewrites/actions fail the test, so an
// expansion of credential-bearing target selection requires an explicit review.
func selectedWorkerMetricTargets(t *testing.T, monitor workerPodMonitor, pod *corev1.Pod) []map[string]string {
	t.Helper()
	selector, err := metav1.LabelSelectorAsSelector(&monitor.Spec.Selector)
	if err != nil {
		t.Fatal(err)
	}
	inNamespace := false
	for _, namespace := range monitor.Spec.NamespaceSelector.MatchNames {
		inNamespace = inNamespace || namespace == pod.Namespace
	}
	if !inNamespace || !selector.Matches(labels.Set(pod.Labels)) {
		return nil
	}
	endpoint := monitor.Spec.Endpoints[0]
	var targets []map[string]string
	for _, container := range pod.Spec.Containers {
		for _, port := range container.Ports {
			if port.Name != endpoint.Port {
				continue
			}
			meta := map[string]string{"__meta_kubernetes_pod_phase": string(pod.Status.Phase), "__meta_kubernetes_pod_container_name": container.Name,
				"__address__": net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(int(port.ContainerPort)))}
			for prefix, attrs := range map[string]map[string]string{"label": pod.Labels, "annotation": pod.Annotations} {
				for key, value := range attrs {
					meta["__meta_kubernetes_pod_"+prefix+"_"+strings.NewReplacer(".", "_", "/", "_", "-", "_").Replace(key)] = value
				}
			}
			keep := true
			for _, rule := range endpoint.Relabelings {
				source := make([]string, len(rule.SourceLabels))
				for i, label := range rule.SourceLabels {
					source[i] = meta[label]
				}
				value := strings.Join(source, ";")
				switch rule.Action {
				case "keep":
					pattern := regexp.MustCompile("^(?:" + rule.Regex + ")$")
					keep = keep && pattern.MatchString(value)
				case "":
					if !strings.HasPrefix(rule.TargetLabel, "cvk_") || rule.Regex != "" || rule.Replacement != "" || len(rule.SourceLabels) != 1 {
						t.Fatalf("unexpected target relabel rule: %+v", rule)
					}
					meta[rule.TargetLabel] = value
				default:
					t.Fatalf("unexpected relabel action: %+v", rule)
				}
			}
			if keep {
				targets = append(targets, meta)
			}
		}
	}
	return targets
}

func TestChartWorkerMetricsReaderPermissions(t *testing.T) {
	names := map[string]bool{}
	for _, tc := range []struct {
		name, namespace       string
		process, kubelet, all bool
	}{
		{name: "process-only", namespace: "cvk-system", process: true},
		{name: "named-nodes", namespace: "cvk-system", process: true, kubelet: true},
		{name: "explicit-fleet", namespace: "cvk-system", kubelet: true, all: true},
		{name: "other-release-namespace", namespace: "other-installation", process: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := workerMetricsValues()
			setWorkerMetricValue(t, values, tc.process, "process", "enabled")
			setWorkerMetricValue(t, values, tc.kubelet, "kubeletResources", "enabled")
			setWorkerMetricValue(t, values, tc.all, "kubeletResources", "allNodesMetrics")
			if tc.kubelet && !tc.all {
				setWorkerMetricValue(t, values, []any{"edge.node", "edge-two"}, "kubeletResources", "nodeNames")
			}
			setWorkerMetricValue(t, values, true, "readerRBAC", "create")
			setWorkerMetricValue(t, values, "cvk-reader", "readerRBAC", "serviceAccount", "name")
			setWorkerMetricValue(t, values, "monitoring", "readerRBAC", "serviceAccount", "namespace")
			objects, output, err := renderWorkerMetricsChart(t, tc.namespace, values)
			if err != nil {
				t.Fatalf("helm: %v\n%s", err, output)
			}
			var role rbacv1.ClusterRole
			var binding rbacv1.ClusterRoleBinding
			for _, obj := range objects {
				meta, _, _ := unstructured.NestedString(obj, "metadata", "name")
				if !strings.HasSuffix(meta, "-worker-metrics-reader") {
					continue
				}
				raw, _ := json.Marshal(obj)
				switch obj["kind"] {
				case "ClusterRole":
					if err := json.Unmarshal(raw, &role); err != nil {
						t.Fatal(err)
					}
				case "ClusterRoleBinding":
					if err := json.Unmarshal(raw, &binding); err != nil {
						t.Fatal(err)
					}
				}
			}
			var want []rbacv1.PolicyRule
			if tc.process {
				want = append(want, rbacv1.PolicyRule{NonResourceURLs: []string{"/metrics"}, Verbs: []string{"get"}})
			}
			if tc.kubelet {
				rule := rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes/metrics"}, Verbs: []string{"get"}}
				if !tc.all {
					rule.ResourceNames = []string{"edge.node", "edge-two"}
				}
				want = append(want, rule)
			}
			if !reflect.DeepEqual(role.Rules, want) {
				t.Fatalf("reader rules=%+v, want exact permissions %+v", role.Rules, want)
			}
			if binding.RoleRef.Name != role.Name || binding.RoleRef.Kind != "ClusterRole" ||
				!reflect.DeepEqual(binding.Subjects, []rbacv1.Subject{{Kind: "ServiceAccount", Name: "cvk-reader", Namespace: "monitoring"}}) {
				t.Fatalf("unexpected reader binding: %+v", binding)
			}
			if tc.name == "process-only" {
				names[role.Name] = true
			}
			if tc.name == "other-release-namespace" && names[role.Name] {
				t.Fatalf("reader role name collides across release namespaces: %s", role.Name)
			}
			for _, monitor := range workerMonitors(t, objects) {
				if !reflect.DeepEqual(monitor.Spec.NamespaceSelector.MatchNames, []string{tc.namespace}) {
					t.Fatal("empty namespace list must select only release namespace")
				}
			}
		})
	}
}

func TestChartWorkerMetricsRejectsUnsafeSettings(t *testing.T) {
	for _, tc := range []struct {
		path  string
		value any
	}{
		{"scrapeClass", ""}, {"tls.serverName", ""}, {"tls.caSecret.name", ""},
		{"tls.insecureSkipVerify", true}, {"authorization.credentialsFile", "/token"},
		{"namespaces", []any{"*"}}, {"namespaces", []any{"devices", "devices"}},
		{"namespaceSelector.any", true}, {"process.enabled", false},
		{"kubeletResources.enabled", true}, {"kubeletResources.nodeNames", []any{"edge.*"}},
		{"readerRBAC.create", true}, {"interval", "0s"}, {"scrapeTimeout", "-1s"},
		{"relabelings", []any{}},
	} {
		t.Run(tc.path+fmt.Sprint(tc.value), func(t *testing.T) {
			values := workerMetricsValues()
			setWorkerMetricValue(t, values, tc.value, strings.Split(tc.path, ".")...)
			if _, output, err := renderWorkerMetricsChart(t, "cvk-system", values); err == nil {
				t.Fatalf("unsafe setting rendered successfully: %s", output)
			}
		})
	}
	t.Run("all-and-named-nodes", func(t *testing.T) {
		values := workerMetricsValues()
		setWorkerMetricValue(t, values, true, "kubeletResources", "enabled")
		setWorkerMetricValue(t, values, true, "kubeletResources", "allNodesMetrics")
		setWorkerMetricValue(t, values, []any{"edge-01"}, "kubeletResources", "nodeNames")
		if _, output, err := renderWorkerMetricsChart(t, "cvk-system", values); err == nil {
			t.Fatalf("ambiguous node scope rendered successfully: %s", output)
		}
	})
}
