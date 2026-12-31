{{- define "neodesk.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "neodesk.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "neodesk.labels" -}}
app.kubernetes.io/name: {{ include "neodesk.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "neodesk.selector" -}}
app.kubernetes.io/name: {{ include "neodesk.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: server
{{- end -}}

{{- define "neodesk.secretName" -}}
{{- default (printf "%s-secrets" (include "neodesk.fullname" .)) .Values.secrets.existingSecret -}}
{{- end -}}

{{- define "neodesk.claimName" -}}
{{- default (printf "%s-data" (include "neodesk.fullname" .)) .Values.persistence.existingClaim -}}
{{- end -}}

{{- define "neodesk.valkeyURL" -}}
{{- if .Values.valkey.url -}}
{{- .Values.valkey.url -}}
{{- else if .Values.valkey.enabled -}}
{{- printf "redis://%s-valkey:6379/0" (include "neodesk.fullname" .) -}}
{{- end -}}
{{- end -}}

{{/* The chart refuses settings several replicas can't run with (the
server refuses them too, at its start). */}}
{{- define "neodesk.validate" -}}
{{- if not .Values.publicHost -}}
{{- fail "publicHost is required: the address clients reach the server at" -}}
{{- end -}}
{{- $several := or (gt (int .Values.replicaCount) 1) .Values.autoscaling.enabled -}}
{{- if $several -}}
{{- if and (not .Values.postgresql.url) (not .Values.secrets.existingSecret) -}}
{{- fail "several replicas need PostgreSQL: set postgresql.url or DATABASE_URL in secrets.existingSecret" -}}
{{- end -}}
{{- if and (not (include "neodesk.valkeyURL" .)) (not .Values.secrets.existingSecret) -}}
{{- fail "several replicas need Valkey: set valkey.url, VALKEY_URL in secrets.existingSecret, or valkey.enabled for a test" -}}
{{- end -}}
{{- if and (eq .Values.persistence.accessMode "ReadWriteOnce") (not .Values.persistence.existingClaim) -}}
{{- fail "several replicas share one volume: set persistence.accessMode to ReadWriteMany" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* Set when an old and a new pod can run side by side during an upgrade:
several replicas, or one with a ReadWriteMany volume, PostgreSQL and
Valkey. */}}
{{- define "neodesk.rolling" -}}
{{- $shared := and (eq .Values.persistence.accessMode "ReadWriteMany") .Values.postgresql.url (include "neodesk.valkeyURL" .) -}}
{{- if or (gt (int .Values.replicaCount) 1) .Values.autoscaling.enabled $shared -}}true{{- end -}}
{{- end -}}

{{/* The port the server's /metrics is on: metrics.port, else the API port,
and the name of that port on the pod. */}}
{{- define "neodesk.metricsPort" -}}
{{- if .Values.metrics.port -}}{{ .Values.metrics.port }}{{- else -}}21121{{- end -}}
{{- end -}}

{{- define "neodesk.metricsPortName" -}}
{{- if .Values.metrics.port -}}metrics{{- else -}}api{{- end -}}
{{- end -}}

{{/* The Secret and key with METRICS_TOKEN, or nothing when there is no
token: metrics.existingSecret, else the chart's <release>-metrics while
metrics.token is set or a monitor is on (which then gets a random one). */}}
{{- define "neodesk.metricsTokenSecret" -}}
{{- $m := .Values.metrics -}}
{{- if $m.enabled -}}
{{- if $m.existingSecret -}}
{{- $m.existingSecret -}}
{{- else if or $m.token $m.serviceMonitor.enabled $m.podMonitor.enabled -}}
{{- printf "%s-metrics" (include "neodesk.fullname" .) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "neodesk.metricsTokenKey" -}}
{{- if .Values.metrics.existingSecret -}}{{ .Values.metrics.existingSecretKey }}{{- else -}}token{{- end -}}
{{- end -}}

{{/* The server's metrics settings, only those that differ from its own
defaults. METRICS_TOKEN comes from envFrom when it is the key
METRICS_TOKEN of the Secret the pods read anyway. */}}
{{- define "neodesk.metricsEnv" -}}
{{- $m := .Values.metrics -}}
{{- if not $m.enabled }}
- name: METRICS_ENABLED
  value: "off"
{{- else }}
{{- range $group := list "runtime" "http" "rendezvous" "relay" "db" "auth" "events" "jobs" "console" }}
{{- if not (dig $group true $m) }}
- name: METRICS_{{ upper $group }}
  value: "off"
{{- end }}
{{- end }}
{{- with $m.httpBuckets }}
- name: METRICS_HTTP_BUCKETS
  value: {{ join "," . | quote }}
{{- end }}
{{- if $m.public }}
- name: METRICS_PUBLIC
  value: "on"
{{- end }}
{{- with $m.ipAllowlist }}
- name: METRICS_IP_ALLOWLIST
  value: {{ join "," . | quote }}
{{- end }}
{{- with $m.port }}
- name: METRICS_LISTEN
  value: ":{{ . }}"
{{- end }}
{{- $secret := include "neodesk.metricsTokenSecret" . }}
{{- $key := include "neodesk.metricsTokenKey" . }}
{{- if and $secret (not (and (eq $secret (include "neodesk.secretName" .)) (eq $key "METRICS_TOKEN"))) }}
- name: METRICS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ $secret }}
      key: {{ $key }}
{{- end }}
{{- end }}
{{- end -}}

{{/* The scrape settings both monitors share, for one endpoint. */}}
{{- define "neodesk.monitorEndpoint" -}}
{{- $mon := .mon -}}
path: {{ $mon.path }}
scheme: {{ $mon.scheme }}
interval: {{ $mon.interval }}
scrapeTimeout: {{ $mon.scrapeTimeout }}
{{- with include "neodesk.metricsTokenSecret" .root }}
authorization:
  type: Bearer
  credentials:
    name: {{ . }}
    key: {{ include "neodesk.metricsTokenKey" $.root }}
{{- end }}
{{- with $mon.tlsConfig }}
tlsConfig:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with $mon.relabelings }}
relabelings:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with $mon.metricRelabelings }}
metricRelabelings:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{/* The monitors and rules are kinds of the Prometheus Operator. Without its
CRDs the API server would refuse them, so the chart stops first. */}}
{{- define "neodesk.requireMonitoringCRDs" -}}
{{- if not (.root.Capabilities.APIVersions.Has "monitoring.coreos.com/v1") -}}
{{- fail (printf "%s needs the Prometheus Operator's CRDs (monitoring.coreos.com/v1): install them first, or give helm template --api-versions monitoring.coreos.com/v1" .what) -}}
{{- end -}}
{{- end -}}
