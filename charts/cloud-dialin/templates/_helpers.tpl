{{/*
Expand the name of the chart.
*/}}
{{- define "cloud-dialin.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
*/}}
{{- define "cloud-dialin.fullname" -}}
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
Create chart label.
*/}}
{{- define "cloud-dialin.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "cloud-dialin.labels" -}}
helm.sh/chart: {{ include "cloud-dialin.chart" . }}
app.kubernetes.io/name: {{ include "cloud-dialin.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels of the controller pods. Immutable once a Deployment exists.
*/}}
{{- define "cloud-dialin.selectorLabels" -}}
app.kubernetes.io/name: {{ include "cloud-dialin.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: controller
{{- end }}

{{/*
Name of the controller's ServiceAccount.
*/}}
{{- define "cloud-dialin.serviceAccountName" -}}
{{- printf "%s-controller" (include "cloud-dialin.fullname" .) }}
{{- end }}

{{/*
Name of the webhook certificate and of the Secret that holds it.
*/}}
{{- define "cloud-dialin.webhookCertName" -}}
{{- printf "%s-webhook-cert" (include "cloud-dialin.fullname" .) }}
{{- end }}

{{/*
Name of the webhook Service.
*/}}
{{- define "cloud-dialin.webhookServiceName" -}}
{{- printf "%s-webhook" (include "cloud-dialin.fullname" .) }}
{{- end }}
