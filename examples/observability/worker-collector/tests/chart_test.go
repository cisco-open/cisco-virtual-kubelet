// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workercollector_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

type rendered struct {
	config         map[string]any
	configText     string
	deployment     appsv1.Deployment
	account        corev1.ServiceAccount
	roles          []rbacv1.Role
	bindings       []rbacv1.RoleBinding
	clusterRole    rbacv1.ClusterRole
	clusterBinding rbacv1.ClusterRoleBinding
}

func helm(t *testing.T, namespace string, useExample bool, args ...string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required for the reference chart contract tests")
	}
	chart, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"template", "cvk-scraper", chart, "--namespace", namespace}
	if useExample {
		base = append(base, "-f", filepath.Join(chart, "values.example.yaml"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "helm", append(base, args...)...).CombinedOutput()
}

func render(t *testing.T, namespace string, args ...string) rendered {
	t.Helper()
	raw, err := helm(t, namespace, true, args...)
	if err != nil {
		t.Fatalf("helm: %v\n%s", err, raw)
	}
	var result rendered
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		var document json.RawMessage
		if err := decoder.Decode(&document); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		var kind struct{ Kind string }
		if err := json.Unmarshal(document, &kind); err != nil {
			t.Fatal(err)
		}
		switch kind.Kind {
		case "ConfigMap":
			var cm corev1.ConfigMap
			mustJSON(t, document, &cm)
			result.configText = cm.Data["collector.yaml"]
			if err := yaml.Unmarshal([]byte(result.configText), &result.config); err != nil {
				t.Fatal(err)
			}
		case "Deployment":
			mustJSON(t, document, &result.deployment)
		case "ServiceAccount":
			mustJSON(t, document, &result.account)
		case "Role":
			var role rbacv1.Role
			mustJSON(t, document, &role)
			result.roles = append(result.roles, role)
		case "RoleBinding":
			var binding rbacv1.RoleBinding
			mustJSON(t, document, &binding)
			result.bindings = append(result.bindings, binding)
		case "ClusterRole":
			mustJSON(t, document, &result.clusterRole)
		case "ClusterRoleBinding":
			mustJSON(t, document, &result.clusterBinding)
		default:
			t.Fatalf("unexpected chart object %q", kind.Kind)
		}
	}
	if result.config == nil || result.deployment.Name == "" {
		t.Fatal("missing collector deployment/config")
	}
	return result
}

func mustJSON(t *testing.T, raw []byte, value any) {
	t.Helper()
	if err := json.Unmarshal(raw, value); err != nil {
		t.Fatal(err)
	}
}

func object(value any) map[string]any { return value.(map[string]any) }
func list(value any) []any            { return value.([]any) }

func jobs(r rendered) []any {
	return list(prometheusConfig(r)["scrape_configs"])
}

func prometheusConfig(r rendered) map[string]any {
	return object(object(object(r.config["receivers"])["prometheus/cvk_workers"])["config"])
}

func TestReferenceRequiresExplicitScopesAndTrust(t *testing.T) {
	if out, err := helm(t, "monitoring", false); err == nil {
		t.Fatalf("empty defaults unexpectedly rendered: %s", out)
	}
	for name, args := range map[string][]string{
		"empty namespaces":         {"--set-json", "discovery.namespaces=[]"},
		"duplicate namespaces":     {"--set-json", `discovery.namespaces=["workers","workers"]`},
		"missing manager fence":    {"--set-string", "discovery.managerName="},
		"missing serving trust":    {"--set-string", "tls.servingCASecret.name="},
		"missing server name":      {"--set-string", "tls.serverName="},
		"unscoped kubelet":         {"--set-json", "kubeletResources.nodeNames=[]"},
		"ambiguous all Nodes":      {"--set", "kubeletResources.allNodesMetrics=true"},
		"disabled scope retained":  {"--set", "kubeletResources.enabled=false"},
		"wildcard Node":            {"--set-json", `kubeletResources.nodeNames=["*"]`},
		"plaintext gateway":        {"--set-string", "export.endpoint=http://gateway:4318"},
		"credentials in URL":       {"--set-string", "export.endpoint=https://user:secret@gateway:4318"},
		"credentials in values":    {"--set-string", "export.headers.Authorization=secret"},
		"invalid token audience":   {"--set-string", "workerToken.audience=bad audience"},
		"unsafe replica expansion": {"--set", "replicas=2"},
		"unqualified image":        {"--set-string", "image.tag=latest"},
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := helm(t, "monitoring", true, args...); err == nil {
				t.Fatalf("unsafe configuration rendered: %s", out)
			}
		})
	}
}

