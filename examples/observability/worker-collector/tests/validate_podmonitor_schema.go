//go:build ignore

// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// Invoked explicitly by validate-podmonitor-schema.sh; excluded from offline
// go test ./... because retrieving the pinned upstream CRDs requires HTTPS.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"time"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

const operatorVersion = "v0.79.0"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 2 {
		return fmt.Errorf("usage: validate_podmonitor_schema.go REPOSITORY_ROOT")
	}
	root := os.Args[1]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	valuesPath := filepath.Join(root, "examples/observability/worker-podmonitor-values.yaml")
	cmd := exec.CommandContext(ctx, "helm", "template", "cvk", filepath.Join(root, "charts/cisco-virtual-kubelet"),
		"--namespace", "cisco-vk-system", "-f", valuesPath)
	rendered, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("render main chart: %w\n%s", err, rendered)
	}
	podSchema, err := fetchSchema(ctx, "podmonitors")
	if err != nil {
		return err
	}
	var monitors []map[string]any
	decoder := yamlutil.NewYAMLOrJSONDecoder(bytes.NewReader(rendered), 4096)
	for {
		var obj map[string]any
		if err := decoder.Decode(&obj); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if obj["kind"] != "PodMonitor" {
			continue
		}
		if err := validate(obj, podSchema); err != nil {
			return err
		}
		monitors = append(monitors, obj)
	}
	if len(monitors) != 2 {
		return fmt.Errorf("rendered %d PodMonitors, want process and resource monitors", len(monitors))
	}
	fmt.Printf("PASS both rendered PodMonitors against Operator %s CRD (including unknown-field pruning)\n", operatorVersion)

	promRaw, err := os.ReadFile(filepath.Join(root, "examples/observability/prometheus-worker-scrapeclass.yaml"))
	if err != nil {
		return err
	}
	var prom map[string]any
	if err := yaml.Unmarshal(promRaw, &prom); err != nil {
		return err
	}
	promSchema, err := fetchSchema(ctx, "prometheuses")
	if err != nil {
		return err
	}
	if err := validate(prom, promSchema); err != nil {
		return err
	}
	if err := checkIntegration(prom, monitors, valuesPath); err != nil {
		return err
	}
	fmt.Printf("PASS concrete Prometheus/ScrapeClass example against Operator %s CRD and matching chart inputs\n", operatorVersion)

	// Negative control: direct file authorization in PodMonitor is NOT part
	// of SafeAuthorization. Do not mistake a pruned field for supported auth.
	invalid := runtime.DeepCopyJSON(monitors[0])
	endpoints, _, _ := unstructured.NestedSlice(invalid, "spec", "podMetricsEndpoints")
	endpoints[0].(map[string]any)["authorization"] = map[string]any{"credentialsFile": "/var/run/secrets/cvk-worker/token"}
	if err := unstructured.SetNestedSlice(invalid, endpoints, "spec", "podMetricsEndpoints"); err != nil {
		return err
	}
	if err := validate(invalid, podSchema); err == nil {
		return fmt.Errorf("negative control incorrectly accepted PodMonitor authorization.credentialsFile")
	}
	fmt.Println("PASS unsupported direct PodMonitor credentialsFile is rejected")
	return nil
}

func fetchSchema(ctx context.Context, kind string) (*apiextensions.JSONSchemaProps, error) {
	url := "https://raw.githubusercontent.com/prometheus-operator/prometheus-operator/" + operatorVersion +
		"/example/prometheus-operator-crd/monitoring.coreos.com_" + kind + ".yaml"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", url, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: %s", url, response.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 20<<20))
	if err != nil {
		return nil, err
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		return nil, err
	}
	for _, version := range crd.Spec.Versions {
		if version.Name != "v1" || version.Schema == nil {
			continue
		}
		var result apiextensions.JSONSchemaProps
		if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(version.Schema.OpenAPIV3Schema, &result, nil); err != nil {
			return nil, err
		}
		return &result, nil
	}
	return nil, fmt.Errorf("%s has no v1 schema", url)
}

