{{- define "floox.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Same algorithm as bjw-s; passed to it as global.fullnameOverride. */}}
{{- define "floox.fullname" -}}
{{- $name := include "floox.name" . -}}
{{- if .Values.fullnameOverride -}}
{{- $name = .Values.fullnameOverride -}}
{{- else if contains $name .Release.Name -}}
{{- $name = .Release.Name -}}
{{- else -}}
{{- $name = printf "%s-%s" .Release.Name $name -}}
{{- end -}}
{{- $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "floox.labels" -}}
app.kubernetes.io/name: {{ include "floox.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "floox.publicHost" -}}
{{- regexReplaceAll ":[0-9]+$" (urlParse .Values.publicUrl).host "" -}}
{{- end -}}

{{/* secretKeyRef of the OIDC client secret, for Floox and the bundled dex. */}}
{{- define "floox.clientSecretRef" -}}
{{- if .Values.dex.enabled -}}
name: {{ .Values.dex.clientSecretRef.name | default (printf "%s-dex-client" (include "floox.fullname" .)) | quote }}
key: {{ .Values.dex.clientSecretRef.key | quote }}
{{- else -}}
{{- toYaml .Values.oidc.clientSecretRef -}}
{{- end -}}
{{- end -}}

{{- define "floox.dexStorage" -}}
{{- $pg := .Values.database.postgres -}}
{{- if .Values.dex.storage -}}
{{- toYaml .Values.dex.storage -}}
{{- else if eq .Values.database.type "postgres" -}}
type: postgres
config:
  host: {{ $pg.host | quote }}
  port: {{ $pg.port }}
  database: {{ $pg.database | quote }}
  user: {{ $pg.user | quote }}
  password: $FLOOX_DATABASE_PASSWORD
  ssl:
    mode: {{ $pg.sslMode | quote }}
{{- else -}}
type: sqlite3
config:
  file: /var/dex/dex.db
{{- end -}}
{{- end -}}

{{- define "floox.catalogueEnvPrefix" -}}
FLOOX_CATALOGUE_{{ . | upper | replace "-" "_" }}
{{- end -}}

{{/* Secret values given literally, by variable name: the data of the Secret <fullname>-env. */}}
{{- define "floox.literalSecrets" -}}
{{- $data := dict -}}
{{- range $key, $c := .Values.catalogues -}}
{{- with $c.password }}{{ $_ := set $data (printf "%s_PASSWORD" (include "floox.catalogueEnvPrefix" $key)) (b64enc .) }}{{ end -}}
{{- end -}}
{{- with .Values.googleTranslate.apiKey }}{{ $_ := set $data "FLOOX_GOOGLE_TRANSLATE_API_KEY" (b64enc .) }}{{ end -}}
{{- if $data }}{{ toYaml $data }}{{ end -}}
{{- end -}}

{{/* Env entries of the catalogues and the Google Translate key. */}}
{{- define "floox.catalogueEnv" -}}
{{- $own := printf "%s-env" (include "floox.fullname" .) -}}
{{- range $key, $c := .Values.catalogues }}
{{- range $field := list "url" "name" "username" "password" }}
{{- $env := printf "%s_%s" (include "floox.catalogueEnvPrefix" $key) (upper $field) }}
{{- $secretKey := dig "secretRef" "keys" $field "" $c }}
{{- if $secretKey }}
- name: {{ $env }}
  valueFrom: {secretKeyRef: {name: {{ $c.secretRef.name | quote }}, key: {{ $secretKey | quote }}}}
{{- else if get $c $field }}
- name: {{ $env }}
  {{- if eq $field "password" }}
  valueFrom: {secretKeyRef: {name: {{ $own | quote }}, key: {{ $env }}}}
  {{- else }}
  value: {{ get $c $field | quote }}
  {{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- with .Values.googleTranslate }}
{{- if .apiKey }}
- name: FLOOX_GOOGLE_TRANSLATE_API_KEY
  valueFrom: {secretKeyRef: {name: {{ $own | quote }}, key: FLOOX_GOOGLE_TRANSLATE_API_KEY}}
{{- else if .apiKeySecretRef.name }}
- name: FLOOX_GOOGLE_TRANSLATE_API_KEY
  valueFrom:
    secretKeyRef: {{- toYaml .apiKeySecretRef | nindent 6 }}
{{- end }}
{{- end }}
{{- end -}}

{{- define "floox.validate" -}}
{{- $v := .Values -}}
{{- if not $v.publicUrl }}{{ fail "publicUrl is required" }}{{ end -}}
{{- if not (has $v.database.type (list "sqlite" "postgres")) }}{{ fail "database.type must be sqlite or postgres" }}{{ end -}}
{{- $pg := eq $v.database.type "postgres" -}}
{{- if $pg -}}
{{- if not $v.database.postgres.host }}{{ fail "database.postgres.host is required when database.type is postgres" }}{{ end -}}
{{- if not $v.database.postgres.passwordSecretRef.name }}{{ fail "database.postgres.passwordSecretRef.name is required when database.type is postgres" }}{{ end -}}
{{- end -}}
{{- if not $v.dex.enabled -}}
{{- if not $v.oidc.issuer }}{{ fail "oidc.issuer is required when dex.enabled is false" }}{{ end -}}
{{- if not $v.oidc.clientID }}{{ fail "oidc.clientID is required when dex.enabled is false" }}{{ end -}}
{{- if not $v.oidc.clientSecretRef.name }}{{ fail "oidc.clientSecretRef.name is required when dex.enabled is false" }}{{ end -}}
{{- end -}}
{{- if $v.s3.endpoint -}}
{{- if not $v.s3.bucket }}{{ fail "s3.bucket is required when s3.endpoint is set" }}{{ end -}}
{{- if not $v.s3.accessKeySecretRef.name }}{{ fail "s3.accessKeySecretRef.name is required when s3.endpoint is set" }}{{ end -}}
{{- if not $v.s3.secretKeySecretRef.name }}{{ fail "s3.secretKeySecretRef.name is required when s3.endpoint is set" }}{{ end -}}
{{- end -}}
{{- if and $v.oidc.adminClaim (not $v.oidc.adminValues) }}{{ fail "oidc.adminValues is required when oidc.adminClaim is set" }}{{ end -}}
{{- if and $v.oidc.requiredClaim (not $v.oidc.requiredValues) }}{{ fail "oidc.requiredValues is required when oidc.requiredClaim is set" }}{{ end -}}
{{- if and (not $v.persistence.enabled) (not (and $pg $v.s3.endpoint $v.secretKey.secretRef.name)) -}}
{{- fail "persistence.enabled=false needs database.type=postgres, s3.endpoint and secretKey.secretRef.name: the SQLite database, local files and secret.key would be lost on every restart" -}}
{{- end -}}
{{- if and $v.httpRoute.enabled (not $v.httpRoute.parentRefs) }}{{ fail "httpRoute.parentRefs is required when httpRoute.enabled" }}{{ end -}}
{{- $seen := dict -}}
{{- range $key, $c := $v.catalogues -}}
{{- $prefix := include "floox.catalogueEnvPrefix" $key -}}
{{- if hasKey $seen $prefix }}{{ fail (printf "catalogues.%s and catalogues.%s are the same catalogue to Floox (%s_*): rename one" (get $seen $prefix) $key $prefix) }}{{ end -}}
{{- $_ := set $seen $prefix $key -}}
{{- range $field := list "url" "username" "password" -}}
{{- if and (get $c $field) (dig "secretRef" "keys" $field "" $c) }}{{ fail (printf "catalogues.%s: set either %s or secretRef.keys.%s, not both" $key $field $field) }}{{ end -}}
{{- end -}}
{{- if not (or $c.url (dig "secretRef" "keys" "url" "" $c)) }}{{ fail (printf "catalogues.%s: url or secretRef.keys.url is required" $key) }}{{ end -}}
{{- end -}}
{{- if and $v.googleTranslate.apiKey $v.googleTranslate.apiKeySecretRef.name }}{{ fail "googleTranslate: set either apiKey or apiKeySecretRef.name, not both" }}{{ end -}}
{{- if hasKey $v.extraContainers "app" }}{{ fail "extraContainers.app: \"app\" is the name of the Floox container, use another name" }}{{ end -}}
{{- end -}}

{{- define "floox.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: [ALL]
{{- end -}}

{{- define "floox.podSecurityContext" -}}
runAsNonRoot: true
runAsUser: {{ . }}
runAsGroup: {{ . }}
fsGroup: {{ . }}
fsGroupChangePolicy: OnRootMismatch
seccompProfile:
  type: RuntimeDefault
{{- end -}}

{{- define "floox.probes" -}}
liveness:
  enabled: true
  custom: true
  spec:
    httpGet: {path: {{ .path }}, port: {{ .port }}}
    initialDelaySeconds: 10
    periodSeconds: 20
readiness:
  enabled: true
  custom: true
  spec:
    httpGet: {path: {{ .path }}, port: {{ .port }}}
    initialDelaySeconds: 5
    periodSeconds: 10
startup:
  enabled: false
{{- end -}}

{{/* bjw-s common values built from Floox's typed values; rendered by common.yaml. */}}
{{- define "floox.bjws" -}}
{{- $fn := include "floox.fullname" . -}}
{{- $v := .Values -}}
{{- $pg := eq $v.database.type "postgres" -}}
{{- $pgRef := $v.database.postgres.passwordSecretRef -}}
{{- $host := include "floox.publicHost" . -}}
{{- $dexDB := (include "floox.dexStorage" . | fromYaml).type -}}
{{- $tag := $v.image.tag | default .Chart.AppVersion -}}
{{- /* restarts the pod between nightly charts, which share one moving image tag */ -}}
{{- $annotations := dict "floox/chart-version" .Chart.Version -}}
{{- with include "floox.literalSecrets" . }}{{ $_ := set $annotations "checksum/env" (sha256sum .) }}{{ end -}}
global:
  nameOverride: {{ include "floox.name" . }}
  fullnameOverride: {{ $fn }}
  createDefaultServiceAccount: false # Floox and dex don't call the Kubernetes API
defaultPodOptions:
  imagePullSecrets: {{- toYaml $v.imagePullSecrets | nindent 4 }}
  nodeSelector: {{- toYaml $v.nodeSelector | nindent 4 }}
  tolerations: {{- toYaml $v.tolerations | nindent 4 }}
  affinity: {{- toYaml $v.affinity | nindent 4 }}
  hostAliases: {{- toYaml $v.hostAliases | nindent 4 }}
controllers:
  floox:
    strategy: Recreate # one replica: SQLite/local blobs, and background jobs must not run twice
    replicas: 1
    pod:
      annotations: {{- toYaml (merge $annotations $v.podAnnotations) | nindent 8 }}
      labels: {{- toYaml $v.podLabels | nindent 8 }}
      securityContext: {{- include "floox.podSecurityContext" 65532 | nindent 8 }}
    containers:
      app:
        image:
          repository: {{ $v.image.repository | quote }}
          tag: {{ $tag | quote }}
          pullPolicy: {{ $v.image.pullPolicy | default (has $tag (list "nightly" "edge") | ternary "Always" "IfNotPresent") }}
        env:
          - {name: FLOOX_LISTEN, value: ":8080"}
          - {name: FLOOX_PUBLIC_URL, value: {{ $v.publicUrl | quote }}}
          - {name: FLOOX_DATA_DIR, value: /var/lib/floox}
          {{- if $pg }}
          {{- with $v.database.postgres }}
          - name: FLOOX_DATABASE_URL
            value: {{ printf "postgres://%s@%s:%v/%s?sslmode=%s" .user .host .port .database .sslMode | quote }}
          {{- end }}
          - name: FLOOX_DATABASE_PASSWORD
            valueFrom:
              secretKeyRef: {{- toYaml $pgRef | nindent 16 }}
          {{- end }}
          {{- if $v.dex.enabled }}
          - {name: FLOOX_OIDC_ISSUER, value: {{ printf "%s/dex" $v.publicUrl | quote }}}
          - {name: FLOOX_OIDC_CLIENT_ID, value: floox}
          - {name: FLOOX_DEX_GRPC_ADDR, value: {{ printf "%s-dex:5557" $fn | quote }}}
          - {name: FLOOX_DEX_PROXY_URL, value: {{ printf "http://%s-dex:5556" $fn | quote }}}
          - {name: FLOOX_OIDC_INTERNAL_URL, value: {{ printf "http://%s-dex:5556/dex" $fn | quote }}}
          {{- else }}
          - {name: FLOOX_OIDC_ISSUER, value: {{ $v.oidc.issuer | quote }}}
          - {name: FLOOX_OIDC_CLIENT_ID, value: {{ $v.oidc.clientID | quote }}}
          {{- with $v.oidc.internalURL }}
          - {name: FLOOX_OIDC_INTERNAL_URL, value: {{ . | quote }}}
          {{- end }}
          {{- end }}
          - name: FLOOX_OIDC_CLIENT_SECRET
            valueFrom:
              secretKeyRef: {{- include "floox.clientSecretRef" . | nindent 16 }}
          {{- range list (list "FLOOX_OIDC_PROVIDER_NAME" $v.oidc.providerName) (list "FLOOX_OIDC_ADMIN_CLAIM" $v.oidc.adminClaim) (list "FLOOX_OIDC_ADMIN_VALUES" $v.oidc.adminValues) (list "FLOOX_OIDC_REQUIRED_CLAIM" $v.oidc.requiredClaim) (list "FLOOX_OIDC_REQUIRED_VALUES" $v.oidc.requiredValues) (list "FLOOX_BOOTSTRAP_ADMIN_EMAIL" $v.bootstrapAdminEmail) }}
          {{- if index . 1 }}
          - {name: {{ index . 0 }}, value: {{ index . 1 | quote }}}
          {{- end }}
          {{- end }}
          {{- if $v.bootstrapAdminPasswordSecretRef.name }}
          - name: FLOOX_BOOTSTRAP_ADMIN_PASSWORD
            valueFrom:
              secretKeyRef: {{- toYaml $v.bootstrapAdminPasswordSecretRef | nindent 16 }}
          {{- end }}
          {{- with $v.s3 }}
          {{- if .endpoint }}
          - {name: FLOOX_S3_ENDPOINT, value: {{ .endpoint | quote }}}
          - {name: FLOOX_S3_BUCKET, value: {{ .bucket | quote }}}
          - {name: FLOOX_S3_REGION, value: {{ .region | quote }}}
          - {name: FLOOX_S3_PREFIX, value: {{ .prefix | quote }}}
          - {name: FLOOX_S3_BUCKET_LOOKUP, value: {{ .bucketLookup | quote }}}
          - {name: FLOOX_S3_DOWNLOADS, value: {{ .downloads | quote }}}
          - name: FLOOX_S3_ACCESS_KEY
            valueFrom:
              secretKeyRef: {{- toYaml .accessKeySecretRef | nindent 16 }}
          - name: FLOOX_S3_SECRET_KEY
            valueFrom:
              secretKeyRef: {{- toYaml .secretKeySecretRef | nindent 16 }}
          {{- end }}
          {{- end }}
          {{- with $v.extraEnv }}
          {{- toYaml . | nindent 10 }}
          {{- end }}
          {{- /* after extraEnv: $(VAR) only expands variables defined earlier in the list */}}
          {{- include "floox.catalogueEnv" . | nindent 10 }}
        probes: {{- include "floox.probes" (dict "path" "/healthz" "port" 8080) | nindent 10 }}
        resources: {{- toYaml $v.resources | nindent 10 }}
        securityContext: {{- include "floox.containerSecurityContext" . | nindent 10 }}
  {{- if $v.dex.enabled }}
  dex:
    strategy: Recreate
    replicas: 1
    pod:
      annotations:
        checksum/config: {{ include (print $.Template.BasePath "/dex-config.yaml") . | sha256sum }}
        checksum/dex-web: {{ include (print $.Template.BasePath "/dex-web.yaml") . | sha256sum }}
      securityContext: {{- include "floox.podSecurityContext" 1001 | nindent 8 }}
    containers:
      app:
        image:
          repository: {{ $v.dex.image.repository | quote }}
          tag: {{ $v.dex.image.tag | quote }}
          pullPolicy: {{ $v.image.pullPolicy | default "IfNotPresent" }}
        args: [dex, serve, /etc/dex/config.yaml.tmpl]
        env:
          - name: FLOOX_OIDC_CLIENT_SECRET
            valueFrom:
              secretKeyRef: {{- include "floox.clientSecretRef" . | nindent 16 }}
          {{- if and $pg (not $v.dex.storage) }}
          - name: FLOOX_DATABASE_PASSWORD
            valueFrom:
              secretKeyRef: {{- toYaml $pgRef | nindent 16 }}
          {{- end }}
          {{- with $v.dex.extraEnv }}
          {{- toYaml . | nindent 10 }}
          {{- end }}
        probes: {{- include "floox.probes" (dict "path" "/dex/healthz" "port" 5556) | nindent 10 }}
        resources: {{- toYaml $v.dex.resources | nindent 10 }}
        securityContext: {{- include "floox.containerSecurityContext" . | nindent 10 }}
  {{- end }}
service:
  floox:
    controller: floox
    forceRename: {{ $fn }}
    type: {{ $v.service.type }}
    ports:
      http: {port: {{ $v.service.port }}, targetPort: 8080}
  {{- if $v.dex.enabled }}
  dex:
    controller: dex
    forceRename: {{ $fn }}-dex
    ports:
      http: {port: 5556}
      grpc: {port: 5557}
  {{- end }}
persistence:
  data:
    {{- if $v.persistence.enabled }}
    type: persistentVolumeClaim
    forceRename: {{ $fn }}-data
    accessMode: ReadWriteOnce
    size: {{ $v.persistence.size | quote }}
    {{- with $v.persistence.storageClassName }}
    storageClass: {{ . | quote }}
    {{- end }}
    {{- with $v.persistence.existingClaim }}
    existingClaim: {{ . | quote }}
    {{- end }}
    {{- else }}
    type: emptyDir
    {{- end }}
    advancedMounts: {floox: {app: [{path: /var/lib/floox}]}}
  tmp: # read-only root fs
    type: emptyDir
    advancedMounts: # not globalMounts, which would reach extraContainers
      floox: {app: [{path: /tmp}]}
      {{- if $v.dex.enabled }}
      dex: {app: [{path: /tmp}]}
      {{- end }}
  {{- with $v.secretKey.secretRef }}
  {{- if .name }}
  secret-key:
    type: secret
    name: {{ .name | quote }}
    defaultMode: 288 # 0440; fsGroup makes it readable
    items: [{key: {{ .key | quote }}, path: secret.key}]
    advancedMounts: {floox: {app: [{path: /var/lib/floox/secret.key, subPath: secret.key, readOnly: true}]}}
  {{- end }}
  {{- end }}
  {{- if $v.dex.enabled }}
  dex-config:
    type: configMap
    name: {{ $fn }}-dex
    advancedMounts: {dex: {app: [{path: /etc/dex, readOnly: true}]}}
  dex-web:
    type: configMap
    name: {{ $fn }}-dex-web
    items:
      {{- range $path, $_ := .Files.Glob "files/dex-web/**" }}
      - {key: {{ trimPrefix "files/dex-web/" $path | replace "/" "__" | quote }}, path: {{ trimPrefix "files/dex-web/" $path | quote }}}
      {{- end }}
    advancedMounts: {dex: {app: [{path: /srv/dex/web, readOnly: true}]}}
  {{- if eq $dexDB "sqlite3" }}
  dex-data:
    type: persistentVolumeClaim
    forceRename: {{ $fn }}-dex-data
    accessMode: ReadWriteOnce
    size: {{ $v.dex.persistence.size | quote }}
    {{- with $v.dex.persistence.storageClassName }}
    storageClass: {{ . | quote }}
    {{- end }}
    {{- with $v.dex.persistence.existingClaim }}
    existingClaim: {{ . | quote }}
    {{- end }}
    advancedMounts: {dex: {app: [{path: /var/dex}]}}
  {{- end }}
  {{- end }}
{{- if $v.ingress.enabled }}
{{- $ingressHost := $v.ingress.host | default $host }}
ingress:
  floox:
    {{- with $v.ingress.className }}
    className: {{ . | quote }}
    {{- end }}
    annotations: {{- toYaml $v.ingress.annotations | nindent 6 }}
    hosts:
      - host: {{ $ingressHost | quote }}
        paths:
          - path: /
            pathType: Prefix
            service: {identifier: floox, port: http}
    {{- if $v.ingress.tls }}
    tls:
      - hosts: [{{ $ingressHost | quote }}]
        secretName: {{ $fn }}-tls
    {{- end }}
{{- end }}
{{- if $v.httpRoute.enabled }}
route:
  floox:
    kind: HTTPRoute
    annotations: {{- toYaml $v.httpRoute.annotations | nindent 6 }}
    parentRefs: {{- toYaml $v.httpRoute.parentRefs | nindent 6 }}
    hostnames: {{- toYaml ($v.httpRoute.hostnames | default (list $host)) | nindent 6 }}
    rules:
      - backendRefs: [{identifier: floox, port: http}]
{{- end }}
{{- end -}}
