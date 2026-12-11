// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"encoding/json"
	"io"
	"os/exec"
	"reflect"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	appsv1 "k8s.io/api/apps/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
)

func renderWorkerEndpointChart(t *testing.T, settings ...string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required for worker endpoint chart regression")
	}
	args := []string{"template", "cvk", "../../charts/cisco-virtual-kubelet", "--namespace", "cvk-system", "--kube-version", "1.35.0"}
	for _, setting := range settings {
		args = append(args, "--set-string", setting)
	}
	return exec.Command("helm", args...).CombinedOutput()
}

func decodeWorkerEndpointChart(t *testing.T, raw []byte) (appsv1.Deployment, map[string]*rbacv1.ClusterRole) {
	t.Helper()
	var manager appsv1.Deployment
	roles := map[string]*rbacv1.ClusterRole{}
	decoder := yamlutil.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		var obj map[string]any
		if err := decoder.Decode(&obj); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		switch obj["kind"] {
		case "Deployment":
			var deployment appsv1.Deployment
			if err := json.Unmarshal(data, &deployment); err != nil {
				t.Fatal(err)
			}
			if deployment.Labels["app.kubernetes.io/component"] == "controller" {
				manager = deployment
			}
		case "ClusterRole":
			var role rbacv1.ClusterRole
			if err := json.Unmarshal(data, &role); err != nil {
				t.Fatal(err)
			}
			roles[role.Name] = &role
		}
	}
	return manager, roles
}

func TestChartWorkerEndpointConfiguration(t *testing.T) {
	for _, custom := range []bool{false, true} {
		settings := []string{}
		want := map[string]string{envWorkerTokenAudience: "cisco-vk-worker", envWorkerClientCASecret: "", envWorkerClientCAKey: "ca.crt", envWorkerServingCertSecret: ""}
		if custom {
			settings = []string{"workerEndpoints.tokenAudience=cvk-metrics", "workerEndpoints.clientCASecret.name=client-auth-ca", "workerEndpoints.clientCASecret.key=clients.pem", "workerEndpoints.servingCertSecretName=worker-serving-tls"}
			want = map[string]string{envWorkerTokenAudience: "cvk-metrics", envWorkerClientCASecret: "client-auth-ca", envWorkerClientCAKey: "clients.pem", envWorkerServingCertSecret: "worker-serving-tls"}
		}
		raw, err := renderWorkerEndpointChart(t, settings...)
		if err != nil {
			t.Fatalf("helm: %v\n%s", err, raw)
		}
		manager, roles := decodeWorkerEndpointChart(t, raw)
		for name, value := range want {
			got, found := findEnvVar(manager.Spec.Template.Spec.Containers[0].Env, name)
			if !found || got.Value != value || got.ValueFrom != nil {
				t.Fatalf("manager setting %s=%+v, want %q", name, got, value)
			}
		}
		role := roles[managedprotocol.WorkerEndpointAuthClusterRole]
		if role == nil || managedprotocol.ValidateWorkerClusterRole(role) != nil || len(role.Rules) != 2 {
			t.Fatalf("endpoint delegation role is not exact: %#v", role)
		}
		legacy := roles[vkSharedClusterRole]
		for _, required := range role.Rules {
			found := false
			for _, rule := range legacy.Rules {
				found = found || reflect.DeepEqual(rule, required)
			}
			if !found {
				t.Fatalf("legacy worker missing review permission: %#v", required)
			}
		}
	}
}

func TestChartWorkerEndpointRejectsInvalidSettings(t *testing.T) {
	for _, setting := range []string{
		"workerEndpoints.tokenAudience=", "workerEndpoints.tokenAudience=two audiences",
		"workerEndpoints.clientCASecret.name=../bad", "workerEndpoints.clientCASecret.key=bad/key",
		"workerEndpoints.servingCertSecretName=bad/name", "workerEndpoints.enabled=false",
		"workerEndpoints.clientCAConfigMap.name=unsafe-trust",
	} {
		if raw, err := renderWorkerEndpointChart(t, setting); err == nil {
			t.Fatalf("invalid setting %q rendered successfully:\n%s", setting, raw)
		}
	}
}