func validate(obj map[string]any, props *apiextensions.JSONSchemaProps) error {
	structural, err := schema.NewStructural(props)
	if err != nil {
		return err
	}
	copy := runtime.DeepCopyJSON(obj)
	pruning.Prune(copy, structural, true)
	if !reflect.DeepEqual(copy, obj) {
		return fmt.Errorf("%s contains fields absent from the %s CRD", obj["kind"], operatorVersion)
	}
	validator, _, err := validation.NewSchemaValidator(props)
	if err != nil {
		return err
	}
	if errors := validation.ValidateCustomResource(field.NewPath("resource"), obj, validator); len(errors) > 0 {
		return errors.ToAggregate()
	}
	return nil
}

func checkIntegration(prom map[string]any, monitors []map[string]any, valuesPath string) error {
	raw, err := os.ReadFile(valuesPath)
	if err != nil {
		return err
	}
	var values map[string]any
	if err := yaml.Unmarshal(raw, &values); err != nil {
		return err
	}
	var selector metav1.LabelSelector
	selectorValue, _, _ := unstructured.NestedMap(prom, "spec", "podMonitorSelector")
	selectorJSON, _ := json.Marshal(selectorValue)
	if err := json.Unmarshal(selectorJSON, &selector); err != nil {
		return err
	}
	match, err := metav1.LabelSelectorAsSelector(&selector)
	if err != nil {
		return err
	}
	monitorNamespace, _, _ := unstructured.NestedString(prom, "spec", "podMonitorNamespaceSelector", "matchLabels", "kubernetes.io/metadata.name")
	className, _, _ := unstructured.NestedString(values, "workerMetrics", "podMonitor", "scrapeClass")
	for _, monitor := range monitors {
		object := &unstructured.Unstructured{Object: monitor}
		class, _, _ := unstructured.NestedString(monitor, "spec", "scrapeClass")
		if object.GetNamespace() != monitorNamespace || !match.Matches(labels.Set(object.GetLabels())) || class != className {
			return fmt.Errorf("Prometheus example does not select matching monitor %s", object.GetName())
		}
	}
	account, _, _ := unstructured.NestedString(values, "workerMetrics", "podMonitor", "readerRBAC", "serviceAccount", "name")
	accountNamespace, _, _ := unstructured.NestedString(values, "workerMetrics", "podMonitor", "readerRBAC", "serviceAccount", "namespace")
	promAccount, _, _ := unstructured.NestedString(prom, "spec", "serviceAccountName")
	promNamespace, _, _ := unstructured.NestedString(prom, "metadata", "namespace")
	if account != promAccount || accountNamespace != promNamespace {
		return fmt.Errorf("reader RBAC and Prometheus ServiceAccount do not match")
	}
	normalAPIToken, _, _ := unstructured.NestedBool(prom, "spec", "automountServiceAccountToken")
	if !normalAPIToken {
		return fmt.Errorf("normal Kubernetes API token must remain separate and mounted")
	}
	audience, _, _ := unstructured.NestedString(values, "workerEndpoints", "tokenAudience")
	volumes, _, _ := unstructured.NestedSlice(prom, "spec", "volumes")
	volume := volumes[0].(map[string]any)
	sources, _, _ := unstructured.NestedSlice(volume, "projected", "sources")
	projected := sources[0].(map[string]any)
	actualAudience, _, _ := unstructured.NestedString(projected, "serviceAccountToken", "audience")
	tokenPath, _, _ := unstructured.NestedString(projected, "serviceAccountToken", "path")
	mounts, _, _ := unstructured.NestedSlice(prom, "spec", "volumeMounts")
	mount := mounts[0].(map[string]any)
	if actualAudience != audience || mount["name"] != volume["name"] || mount["readOnly"] != true || mount["subPath"] != nil || mount["subPathExpr"] != nil {
		return fmt.Errorf("projected token audience/mount must match the worker and support rotation")
	}
	classes, _, _ := unstructured.NestedSlice(prom, "spec", "scrapeClasses")
	class := classes[0].(map[string]any)
	credentialsFile, _, _ := unstructured.NestedString(class, "authorization", "credentialsFile")
	if class["name"] != className || class["default"] != false || credentialsFile != filepath.Join(mount["mountPath"].(string), tokenPath) {
		return fmt.Errorf("explicit ScrapeClass must read the rotating projected worker token")
	}
	return nil
}
