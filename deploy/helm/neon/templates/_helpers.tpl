{{- define "neon.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "neon.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "neon.selectorLabels" -}}
app.kubernetes.io/name: {{ include "neon.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "neon.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "neon.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: pigeon
{{- end -}}

{{/* (dict "root" $ "component" "pageserver") */}}
{{- define "neon.componentSelector" -}}
{{ include "neon.selectorLabels" .root }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "neon.image" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "neon.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "neon.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "neon.svcDomain" -}}
{{- printf "%s.svc.cluster.local" .Release.Namespace -}}
{{- end -}}

{{- define "neon.brokerURL" -}}
{{- printf "http://%s-storage-broker.%s:50051" (include "neon.fullname" .) (include "neon.svcDomain" .) -}}
{{- end -}}

{{- define "neon.storconURL" -}}
{{- printf "http://%s-storage-controller.%s:1234" (include "neon.fullname" .) (include "neon.svcDomain" .) -}}
{{- end -}}

{{/* Zones of a component: its own list, else the global one. */}}
{{- define "neon.zones" -}}
{{- $z := .zones | default .root.Values.zones -}}
{{- toJson $z -}}
{{- end -}}

{{/* S3 remote storage as a TOML inline table: (dict "root" $ "prefix" "/pageserver/"). */}}
{{- define "neon.remoteStorageToml" -}}
{{- $rs := .root.Values.remoteStorage -}}
{{- $parts := list (printf "bucket_name = '%s'" $rs.bucket) (printf "bucket_region = '%s'" $rs.region) (printf "prefix_in_bucket = '%s'" .prefix) -}}
{{- if $rs.endpoint -}}
{{- $parts = append $parts (printf "endpoint = '%s'" $rs.endpoint) -}}
{{- end -}}
{{- printf "{%s}" (join ", " $parts) -}}
{{- end -}}

{{/* AWS credentials from the S3 Secret, if any. */}}
{{- define "neon.s3Env" -}}
{{- $s3 := .Values.secrets.s3 -}}
- name: AWS_REGION
  value: {{ .Values.remoteStorage.region | quote }}
{{- if $s3.existingSecret }}
- name: AWS_ACCESS_KEY_ID
  valueFrom:
    secretKeyRef:
      name: {{ $s3.existingSecret }}
      key: {{ $s3.accessKeyIdKey }}
- name: AWS_SECRET_ACCESS_KEY
  valueFrom:
    secretKeyRef:
      name: {{ $s3.existingSecret }}
      key: {{ $s3.secretAccessKeyKey }}
{{- end }}
{{- end -}}

{{/* Secret volume with the auth files under their canonical names. */}}
{{- define "neon.authVolume" -}}
- name: auth
  secret:
    secretName: {{ .root.Values.secrets.existingSecret }}
    defaultMode: 0440
    items:
      {{- range .items }}
      - key: {{ index $.root.Values.secrets.keys . }}
        path: {{ index (dict "publicKey" "public.pem" "pageserverToken" "pageserverapi.jwt" "safekeeperToken" "safekeeperdata.jwt" "generationsToken" "generations_api.jwt" "adminToken" "admin.jwt") . }}
      {{- end }}
{{- end -}}

{{- define "neon.secretEnv" -}}
- name: {{ .name }}
  valueFrom:
    secretKeyRef:
      name: {{ .root.Values.secrets.existingSecret }}
      key: {{ index .root.Values.secrets.keys .key }}
{{- end -}}

{{/* OpenTelemetry trace export (tracing-utils). Without an endpoint the SDK is
disabled; otherwise every component retries localhost:4318 and logs errors. */}}
{{- define "neon.otelEnv" -}}
{{- if .Values.tracing.otlpEndpoint }}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ .Values.tracing.otlpEndpoint | quote }}
{{- else }}
- name: OTEL_SDK_DISABLED
  value: "true"
{{- end }}
{{- end }}
