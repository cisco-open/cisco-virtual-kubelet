// Copyright © 2026 Cisco Systems Inc.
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
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPreflightInventory(t *testing.T) {
	pod := `{"metadata":{"namespace":"apps","uid":"uid-1","name":"a","annotations":{"cisco.io/apphost-package-dest":"sensitive"}},"spec":{"nodeName":"edge.test","containers":[{"name":"web","image":"a"}]},"status":{"containerStatuses":[{"name":"web","image":"a"}],"conditions":[{"type":"Ready","status":"True"},{"type":"AppImageConverged","status":"True"}]}}`
	for _, tc := range []struct {
		name, input         string
		schema, valid, pass bool
	}{
		{"converged", pod, true, true, true},
		{"previous spec still running", strings.Replace(pod, `"image":"a"`, `"image":"b"`, 1), true, true, false},
		{"missing status", strings.Replace(pod, "containerStatuses", "missing", 1), true, true, false},
		{"stale after update", strings.Replace(pod, `"conditions"`, `"phase":"Pending","reason":"ProviderFailed","conditions"`, 1), true, true, false},
		{"failed with serving sibling", pod + "," + strings.Replace(strings.Replace(pod, `"uid-1"`, `"uid-2"`, 1), `"conditions"`, `"phase":"Failed","reason":"ProviderFailed","conditions"`, 1), true, true, false},
		{"old CRD", pod, false, true, false},
		{"missing", strings.Replace(pod, "AppImageConverged", "Other", 1), true, true, false},
		{"pending", strings.Replace(pod, `"status":"True"}]`, `"status":"False"}]`, 1), true, true, false},
		{"unknown", strings.ReplaceAll(pod, "True", "Unknown"), true, true, false},
		{"not ready", strings.Replace(pod, "True", "False", 1), true, true, false},
		{"reserved", strings.Replace(pod, "cisco.io/apphost-package-dest", "workload-identity.cisco.vk/profile", 1), true, true, false},
		{"terminating", strings.Replace(pod, `"namespace"`, `"deletionTimestamp":"now","namespace"`, 1), true, true, false},
		{"finished", strings.Replace(pod, `"conditions"`, `"phase":"Succeeded","conditions"`, 1), true, true, false},
		{"unexpected node", strings.Replace(pod, "edge.test", "wrong", 1), true, false, false},
		{"ambiguous", strings.Replace(pod, "AppImageConverged", "Ready", 1), true, false, false},
		{"invalid status", strings.ReplaceAll(pod, "True", "bad"), true, false, false},
		{"missing UID", strings.Replace(pod, `"uid":"uid-1",`, "", 1), true, false, false},
		{"empty", "", true, true, false},
		{"malformed", "{", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := appReport{Namespace: "apps", Node: "edge.test", ArtifactSchema: tc.schema}
			err := r.observe([]byte(fmt.Sprintf(`{"items":[%s]}`, tc.input)))
			if (err == nil) != tc.valid || (err == nil && (r.requireConverged() == nil) != tc.pass) {
				t.Fatalf("report=%+v err=%v", r, err)
			}
		})
	}
}

func TestPreflightImageSet(t *testing.T) {
	web, side := observedContainer{"web", "A.tar"}, observedContainer{"side", "B.tar"}
	var pod observedPod
	pod.Spec.Containers = []observedContainer{web, side}
	for _, tc := range []struct {
		name    string
		status  []observedContainer
		current bool
	}{
		{"reordered", []observedContainer{side, web}, true},
		{"missing sibling", []observedContainer{web}, false},
		{"duplicate", []observedContainer{web, web}, false},
		{"wrong name", []observedContainer{web, {"unknown", "B.tar"}}, false},
		{"case differs", []observedContainer{web, {"side", "b.tar"}}, false},
		{"swapped", []observedContainer{{"web", "B.tar"}, {"side", "A.tar"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod.Status.ContainerStatuses = tc.status
			if pod.imagesCurrent() != tc.current {
				t.Fatal("unexpected image set comparison")
			}
		})
	}
}

func TestPreflightReadOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	script := `#!/bin/sh
case "$*" in
  "get crd ciscodevices.cisco.vk -o jsonpath="*) printf object ;;
  "get pods -n apps --field-selector=spec.nodeName=edge.test -o json")
    printf '%s' '{"items":[{"metadata":{"name":"x","namespace":"apps","uid":"uid-1","annotations":{"cisco.io/apphost-package-dest":"sensitive"}},"spec":{"nodeName":"edge.test"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	args := []string{"kubectl-cisco_vk", "preflight", "-n", "apps", "--node", "edge.test", "-o", "json"}
	if runCLI(args, &out, &diagnostics) != 0 {
		t.Fatal(diagnostics.String())
	}
	var report appReport
	if json.Unmarshal(out.Bytes(), &report) != nil || strings.Contains(out.String(), "sensitive") || !report.ArtifactSchema || len(report.Pods) != 1 || !report.Pods[0].FixedDestination || report.Pods[0].Converged != "Missing" {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := report.writeMetrics(&out, time.Unix(42, 0)); err != nil {
		t.Fatal(err)
	}
	want := `# HELP cvk_preflight_last_success_timestamp_seconds Unix time of the last successful inventory.
# TYPE cvk_preflight_last_success_timestamp_seconds gauge
cvk_preflight_last_success_timestamp_seconds{namespace="apps",node="edge.test"} 42
# HELP cvk_preflight_active_pods Active Pods in the selected Standard workload scope.
# TYPE cvk_preflight_active_pods gauge
cvk_preflight_active_pods{namespace="apps",node="edge.test"} 1
# HELP cvk_preflight_app_image_status Observed AppImageConverged status of a Standard Pod.
# TYPE cvk_preflight_app_image_status gauge
cvk_preflight_app_image_status{namespace="apps",node="edge.test",pod="x",uid="uid-1",status="Missing"} 1
`
	if out.String() != want {
		t.Fatal(out.String())
	}
	out.Reset()
	if runCLI(append(args, "--require-converged"), &out, &diagnostics) != 1 || !json.Valid(out.Bytes()) {
		t.Fatal("strict mode must report missing evidence and fail")
	}
	for _, argv := range [][]string{{}, {"-n", "apps", "--node", "bad,node=x"}, {"-n", "apps", "--node", "other"}, {"--all-namespaces"}} {
		out.Reset()
		if runPreflight(argv, &out) == nil || out.Len() != 0 {
			t.Fatalf("accepted unsafe or failed query %v", argv)
		}
	}
}