func TestReferenceRBACAndProjectedCredentials(t *testing.T) {
	r := render(t, "monitoring")
	if len(r.roles) != 2 || len(r.bindings) != 2 {
		t.Fatalf("unexpected namespace grants: roles=%d bindings=%d", len(r.roles), len(r.bindings))
	}
	wantNamespaces := map[string]bool{"cvk-devices": true, "cvk-controllers": true}
	for _, role := range r.roles {
		if !wantNamespaces[role.Namespace] || !reflect.DeepEqual(role.Rules, []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get", "list", "watch"}}}) {
			t.Fatalf("discovery authority exceeded scope: %+v", role)
		}
	}
	wantSubject := []rbacv1.Subject{{Kind: "ServiceAccount", Name: r.account.Name, Namespace: "monitoring"}}
	for _, binding := range r.bindings {
		if !wantNamespaces[binding.Namespace] || binding.RoleRef.Kind != "Role" || !reflect.DeepEqual(binding.Subjects, wantSubject) {
			t.Fatalf("invalid discovery binding: %+v", binding)
		}
	}
	wantRules := []rbacv1.PolicyRule{
		{NonResourceURLs: []string{"/metrics"}, Verbs: []string{"get"}},
		{APIGroups: []string{""}, Resources: []string{"nodes/metrics"}, ResourceNames: []string{"edge-switch-virtual-node"}, Verbs: []string{"get"}},
	}
	if !reflect.DeepEqual(r.clusterRole.Rules, wantRules) || !reflect.DeepEqual(r.clusterBinding.Subjects, wantSubject) || r.clusterBinding.RoleRef.Name != r.clusterRole.Name {
		t.Fatalf("unexpected cluster authority: role=%+v binding=%+v", r.clusterRole, r.clusterBinding)
	}
	if !strings.HasPrefix(r.clusterRole.Name, "monitoring-") {
		t.Fatal("cluster-scoped names do not include release namespace")
	}
	other := render(t, "monitoring-other")
	if r.clusterRole.Name == other.clusterRole.Name || r.clusterBinding.Name == other.clusterBinding.Name {
		t.Fatal("same release name in different namespaces collides")
	}
	pod := r.deployment.Spec.Template.Spec
	if *r.deployment.Spec.Replicas != 1 || r.deployment.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || pod.AutomountServiceAccountToken == nil || !*pod.AutomountServiceAccountToken {
		t.Fatal("scrape ownership or API token projection changed")
	}
	if !strings.Contains(r.configText, "limit_mib: 384") || !strings.Contains(r.configText, "max_elapsed_time: 300s") || !strings.Contains(r.configText, "queue_size: 64") {
		t.Fatal("bounded delivery controls missing")
	}
	tokenFound := false
	for _, volume := range pod.Volumes {
		if volume.Name == "worker-token" {
			tokenFound = volume.Projected != nil && len(volume.Projected.Sources) == 1 && volume.Projected.Sources[0].ServiceAccountToken != nil
			if !tokenFound || volume.Projected.Sources[0].ServiceAccountToken.Audience != "cisco-vk-worker" || *volume.Projected.Sources[0].ServiceAccountToken.ExpirationSeconds != 3600 {
				t.Fatalf("invalid scrape credential projection: %+v", volume)
			}
		}
	}
	if !tokenFound {
		t.Fatal("missing separate scrape token")
	}
	for _, mount := range pod.Containers[0].VolumeMounts {
		if mount.SubPath != "" || !mount.ReadOnly {
			t.Fatalf("rotation or read-only projection lost: %+v", mount)
		}
	}
	if env := pod.Containers[0].Env; len(env) != 1 || env[0].Value != "" || env[0].ValueFrom.SecretKeyRef.Name != "otel-gateway-authorization" {
		t.Fatalf("gateway authorization must use Secret reference: %+v", env)
	}
	for _, raw := range jobs(r) {
		job := object(raw)
		if job["scheme"] != "https" || job["follow_redirects"] != false || job["honor_labels"] != false || object(job["authorization"])["credentials_file"] != "/var/run/secrets/cvk-worker/token" {
			t.Fatalf("unsafe scrape transport: %+v", job)
		}
		metricRules := list(job["metric_relabel_configs"])
		if len(metricRules) != 1 || object(metricRules[0])["action"] != "drop" || object(metricRules[0])["regex"] != "target_info" || !reflect.DeepEqual(object(metricRules[0])["source_labels"], []any{"__name__"}) {
			t.Fatal("target_info can overwrite Kubernetes-discovered resource identity")
		}
		sd := object(list(job["kubernetes_sd_configs"])[0])
		if sd["role"] != "pod" || sd["authorization"] != nil || sd["attach_metadata"] != nil {
			t.Fatalf("discovery gained unexpected scope/credentials: %+v", sd)
		}
		if !reflect.DeepEqual(object(sd["namespaces"])["names"], []any{"cvk-devices", "cvk-controllers"}) {
			t.Fatalf("unbounded namespace discovery: %+v", sd)
		}
		for _, rawRule := range list(job["relabel_configs"]) {
			rule := object(rawRule)
			if rule["action"] == "labelmap" || rule["target_label"] == "__address__" {
				t.Fatal("identity label wildcard or address rewriting introduced")
			}
		}
	}
}

