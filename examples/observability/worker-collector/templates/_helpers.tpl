{{- define "cvk-worker-collector.name" -}}
{{- printf "%s-worker-collector" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "cvk-worker-collector.rbacName" -}}
{{- printf "%s-%s" .Release.Namespace (include "cvk-worker-collector.name" .) -}}
{{- end -}}

{{- define "cvk-worker-collector.labels" -}}
app.kubernetes.io/name: cvk-worker-collector
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
{{- end -}}

{{- define "cvk-worker-collector.nodeRegex" -}}
{{- $names := list -}}
{{- range .Values.kubeletResources.nodeNames -}}
{{- $names = append $names (regexQuoteMeta .) -}}
{{- end -}}
{{- join "|" $names -}}
{{- end -}}

{{- define "cvk-worker-collector.validate" -}}
{{- if not .Values.discovery.namespaces -}}
{{- fail "discovery.namespaces must contain at least one explicitly authorized namespace" -}}
{{- end -}}
{{- if .Values.kubeletResources.enabled -}}
{{- if eq (gt (len .Values.kubeletResources.nodeNames) 0) .Values.kubeletResources.allNodesMetrics -}}
{{- fail "kubeletResources requires either nonempty nodeNames or allNodesMetrics=true, never both" -}}
{{- end -}}
{{- else if or .Values.kubeletResources.nodeNames .Values.kubeletResources.allNodesMetrics -}}
{{- fail "kubeletResources scope requires enabled=true" -}}
{{- end -}}
{{- end -}}

{{- define "cvk-worker-collector.discovery" -}}
kubernetes_sd_configs:
  - role: pod
    namespaces:
      names:
        {{- toYaml .Values.discovery.namespaces | nindent 8 }}
    selectors:
      - role: pod
        label: {{ printf "telemetry.cisco.vk/worker=true,telemetry.cisco.vk/manager-namespace=%s,telemetry.cisco.vk/manager-name=%s" .Values.discovery.managerNamespace .Values.discovery.managerName | quote }}
{{- end -}}

{{- define "cvk-worker-collector.scrapeTLS" -}}
scheme: https
follow_redirects: false
honor_labels: false
# Resource identity belongs to Kubernetes discovery. The receiver otherwise
# promotes target_info labels over its discovered resource attributes.
metric_relabel_configs:
  - source_labels: [__name__]
    regex: target_info
    action: drop
authorization:
  type: Bearer
  credentials_file: /var/run/secrets/cvk-worker/token
tls_config:
  ca_file: /etc/cvk-worker-trust/ca.crt
  server_name: {{ .Values.tls.serverName | quote }}
  min_version: TLS12
{{- end -}}

{{- define "cvk-worker-collector.identityRelabels" -}}
{{- $namespaces := list -}}
{{- range .Values.discovery.namespaces -}}
{{- $namespaces = append $namespaces (regexQuoteMeta .) -}}
{{- end -}}
- source_labels: [__meta_kubernetes_namespace]
  regex: {{ join "|" $namespaces | quote }}
  action: keep
- source_labels: [__meta_kubernetes_pod_label_telemetry_cisco_vk_worker]
  regex: "true"
  action: keep
- source_labels: [__meta_kubernetes_pod_label_telemetry_cisco_vk_manager_namespace]
  regex: {{ .Values.discovery.managerNamespace | regexQuoteMeta | quote }}
  action: keep
- source_labels: [__meta_kubernetes_pod_label_telemetry_cisco_vk_manager_name]
  regex: {{ .Values.discovery.managerName | regexQuoteMeta | quote }}
  action: keep
- source_labels: [__meta_kubernetes_pod_phase]
  regex: Running
  action: keep
- source_labels: [__meta_kubernetes_pod_container_init]
  regex: "true"
  action: drop
{{- range $key, $label := dict "worker-mode" "cvk_worker_mode" "manager-namespace" "cvk_manager_namespace" "manager-name" "cvk_manager_name" }}
- source_labels: [{{ printf "__meta_kubernetes_pod_label_telemetry_cisco_vk_%s" ($key | replace "-" "_") }}]
  target_label: {{ $label }}
{{- end }}
{{- range $key, $label := dict "device-name" "cvk_device_name" "device-namespace" "cvk_device_namespace" "device-uid" "cvk_device_uid" "virtual-node-name" "cvk_virtual_node_name" "controller-name" "cvk_controller_name" "controller-namespace" "cvk_controller_namespace" "controller-uid" "cvk_controller_uid" }}
- source_labels: [{{ printf "__meta_kubernetes_pod_annotation_telemetry_cisco_vk_%s" ($key | replace "-" "_") }}]
  target_label: {{ $label }}
{{- end }}
{{- end -}}
