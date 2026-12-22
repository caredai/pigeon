{{- define "pigeon.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "pigeon.fullname" -}}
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

{{- define "pigeon.selectorLabels" -}}
app.kubernetes.io/name: {{ include "pigeon.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "pigeon.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "pigeon.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: pigeon
{{- end -}}

{{/* Selector labels of one role: (dict "root" $ "role" "api"). */}}
{{- define "pigeon.roleSelectorLabels" -}}
{{ include "pigeon.selectorLabels" .root }}
app.kubernetes.io/component: {{ .role }}
{{- end -}}

{{- define "pigeon.image" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "pigeon.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "pigeon.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "pigeon.neonvmNamespace" -}}
{{- default .Release.Namespace .Values.neonvm.namespace -}}
{{- end -}}

{{- define "pigeon.dataAPINamespace" -}}
{{- default (include "pigeon.neonvmNamespace" .) .Values.dataAPI.namespace -}}
{{- end -}}

{{- define "pigeon.hooksURL" -}}
{{- printf "http://%s-hooks.%s.svc.cluster.local:%v" (include "pigeon.fullname" .) .Release.Namespace .Values.hooks.service.port -}}
{{- end -}}

{{/*
pigeon.flags returns the flags of a role as a dict, flag name -> string:
what the chart derives, then .Values.config, then .Values.<role>.config.
*/}}
{{- define "pigeon.flags" -}}
{{- $root := .root -}}
{{- $role := .role -}}
{{- $v := $root.Values -}}
{{- $flags := dict "role" $role "http-addr" ":8080" "runtime" $v.runtime -}}
{{- if eq $v.runtime "neonvm" -}}
{{- $_ := set $flags "neonvm-namespace" (include "pigeon.neonvmNamespace" $root) -}}
{{- if gt (int $v.neonvm.warmPool.size) 0 -}}
{{- $_ := set $flags "neonvm-warm-pool-size" (toString $v.neonvm.warmPool.size) -}}
{{- $_ := set $flags "neonvm-warm-pool-min-cu" (toString $v.neonvm.warmPool.minCU) -}}
{{- $_ := set $flags "neonvm-warm-pool-max-cu" (toString $v.neonvm.warmPool.maxCU) -}}
{{- $_ := set $flags "neonvm-warm-pool-interval" $v.neonvm.warmPool.interval -}}
{{- end -}}
{{- end -}}
{{- $_ := set $flags "spec-url" (include "pigeon.hooksURL" $root) -}}
{{- if and (eq $role "api") $v.metering.enabled -}}
{{- $_ := set $flags "metering-addr" (printf ":%v" $v.metering.port) -}}
{{- end -}}
{{- $_ := set $flags "signing-key-file" "/etc/pigeon/signing/signing-key.pem" -}}
{{- $tt := $v.tenantTelemetry -}}
{{- if eq $role "worker" -}}
{{- $_ := set $flags "tenant-metrics-interval" $tt.metricsInterval -}}
{{- end -}}
{{- if $tt.logs.enabled -}}
{{- if ne $v.runtime "neonvm" -}}
{{- fail "tenantTelemetry.logs.enabled needs runtime: neonvm (Docker computes run no rsyslogd)" -}}
{{- end -}}
{{- $_ := set $flags "tenant-logs-export-host" (printf "%s-logs.%s.svc.cluster.local:%v" (include "pigeon.fullname" $root) $root.Release.Namespace $tt.logs.port) -}}
{{- if eq $role "worker" -}}
{{- $_ := set $flags "tenant-logs-addr" (printf ":%v" $tt.logs.port) -}}
{{- end -}}
{{- end -}}
{{- $da := $v.dataAPI -}}
{{- if $da.enabled -}}
{{- if ne $v.runtime "neonvm" -}}
{{- fail "dataAPI.enabled needs runtime: neonvm (this chart runs no Docker)" -}}
{{- end -}}
{{- if not $v.secrets.keys.secretsKey -}}
{{- fail "dataAPI.enabled needs secrets.keys.secretsKey (PIGEON_SECRETS_KEY)" -}}
{{- end -}}
{{- $_ := set $flags "data-api-url" (required "dataAPI.url is required with dataAPI.enabled" $da.url) -}}
{{- $_ := set $flags "data-api-proxy-addr" (required "dataAPI.proxyAddr is required with dataAPI.enabled" $da.proxyAddr) -}}
{{- $_ := set $flags "data-api-proxy-sslmode" $da.proxySSLMode -}}
{{- $_ := set $flags "data-api-namespace" (include "pigeon.dataAPINamespace" $root) -}}
{{- if $da.image -}}
{{- $_ := set $flags "data-api-image" $da.image -}}
{{- end -}}
{{- if eq $role "worker" -}}
{{- $_ := set $flags "data-api-reap-interval" $da.reapInterval -}}
{{- $_ := set $flags "data-api-key-refresh-interval" $da.keyRefreshInterval -}}
{{- end -}}
{{- end -}}
{{- if eq $role "api" -}}
{{- $tls := $v.api.tls -}}
{{- if $tls.enabled -}}
{{- $_ := required "api.tls.secretName is required with api.tls.enabled" $tls.secretName -}}
{{- $_ := set $flags "api-addr" (printf ":%v" $tls.port) -}}
{{- $_ := set $flags "api-tls-cert-file" "/etc/pigeon/api-tls/tls.crt" -}}
{{- $_ := set $flags "api-tls-key-file" "/etc/pigeon/api-tls/tls.key" -}}
{{- if $tls.clientCA.secretName -}}
{{- $_ := set $flags "api-client-ca-file" (printf "/etc/pigeon/api-client-ca/%s" $tls.clientCA.key) -}}
{{- $_ := set $flags "api-client-auth" $tls.clientCA.clientAuth -}}
{{- end -}}
{{- end -}}
{{- if $v.api.enforcePrincipalAuth -}}
{{- $_ := set $flags "api-enforce-principal-auth" "true" -}}
{{- end -}}
{{- $jwt := $v.api.jwt -}}
{{- if $jwt.enabled -}}
{{- if or $jwt.jwksConfigMap.name $jwt.jwksUrl -}}
{{- if $jwt.jwksConfigMap.name -}}
{{- $_ := set $flags "jwt-jwks-file" (printf "/etc/pigeon/jwks/%s" $jwt.jwksConfigMap.key) -}}
{{- else -}}
{{- $_ := set $flags "jwt-jwks-url" $jwt.jwksUrl -}}
{{- end -}}
{{- $_ := set $flags "jwt-issuer" (required "api.jwt.issuer is required with api.jwt.jwksUrl/jwksConfigMap" $jwt.issuer) -}}
{{- $_ := set $flags "jwt-audience" (required "api.jwt.audience is required with api.jwt.jwksUrl/jwksConfigMap" $jwt.audience) -}}
{{- else if not $jwt.issuersConfigMap.name -}}
{{- fail "api.jwt.jwksUrl, api.jwt.jwksConfigMap.name, or api.jwt.issuersConfigMap.name is required with api.jwt.enabled" -}}
{{- end -}}
{{- if $jwt.issuersConfigMap.name -}}
{{- $_ := set $flags "jwt-issuers-file" (printf "/etc/pigeon/jwt-issuers/%s" $jwt.issuersConfigMap.key) -}}
{{- end -}}
{{- $_ := set $flags "jwt-max-ttl" $jwt.maxTTL -}}
{{- $_ := set $flags "jwt-jwks-refresh-interval" $jwt.refreshInterval -}}
{{- if $jwt.requireCertBinding -}}
{{- $_ := set $flags "jwt-require-cert-binding" "true" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $k, $val := $v.config -}}
{{- $_ := set $flags $k $val -}}
{{- end -}}
{{- range $k, $val := (index $v $role).config -}}
{{- $_ := set $flags $k $val -}}
{{- end -}}
{{- $out := dict -}}
{{- range $k, $val := $flags -}}
{{- if kindIs "slice" $val -}}
{{- $_ := set $out $k (join "," $val) -}}
{{- else if kindIs "float64" $val -}}
{{- $_ := set $out $k (int64 $val | toString) -}}
{{- else -}}
{{- $_ := set $out $k (toString $val) -}}
{{- end -}}
{{- end -}}
{{- toYaml $out -}}
{{- end -}}

{{/* A secretKeyRef env var: (dict "root" $ "name" "PIGEON_X" "key" "k" "optional" true). */}}
{{- define "pigeon.secretEnv" -}}
- name: {{ .name }}
  valueFrom:
    secretKeyRef:
      name: {{ .root.Values.secrets.existingSecret }}
      key: {{ .key }}
      {{- if .optional }}
      optional: true
      {{- end }}
{{- end -}}

{{/* Environment of one role: (dict "root" $ "role" "api"). */}}
{{- define "pigeon.env" -}}
{{- $root := .root -}}
{{- $role := .role -}}
{{- $v := $root.Values -}}
{{- $keys := $v.secrets.keys -}}
{{- $flags := include "pigeon.flags" . | fromYaml -}}
{{- range $k := keys $flags | sortAlpha }}
- name: {{ printf "PIGEON_%s" ($k | upper | replace "-" "_") }}
  value: {{ index $flags $k | quote }}
{{- end }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_DATABASE_URL" "key" $keys.databaseUrl) }}
{{- if eq $role "api" }}
{{- if $keys.apiToken }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_API_TOKEN" "key" $keys.apiToken "optional" $v.api.jwt.enabled) }}
{{- end }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_PROXY_TOKEN" "key" $keys.proxyToken) }}
{{- if $keys.storconHookToken }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_STORCON_HOOK_TOKEN" "key" $keys.storconHookToken "optional" true) }}
{{- end }}
{{- end }}
{{- if $keys.valkeyUrl }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_VALKEY_URL" "key" $keys.valkeyUrl "optional" true) }}
{{- end }}
{{- if and (eq $role "worker") $keys.webhookSecret }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_WEBHOOK_SECRET" "key" $keys.webhookSecret "optional" true) }}
{{- end }}
{{- if and (eq $role "worker") $keys.usageBackupAccessKeyId }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_USAGE_BACKUP_ACCESS_KEY_ID" "key" $keys.usageBackupAccessKeyId "optional" true) }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_USAGE_BACKUP_SECRET_ACCESS_KEY" "key" $keys.usageBackupSecretAccessKey "optional" true) }}
{{- end }}
{{- if $keys.secretsKey }}
{{ include "pigeon.secretEnv" (dict "root" $root "name" "PIGEON_SECRETS_KEY" "key" $keys.secretsKey "optional" true) }}
{{- end }}
{{- if $v.metrics.enabled }}
- name: OTEL_METRICS_EXPORTER
  value: prometheus
- name: OTEL_EXPORTER_PROMETHEUS_HOST
  value: "0.0.0.0"
- name: OTEL_EXPORTER_PROMETHEUS_PORT
  value: {{ $v.metrics.port | quote }}
{{- end }}
- name: OTEL_RESOURCE_ATTRIBUTES
  value: {{ printf "k8s.namespace.name=%s,service.instance.id=$(POD_NAME)" $root.Release.Namespace | quote }}
{{- with $v.extraEnv }}
{{ toYaml . }}
{{- end }}
{{- with (index $v $role).extraEnv }}
{{ toYaml . }}
{{- end }}
{{- end -}}