func TestReferenceProcessOnlyAndAllNodesOptIn(t *testing.T) {
	// The runtime accepts dotted manager fullnames within the label length cap.
	render(t, "monitoring", "--set-string", "discovery.managerName=cvk.example")
	processOnly := render(t, "monitoring", "--set", "kubeletResources.enabled=false", "--set-json", "kubeletResources.nodeNames=[]")
	if len(jobs(processOnly)) != 1 || len(processOnly.clusterRole.Rules) != 1 || len(processOnly.clusterRole.Rules[0].Resources) != 0 {
		t.Fatal("process-only deployment gained kubelet discovery/authority")
	}
	allNodes := render(t, "monitoring", "--set", "kubeletResources.allNodesMetrics=true", "--set-json", "kubeletResources.nodeNames=[]")
	if len(allNodes.clusterRole.Rules) != 2 || len(allNodes.clusterRole.Rules[1].ResourceNames) != 0 {
		t.Fatal("explicit all-Node opt-in did not render")
	}
}

func TestReferencePrometheusRelabelDiscoveryBoundaries(t *testing.T) {
	if _, err := exec.LookPath("promtool"); err != nil {
		t.Skip("promtool required to execute upstream discovery relabel rules")
	}
	r := render(t, "monitoring", "--set-json", `kubeletResources.nodeNames=["edge-switch-virtual-node","edge.example"]`)
	type target struct {
		Targets []string          `json:"targets"`
		Labels  map[string]string `json:"labels"`
	}
	makeTarget := func(address, mode, container, port string) target {
		return target{[]string{address}, map[string]string{
			"__meta_kubernetes_namespace": "cvk-devices", "__meta_kubernetes_pod_phase": "Running",
			"__meta_kubernetes_pod_container_name": container, "__meta_kubernetes_pod_container_port_name": port,
			"__meta_kubernetes_pod_label_telemetry_cisco_vk_worker": "true", "__meta_kubernetes_pod_label_telemetry_cisco_vk_worker_mode": mode,
			"__meta_kubernetes_pod_label_telemetry_cisco_vk_manager_namespace": "cisco-vk-system", "__meta_kubernetes_pod_label_telemetry_cisco_vk_manager_name": "cvk-cisco-virtual-kubelet",
			"__meta_kubernetes_pod_annotation_telemetry_cisco_vk_virtual_node_name": "edge-switch-virtual-node",
			"__meta_kubernetes_pod_annotation_telemetry_cisco_vk_device_uid":        "device-uid",
		}}
	}
	fixtures := []target{
		makeTarget("10.0.0.1:8080", "combined", "cisco-vk", "metrics"),
		makeTarget("10.0.0.2:19222", "network-management", "cisco-vk", "metrics"),
		makeTarget("10.0.0.3:8080", "controller-adapter", "controller-worker", "metrics"),
		makeTarget("10.0.0.4:10250", "app-hosting", "cisco-vk", "kubelet"),
		makeTarget("[2001:db8::5]:10250", "combined", "cisco-vk", "kubelet"),
		makeTarget("10.0.0.6:8080", "combined", "sidecar", "metrics"),
		makeTarget("10.0.0.7:8081", "combined", "cisco-vk", "health"),
		makeTarget("10.0.0.8:8080", "app-hosting", "cisco-vk", "metrics"),
		makeTarget("10.0.0.9:10250", "network-management", "cisco-vk", "kubelet"),
		makeTarget("10.0.0.11:8080", "controller-adapter", "cisco-vk", "metrics"),
		makeTarget("10.0.0.12:8080", "combined", "controller-worker", "metrics"),
		makeTarget("10.0.0.13:8080", "network-management", "controller-worker", "metrics"),
	}
	fixtures[4].Labels["__meta_kubernetes_pod_annotation_telemetry_cisco_vk_virtual_node_name"] = "edge.example"
	for i, override := range []struct{ key, value string }{
		{"__meta_kubernetes_namespace", "unapproved"},
		{"__meta_kubernetes_pod_label_telemetry_cisco_vk_manager_name", "other-manager"},
		{"__meta_kubernetes_pod_label_telemetry_cisco_vk_manager_namespace", "other-system"},
		{"__meta_kubernetes_pod_label_telemetry_cisco_vk_worker", "false"},
		{"__meta_kubernetes_pod_phase", "Succeeded"},
		{"__meta_kubernetes_pod_container_init", "true"},
	} {
		fixture := makeTarget("10.1.0."+string(rune('1'+i))+":8080", "combined", "cisco-vk", "metrics")
		fixture.Labels[override.key] = override.value
		fixtures = append(fixtures, fixture)
	}
	wrongNode := makeTarget("10.0.0.10:10250", "app-hosting", "cisco-vk", "kubelet")
	wrongNode.Labels["__meta_kubernetes_pod_annotation_telemetry_cisco_vk_virtual_node_name"] = "edgeXexample"
	fixtures = append(fixtures, wrongNode)
	dir := t.TempDir()
	fixtureFile := filepath.Join(dir, "targets.json")
	raw, _ := json.Marshal(fixtures)
	if err := os.WriteFile(fixtureFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	config := prometheusConfig(r)
	for _, rawJob := range list(config["scrape_configs"]) {
		job := object(rawJob)
		delete(job, "kubernetes_sd_configs")
		delete(job, "authorization")
		delete(job, "tls_config")
		job["file_sd_configs"] = []any{map[string]any{"files": []string{fixtureFile}}}
	}
	configRaw, _ := yaml.Marshal(config)
	configFile := filepath.Join(dir, "prometheus.yaml")
	if err := os.WriteFile(configFile, configRaw, 0600); err != nil {
		t.Fatal(err)
	}
	for job, want := range map[string][]string{
		"cvk-worker-process":   {"10.0.0.1:8080", "10.0.0.2:19222", "10.0.0.3:8080"},
		"cvk-device-resources": {"10.0.0.4:10250", "[2001:db8::5]:10250"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, "promtool", "check", "service-discovery", "--timeout=2s", configFile, job)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		cancel()
		if err != nil {
			t.Fatalf("promtool: %v\n%s\n%s", err, output, stderr.String())
		}
		var discovered []struct{ Labels map[string]string }
		mustJSON(t, output, &discovered)
		var got []string
		for _, result := range discovered {
			if address := result.Labels["__address__"]; address != "" {
				got = append(got, address)
				if result.Labels["cvk_device_uid"] != "device-uid" {
					t.Fatal("explicit identity target label missing")
				}
			}
		}
		sort.Strings(got)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s targets=%v want=%v", job, got, want)
		}
	}
}

