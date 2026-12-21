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
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// Inspect Kubernetes observations only. Never copy a URL, annotation value,
// environment variable, token or device configuration into the report.
type appObservation struct {
	Pod              string `json:"pod"`
	UID              string `json:"uid"`
	Ready            string `json:"ready"`
	Converged        string `json:"appImageConverged"`
	FixedDestination bool   `json:"fixedDestination"`
	ReservedIdentity bool   `json:"reservedIdentity"`
	Terminating      bool   `json:"terminating"`
}

type appReport struct {
	Namespace      string           `json:"namespace"`
	Node           string           `json:"node"`
	ArtifactSchema bool             `json:"artifactSchema"`
	Pods           []appObservation `json:"pods"`
}

type observedContainer struct{ Name, Image string }

type observedPod struct {
	Metadata struct {
		Name, Namespace, UID string
		Annotations          map[string]string
		DeletionTimestamp    *string
	}
	Spec struct {
		NodeName   string
		Containers []observedContainer
	}
	Status struct {
		Phase, Reason     string
		ContainerStatuses []observedContainer
		Conditions        []struct{ Type, Status string }
	}
}

// A status update queued before an image edit can arrive after it. IOS XE
// reports the spec image used for its comparison in each container status.
// Check the entire set by name before trusting a positive condition. The
// strings may contain credentials and must never be copied into the report.
func (pod *observedPod) imagesCurrent() bool {
	if len(pod.Spec.Containers) == 0 || len(pod.Status.ContainerStatuses) != len(pod.Spec.Containers) {
		return false
	}
	wanted := make(map[string]string, len(pod.Spec.Containers))
	for _, c := range pod.Spec.Containers {
		if c.Name == "" || c.Image == "" || wanted[c.Name] != "" {
			return false
		}
		wanted[c.Name] = c.Image
	}
	for _, c := range pod.Status.ContainerStatuses {
		if c.Image == "" || wanted[c.Name] != c.Image {
			return false
		}
		delete(wanted, c.Name)
	}
	return len(wanted) == 0
}

func (r *appReport) observe(data []byte) error {
	var list struct{ Items []observedPod }
	if json.Unmarshal(data, &list) != nil || list.Items == nil {
		return errors.New("invalid Pod inventory")
	}
	for _, pod := range list.Items {
		meta := pod.Metadata
		if meta.Name == "" || meta.UID == "" || meta.Namespace != r.Namespace || pod.Spec.NodeName != r.Node {
			return errors.New("unexpected Pod in scoped inventory")
		}
		if pod.Status.Phase == "Succeeded" || (pod.Status.Phase == "Failed" && pod.Status.Reason != "ProviderFailed") {
			continue
		}
		item := appObservation{Pod: meta.Name, UID: meta.UID, Ready: "Missing", Converged: "Missing", Terminating: meta.DeletionTimestamp != nil}
		for key := range meta.Annotations {
			switch {
			case key == "cisco.io/apphost-package-dest":
				item.FixedDestination = true
			case strings.HasPrefix(key, "workload-identity.cisco.vk/"):
				item.ReservedIdentity = true
			}
		}
		for _, c := range pod.Status.Conditions {
			var dest *string
			switch c.Type {
			case "Ready":
				dest = &item.Ready
			case "AppImageConverged":
				dest = &item.Converged
			default:
				continue
			}
			if *dest != "Missing" || (c.Status != "True" && c.Status != "False" && c.Status != "Unknown") {
				return fmt.Errorf("invalid or duplicate %s on Pod %s", c.Type, meta.Name)
			}
			*dest = c.Status
		}
		// VK can publish a provider error with conditions from the previous
		// image. Neither those conditions nor a Pending phase prove convergence.
		if pod.Status.Reason == "ProviderFailed" || pod.Status.Phase == "Pending" {
			if item.Ready == "True" {
				item.Ready = "Unknown"
			}
			if item.Converged == "True" {
				item.Converged = "Unknown"
			}
		}
		if item.Converged == "True" && !pod.imagesCurrent() {
			item.Converged = "Unknown"
		}
		r.Pods = append(r.Pods, item)
	}
	sort.Slice(r.Pods, func(i, j int) bool { return r.Pods[i].Pod < r.Pods[j].Pod })
	return nil
}

func (r appReport) requireConverged() error {
	if !r.ArtifactSchema {
		return errors.New("CiscoDevice v1alpha1 appArtifacts schema missing")
	}
	if len(r.Pods) == 0 {
		return errors.New("no active Pods in selected scope")
	}
	for _, p := range r.Pods {
		if p.Ready != "True" || p.Converged != "True" || p.Terminating || p.ReservedIdentity {
			return errors.New("incomplete Standard app convergence or unsupported workload selection")
		}
	}
	return nil
}

