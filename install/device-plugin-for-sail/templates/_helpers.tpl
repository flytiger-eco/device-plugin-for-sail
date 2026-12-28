{{/*
Expand the name of the chart.
*/}}
{{- define "device-plugin-for-sail.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "device-plugin-for-sail.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "device-plugin-for-sail.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "device-plugin-for-sail.labels" -}}
helm.sh/chart: {{ include "device-plugin-for-sail.chart" . }}
{{ include "device-plugin-for-sail.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "device-plugin-for-sail.selectorLabels" -}}
app.kubernetes.io/name: {{ include "device-plugin-for-sail.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "device-plugin-for-sail.imagePrefix" -}}
{{- .Values.global.imagePrefix }}
{{- end }}

{{/*
Namespace of the partition-table ConfigMap: partitionTable.namespace, falling
back to the release namespace. nil/missing (e.g. helm upgrade --reuse-values
with old values) normalizes to empty BEFORE toString so it cannot render the
literal "<nil>"; numeric strings such as "0" are preserved.
*/}}
{{- define "device-plugin-for-sail.partitionNamespace" -}}
{{- $ns := .Values.partitionTable.namespace -}}
{{- if kindIs "invalid" $ns -}}{{- $ns = "" -}}{{- end -}}
{{- $ns | toString | default .Release.Namespace | quote -}}
{{- end -}}