func TestReferenceCollectorConfigurationValidation(t *testing.T) {
	binary := os.Getenv("CVK_COLLECTOR_BINARY")
	if binary == "" {
		t.Skip("set CVK_COLLECTOR_BINARY to validate with Collector Contrib 0.166.0")
	}
	version, err := exec.Command(binary, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(version), "0.166.0") {
		t.Fatalf("expected Collector Contrib 0.166.0: %v %s", err, version)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("test-only"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"full":         {"--set-string", "cluster.name=qualified-cluster", "--set-string", "cluster.uid=known-cluster-uid"},
		"process-only": {"--set", "kubeletResources.enabled=false", "--set-json", "kubeletResources.nodeNames=[]", "--set-string", "export.caSecret.name=", "--set-string", "export.authorizationSecret.name="},
		"all-nodes":    {"--set", "kubeletResources.allNodesMetrics=true", "--set-json", "kubeletResources.nodeNames=[]"},
	} {
		t.Run(name, func(t *testing.T) {
			config := render(t, "monitoring", args...).configText
			config = strings.ReplaceAll(config, "/etc/cvk-worker-trust/ca.crt", caFile)
			config = strings.ReplaceAll(config, "/etc/otel-gateway-trust/ca.crt", caFile)
			config = strings.ReplaceAll(config, "/var/run/secrets/cvk-worker/token", tokenFile)
			file := filepath.Join(dir, name+".yaml")
			if err := os.WriteFile(file, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binary, "validate", "--config="+file)
			cmd.Env = append(os.Environ(), "CVK_OTLP_AUTHORIZATION=Bearer test-only")
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("Collector validate: %v\n%s", err, output)
			}
		})
	}
}