// Export one series per active Pod. Exclude image references and paths, and
// keep the Pod UID so a newly created namesake starts a new alert interval.
func (r appReport) writeMetrics(out io.Writer, now time.Time) error {
	var b strings.Builder
	b.WriteString("# HELP cvk_preflight_last_success_timestamp_seconds Unix time of the last successful inventory.\n# TYPE cvk_preflight_last_success_timestamp_seconds gauge\n")
	fmt.Fprintf(&b, "cvk_preflight_last_success_timestamp_seconds{namespace=%q,node=%q} %d\n", r.Namespace, r.Node, now.Unix())
	b.WriteString("# HELP cvk_preflight_active_pods Active Pods in the selected Standard workload scope.\n# TYPE cvk_preflight_active_pods gauge\n")
	fmt.Fprintf(&b, "cvk_preflight_active_pods{namespace=%q,node=%q} %d\n", r.Namespace, r.Node, len(r.Pods))
	b.WriteString("# HELP cvk_preflight_app_image_status Observed AppImageConverged status of a Standard Pod.\n# TYPE cvk_preflight_app_image_status gauge\n")
	for _, p := range r.Pods {
		fmt.Fprintf(&b, "cvk_preflight_app_image_status{namespace=%q,node=%q,pod=%q,uid=%q,status=%q} 1\n", r.Namespace, r.Node, p.Pod, p.UID, p.Converged)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func runPreflight(argv []string, out io.Writer) error {
	flags := flag.NewFlagSet("preflight", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var ns, node, format, kubeconfig, kubeContext string
	flags.StringVar(&ns, "n", "", "workload namespace")
	flags.StringVar(&ns, "namespace", "", "workload namespace")
	flags.StringVar(&node, "node", "", "IOS-XE virtual Node")
	flags.StringVar(&format, "o", "table", "table, json or prometheus")
	flags.StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig file")
	flags.StringVar(&kubeContext, "context", "", "kubeconfig context")
	strict := flags.Bool("require-converged", false, "require ready, converged Standard Pods and January schema")
	if err := flags.Parse(argv); err != nil {
		return err
	}
	label := regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	if flags.NArg() != 0 || !label.MatchString(ns) || len(node) > 253 || (format != "table" && format != "json" && format != "prometheus") {
		return errors.New("use preflight -n NAMESPACE --node NODE [-o table|json|prometheus] [--require-converged]")
	}
	for _, part := range strings.Split(node, ".") {
		if !label.MatchString(part) {
			return errors.New("invalid or missing --node")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	get := func(args ...string) ([]byte, error) {
		base := append(kubectlGlobalArgs(kubeconfig, kubeContext), "get")
		cmd := commandContext(ctx, "kubectl", append(base, args...)...)
		cmd.WaitDelay = kubectlWaitDelay
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("kubectl get %s failed: %w", args[0], err)
		}
		return b, nil
	}
	// A missing path is expected on December. A failed read is never a pass.
	schema, err := get("crd", "ciscodevices.cisco.vk", "-o", `jsonpath={.spec.versions[?(@.name=="v1alpha1")].schema.openAPIV3Schema.properties.spec.properties.appArtifacts.type}`)
	if err != nil {
		return err
	}
	pods, err := get("pods", "-n", ns, "--field-selector=spec.nodeName="+node, "-o", "json")
	if err != nil {
		return err
	}
	report := appReport{Namespace: ns, Node: node, ArtifactSchema: string(schema) == "object", Pods: []appObservation{}}
	if err = report.observe(pods); err != nil {
		return err
	}
	if format == "prometheus" {
		if err = report.writeMetrics(out, time.Now()); err != nil {
			return err
		}
	} else if format == "json" {
		if err = json.NewEncoder(out).Encode(report); err != nil {
			return err
		}
	} else {
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintf(w, "Namespace %s  Node %s  appArtifacts schema %t  Active Pods %d\n", ns, node, report.ArtifactSchema, len(report.Pods))
		fmt.Fprintln(w, "POD\tREADY\tIMAGE-CONVERGED\tFIXED-DEST\tRESERVED-IDENTITY\tTERMINATING")
		for _, p := range report.Pods {
			fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%t\t%t\n", p.Pod, p.Ready, p.Converged, p.FixedDestination, p.ReservedIdentity, p.Terminating)
		}
		if err = w.Flush(); err != nil {
			return err
		}
	}
	if *strict {
		return report.requireConverged()
	}
	return nil
}
