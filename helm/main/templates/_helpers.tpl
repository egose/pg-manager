{{/*
Expand the name of the chart.
*/}}
{{- define "pg-manager.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "pg-manager.fullname" -}}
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
{{- define "pg-manager.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "pg-manager.labels" -}}
helm.sh/chart: {{ include "pg-manager.chart" . }}
{{ include "pg-manager.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "pg-manager.selectorLabels" -}}
app.kubernetes.io/name: {{ include "pg-manager.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "pg-manager.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "pg-manager.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- required "set serviceAccount.name when serviceAccount.create is false" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Choose the Secret to mount, or return an empty name for in-cluster access.
For managed content, change the name so a new pod mounts the new credentials.
*/}}
{{- define "pg-manager.kubeconfigSecretName" -}}
{{- $kubeconfig := .Values.kubeconfig | default dict -}}
{{- if $kubeconfig.secretContent -}}
  {{- if $kubeconfig.existingSecret -}}
    {{- fail "set only one of kubeconfig.existingSecret and kubeconfig.secretContent" -}}
  {{- end -}}
  {{- printf "%s-kubeconfig-%s" (include "pg-manager.fullname" .) ($kubeconfig.secretContent | sha256sum | trunc 16) -}}
{{- else -}}
  {{- $kubeconfig.existingSecret | default "" -}}
{{- end -}}
{{- end -}}
