{{- /* "true" when every session-shaped pod runs under gVisor: an empty vessel.dind.mode is gvisor, as in the operator. */ -}}
{{- define "poseidon.dindGVisor" -}}
{{- if eq (.Values.vessel.dind.mode | default "gvisor") "gvisor" }}true{{ end -}}
{{- end -}}

{{- /*
poseidon.sessionNamespaces is a JSON list of every namespace a session pod may
run in: the sessions namespace. What a session pod needs in its
OWN namespace (ServiceAccounts, RBAC, the wildcard TLS Secret) ranges over it:
  {{- range $nsIndex, $ns := include "poseidon.sessionNamespaces" . | fromJsonArray }}
*/ -}}
{{- define "poseidon.sessionNamespaces" -}}
{{- $namespaces := list (include "poseidon.sessionsNamespace" .) -}}
{{- uniq $namespaces | toJson -}}
{{- end -}}

{{- /*
poseidon.credentialNamespaces is poseidon.sessionNamespaces plus the gateway's
own namespace: where a Secret that session pods mount AND the gateway or ESO
reads must exist. Session credential ExternalSecrets, their SecretStore and the
gateway Secret Roles range over it.
*/ -}}
{{- define "poseidon.credentialNamespaces" -}}
{{- uniq (prepend (include "poseidon.sessionNamespaces" . | fromJsonArray) (include "poseidon.namespace" .)) | toJson -}}
{{- end -}}

{{- /*
poseidon.image renders "repository:tag" for one of the Poseidon images.
The per-image tag wins when set, then global.imageTag, then the chart's appVersion. Usage:
  {{ include "poseidon.image" (dict "Values" .Values "Chart" .Chart "key" "gateway") }}
*/ -}}
{{- define "poseidon.image" -}}
{{- include "poseidon.coreImage" (dict "root" . "key" .key) -}}
{{- end -}}

{{- /* The tag of images.<key> as poseidon.image picks it, as a string even when values give a number. */ -}}
{{- define "poseidon.imageTag" -}}
{{- include "poseidon.ownImageTag" (dict "root" . "tag" (index .Values.images .key).tag) -}}
{{- end -}}

{{- /* With global.requireChartTag, fails unless every image core versions with its chart runs the chart's release. The
vessel image is left out: a deployment may bring its own, on its own tags. */ -}}
{{- define "poseidon.checkChartTag" -}}
{{- if .Values.global.requireChartTag -}}
{{- if not (toString (.Values.images.gateway.tag | default "")) -}}
{{- fail "global.requireChartTag: pin images.gateway.tag to the release this chart was published at" -}}
{{- end -}}
{{- range $key := list "gateway" "operator" "platform" -}}
{{- $tag := include "poseidon.imageTag" (dict "Values" $.Values "Chart" $.Chart "key" $key) -}}
{{- if ne $tag (toString $.Chart.AppVersion) -}}
{{- $own := toString ((index $.Values.images $key).tag | default "") -}}
{{- fail (printf "%s %s is not this chart's release %s, so %s would run another release: render the chart published at that tag" (ternary (printf "images.%s.tag" $key) "global.imageTag" (ne $own "")) $tag $.Chart.AppVersion $key) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* The image new vessels run: poseidon-os or an org image built FROM it. */ -}}
{{- define "poseidon.vesselImage" -}}
{{- include "poseidon.image" (dict "Values" .Values "Chart" .Chart "key" "vessel") -}}
{{- end -}}

{{- /* POSEIDON_PLATFORM_IMAGE/_MOUNT and POSEIDON_MODULE_IMAGE (platform's tag) for the gateway and operator. */ -}}
{{- define "poseidon.platformEnv" -}}
- name: POSEIDON_PLATFORM_IMAGE
  value: {{ include "poseidon.image" (dict "Values" .Values "Chart" .Chart "key" "platform") | quote }}
- name: POSEIDON_MODULE_IMAGE
  value: {{ include "poseidon.image" (dict "Values" .Values "Chart" .Chart "key" "modules") | quote }}
- name: POSEIDON_PLATFORM_MOUNT
  value: {{ .Values.vessel.platform.mount | quote }}
{{- end -}}

{{- /*
poseidon.logLevelEnv renders the POSEIDON_LOG_LEVEL entry every Go binary reads
through pkg/obs. Rendered unconditionally so the deployed level is visible in
`kubectl describe` rather than being an unset variable falling back to a default
in code. Usage (inside a container's `env:` list):
  {{- include "poseidon.logLevelEnv" . | nindent 12 }}
*/ -}}
{{- define "poseidon.logLevelEnv" -}}
- name: POSEIDON_LOG_LEVEL
  value: {{ .Values.observability.logLevel | default "info" | quote }}
{{- end -}}

{{- /*
poseidon.otelEnv renders the OTel exporter/metrics/traces variables pkg/obs reads.
Rendered unconditionally — including an explicitly EMPTY endpoint, which is the
kill switch pkg/obs distinguishes from "unset" — so the deployed telemetry
config is visible in `kubectl describe`. `key` picks the image whose tag
becomes service.version. Usage (inside a container's `env:` list):
  {{- include "poseidon.otelEnv" (dict "root" . "key" "gateway") | nindent 12 }}
*/ -}}
{{- define "poseidon.otelEnv" -}}
{{- $root := .root -}}
{{- $version := include "poseidon.imageTag" (dict "Values" $root.Values "Chart" $root.Chart "key" .key) -}}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ $root.Values.observability.otlp.endpoint | quote }}
- name: POSEIDON_METRICS_ENABLED
  value: {{ $root.Values.observability.metrics.enabled | quote }}
- name: OTEL_METRIC_EXPORT_INTERVAL
  value: {{ include "poseidon.durationMillis" ($root.Values.observability.metrics.interval | default "60s") | quote }}
- name: POSEIDON_TRACES_ENABLED
  value: {{ $root.Values.observability.traces.enabled | quote }}
- name: POSEIDON_LOGS_ENABLED
  value: {{ $root.Values.observability.logs.enabled | quote }}
- name: POSEIDON_LOG_CONSOLE
  value: {{ $root.Values.observability.logs.console | quote }}
- name: OTEL_RESOURCE_ATTRIBUTES
  value: {{ printf "service.namespace=poseidon,deployment.environment=%s,service.version=%s" ($root.Values.observability.environment | default "production") $version | quote }}
{{- end -}}

{{- /* "true" when modules.<id> runs: its own enabled, else whether modules.preset names it in files/presets.yaml. Usage:
  {{- if include "poseidon.moduleOn" (dict "root" $ "id" "dump") }} */ -}}
{{- define "poseidon.moduleOn" -}}
{{- $m := index (.root.Values.modules | default dict) .id -}}
{{- $preset := has .id (get (.root.Files.Get "files/presets.yaml" | fromYaml) (toString (dig "preset" "" .root.Values.modules)) | default list) -}}
{{- if and (kindIs "map" $m) (ternary $m.enabled $preset (hasKey $m "enabled")) }}true{{ end -}}
{{- end -}}

{{- /* modules.mcp.oauthClients while the mcp module runs, as JSON. */ -}}
{{- define "poseidon.mcpOAuthClientsList" -}}
{{- if include "poseidon.moduleOn" (dict "root" . "id" "mcp") -}}
{{- .Values.modules.mcp.oauthClients | default list | toJson -}}
{{- else -}}
[]
{{- end -}}
{{- end -}}

{{- /* modules.write-runs.credentials while the write-runs module runs, as JSON. */ -}}
{{- define "poseidon.runCredentials" -}}
{{- if include "poseidon.moduleOn" (dict "root" . "id" "write-runs") -}}
{{- dig "write-runs" "credentials" dict .Values.modules | toJson -}}
{{- else -}}
{}
{{- end -}}
{{- end -}}

{{/*
The enabled vessel.machineProfiles as the JSON array both binaries parse
(POSEIDON_VESSEL_MACHINE_PROFILES); the map key is the profile name.
*/}}
{{- define "poseidon.machineProfilesEnv" -}}
{{- $profiles := list -}}
{{- range $name, $p := .Values.vessel.machineProfiles -}}
{{- if $p.enabled -}}
{{- $profile := dict "name" $name "label" ($p.label | default $name) "switchable" ($p.switchable | default false) "resources" ($p.resources | default dict) "nodeSelector" ($p.nodeSelector | default dict) "tolerations" ($p.tolerations | default list) "storageClass" ($p.storageClass | default "") -}}
{{- $profiles = append $profiles $profile -}}
{{- end -}}
{{- end -}}
{{- if $profiles }}
- name: POSEIDON_VESSEL_MACHINE_PROFILES
  value: {{ toJson $profiles | quote }}
{{- end }}
{{- end }}

{{/* Each bucket-backed gateway store and the backend it runs on, as "dump:s3 packs:gcs": its own
backend, else storage.backend; its own bucket, else storage.bucket. A store without a bucket is left out. */}}
{{- define "poseidon.gatewayBlobBackends" -}}
{{- $known := list "gcs" "s3" "fs" }}
{{- $storage := .Values.storage | default dict }}
{{- $blob := $storage.backend | default "" }}
{{- if and $blob (not (has $blob $known)) }}
{{- fail (printf "storage.backend must be gcs, s3 or fs, got %q" $blob) }}
{{- end }}
{{- $defaultBucket := $storage.bucket | default "" }}
{{- $out := list }}
{{- $stores := list (dict "name" "packs" "path" "gateway.packs" "cfg" (.Values.gateway.packs | default dict)) (dict "name" "attachments" "path" "storage.attachments" "cfg" ($storage.attachments | default dict)) }}
{{- range $id := list "dump" "transcripts" }}
{{- if include "poseidon.moduleOn" (dict "root" $ "id" $id) }}
{{- $stores = append $stores (dict "name" $id "path" (printf "modules.%s" $id) "cfg" (index $.Values.modules $id)) }}
{{- end }}
{{- end }}
{{- range $s := $stores }}
{{- $m := $s.cfg }}
{{- if and $m.backend (not (has $m.backend $known)) }}
{{- fail (printf "%s.backend must be gcs, s3 or fs, got %q" $s.path $m.backend) }}
{{- end }}
{{- $bucket := $m.bucket | default $defaultBucket }}
{{- if and $m.backend (ne $m.backend "gcs") (not $bucket) }}
{{- fail (printf "%s.backend %s needs %s.bucket or storage.bucket" $s.path $m.backend $s.path) }}
{{- end }}
{{- if $bucket }}
{{- $backend := $m.backend | default $blob }}
{{- if not $backend }}
{{- fail (printf "%s has a bucket: set storage.backend or %s.backend to gcs, s3 or fs" $s.path $s.path) }}
{{- end }}
{{- $out = append $out (printf "%s:%s" $s.name $backend) }}
{{- end }}
{{- end }}
{{- $blobs := join " " $out }}
{{- if contains ":fs" $blobs }}
{{- if not (dig "fs" "existingClaim" "" $storage) }}
{{- fail "a store on backend fs needs storage.fs.existingClaim: without a volume its objects go when the pod does" }}
{{- end }}
{{- if gt (int .Values.gateway.replicas) 1 }}
{{- fail "a store on backend fs keeps its objects on one pod's volume: gateway.replicas must be 1" }}
{{- end }}
{{- end }}
{{- $blobs }}
{{- end }}

{{- /* Neutral VCS settings shared by gateway and operator. */ -}}
{{- define "poseidon.vcsEnv" -}}
{{- with .Values.vcs }}
{{- with .host }}
- name: POSEIDON_VCS_HOST
  value: {{ . | quote }}
{{- end }}
{{- with .defaultNamespace }}
- name: POSEIDON_VCS_DEFAULT_NAMESPACE
  value: {{ . | quote }}
{{- end }}
{{- with .allowedNamespaces }}
- name: POSEIDON_VCS_ALLOWED_NAMESPACES
  value: {{ join "," . | quote }}
{{- end }}
{{- end }}
{{- end -}}

{{- /* Every enabled module's block, keyed by id, as JSON: its env is what its settings, its hooks (files/hooks/<id>.yaml
for a core module, and the hooksTemplate poseidon-build writes from a source's hooks.yaml) and the deployment set; the
other hooks are merged in. envParts holds the gateway's, init container's, operator's and vessels' env by where each part is
written, for poseidon.mergeEnv; core marks what comes from a module's settings or core's own hook file. Every hook reader takes this view. */ -}}
{{- define "poseidon.moduleViews" -}}
{{- $compiled := .Values.modules.compiled | default list -}}
{{- range $id, $_ := omit .Values.modules "preset" "compiled" "requires" "settings" -}}
{{- if not (has $id $compiled) -}}
{{- fail (printf "modules.%s: no module of this deployment has that id (modules.compiled lists %s)" $id (join ", " $compiled)) -}}
{{- end -}}
{{- end -}}
{{- range $id, $requires := .Values.modules.requires -}}
{{- if include "poseidon.moduleOn" (dict "root" $ "id" $id) -}}
{{- range $requires -}}
{{- if not (include "poseidon.moduleOn" (dict "root" $ "id" .)) -}}
{{- fail (printf "modules.%s is on but requires modules.%s, which is off: set modules.%s.enabled: true" $id . .) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $out := dict -}}
{{- $settings := merge (.Files.Get "files/module-settings.yaml" | fromYaml) (.Values.modules.settings | default dict) -}}
{{- range $id, $m := omit .Values.modules "preset" "compiled" "requires" "settings" -}}
{{- if include "poseidon.moduleOn" (dict "root" $ "id" $id) -}}
{{- $m = $m | default dict -}}
{{- $view := omit $m "hooksTemplate" -}}
{{- $parts := dict "gateway" (list (dict "core" true "at" (printf "the settings of modules.%s" $id) "env" (include "poseidon.settingsEnv" (dict "id" $id "module" $m "settings" (get $settings $id | default dict)) | fromJsonArray))) "operator" list "vessel" list -}}
{{- $own := printf "files/hooks/%s.yaml" $id -}}
{{- range $at, $text := dict (printf "core's %s" $own) ($.Files.Get $own) (printf "modules.%s.hooksTemplate" $id) $m.hooksTemplate -}}
{{- if $text -}}
{{- $hooks := tpl $text (dict "Values" $.Values "Module" $m "Files" $.Files "Release" $.Release "Chart" $.Chart "Template" $.Template) | fromYaml -}}
{{- if hasKey $hooks "Error" }}{{ fail (printf "%s: %s" $at $hooks.Error) }}{{ end -}}
{{- $_ := include "poseidon.checkHooks" (dict "at" $at "hooks" $hooks) -}}
{{- range $k, $v := $hooks -}}
{{- if has $k (list "vessel" "operator") -}}
{{- $inner := deepCopy (get $view $k | default dict) -}}
{{- range $ik, $iv := $v -}}
{{- if eq $ik "env" -}}
{{- $_ := set $parts $k (append (get $parts $k) (dict "at" $at "env" $iv)) -}}
{{- else if hasKey $inner $ik -}}
{{- fail (printf "modules.%s.%s.%s is both rendered by hooksTemplate and written by hand" $id $k $ik) -}}
{{- else -}}
{{- $_ := set $inner $ik $iv -}}
{{- end -}}
{{- end -}}
{{- $_ := set $view $k $inner -}}
{{- else if eq $k "env" -}}
{{- $_ := set $parts "gateway" (append $parts.gateway (dict "core" (ne $at (printf "modules.%s.hooksTemplate" $id)) "at" $at "env" $v)) -}}
{{- else if eq $k "externalExactPaths" -}}
{{- $_ := set $view $k (concat $v (get $view $k | default list) | uniq) -}}
{{- else -}}
{{- if hasKey $view $k }}{{ fail (printf "modules.%s.%s is both rendered by hooksTemplate and written by hand" $id $k) }}{{ end -}}
{{- $_ := set $view $k $v -}}
{{- if eq $k "init" }}{{ $_ := set $parts $k (list (dict "at" $at "env" ($v.env | default list))) }}{{ end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $_ := set $parts "gateway" (append $parts.gateway (dict "at" (printf "modules.%s.env" $id) "env" ($m.env | default list))) -}}
{{- range $k := list "init" "operator" "vessel" -}}
{{- $_ := set $parts $k (append (get $parts $k | default list) (dict "at" (printf "modules.%s.%s.env" $id $k) "env" (dig $k "env" list $m))) -}}
{{- end -}}
{{- $_ := set $view "envParts" $parts -}}
{{- $_ := set $view "env" (include "poseidon.mergeEnv" $parts.gateway | fromJsonArray) -}}
{{- $_ := set $out $id $view -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{- define "poseidon.moduleHooks" -}}
{{- $hooks := dict
  "volumes" (.Values.gateway.extraVolumes | default list)
  "volumeMounts" (.Values.gateway.extraVolumeMounts | default list)
  "operatorEnvFrom" list
  "sessionExtraEgress" list "connectors" (.Values.vessel.connectors | default list) -}}
{{- $env := dict "operator" list "vessel" (list (dict "at" "vessel.extraEnv" "env" (.Values.vessel.extraEnv | default list))) -}}
{{- range $id, $m := include "poseidon.moduleViews" . | fromJson -}}
{{- $_ := set $hooks "operatorEnvFrom" (concat $hooks.operatorEnvFrom (dig "operator" "envFrom" list $m)) -}}
{{- range $key := list "volumes" "volumeMounts" "connectors" "sessionExtraEgress" -}}
{{- $_ := set $hooks $key (concat (get $hooks $key) (get $m $key | default list)) -}}
{{- end -}}
{{- range $target := list "operator" "vessel" -}}
{{- $_ := set $env $target (concat (get $env $target) (get $m.envParts $target)) -}}
{{- end -}}
{{- end -}}
{{- range $target, $parts := $env -}}
{{- $_ := set $hooks (printf "%sEnv" $target) (include "poseidon.mergeEnv" $parts | fromJsonArray) -}}
{{- end -}}
{{- toJson $hooks -}}
{{- end -}}

{{- /* A rendered Deployment, once none of its containers sets a variable twice. */ -}}
{{- define "poseidon.checkedDeployment" -}}
{{- $d := fromYaml . -}}
{{- with $d.Error }}{{ fail (printf "a Deployment is not valid YAML: %s" .) }}{{ end -}}
{{- $pod := $d.spec.template.spec -}}
{{- range concat $pod.containers ($pod.initContainers | default list) -}}
{{- include "poseidon.checkEnvNames" (dict "at" (printf "the %s container's env (the chart's own, extraEnv and the modules' hooks)" .name) "env" .env) -}}
{{- end -}}
{{- . -}}
{{- end -}}

{{- /* The modules that ship a vessel image (modules.<id>.vesselImage and vesselExposures, set by the chart that ships
the module), on or off, as the operator's JSON. */ -}}
{{- define "poseidon.vesselModules" -}}
{{- $out := list -}}
{{- range $id, $m := omit .Values.modules "preset" "compiled" "requires" "settings" -}}
{{- if and (kindIs "map" $m) $m.vesselImage -}}
{{- $on := include "poseidon.moduleOn" (dict "root" $ "id" $id) -}}
{{- $out = append $out (dict "id" $id "enabled" (eq $on "true") "exposures" ($m.vesselExposures | default list)) -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{- /* Fails the render when a list of env entries names one variable twice: Kubernetes keeps the last without a word. */ -}}
{{- define "poseidon.checkEnvNames" -}}
{{- $seen := dict -}}
{{- range .env -}}
{{- if hasKey $seen .name }}{{ fail (printf "%s is set twice in %s: remove one" .name $.at) }}{{ end -}}
{{- $_ := set $seen .name true -}}
{{- end -}}
{{- end -}}

{{- /*
poseidon.sessionScheme is http when the dashboard URL is http:// and Envoy serves it, else https.
Plain http is for a laptop only: it fails the render unless the dashboard and session hosts are under localhost.
*/ -}}
{{- define "poseidon.sessionScheme" -}}
{{- $url := lower (trim (.Values.gateway.publicURL | default (printf "https://%s" .Values.ingress.host))) -}}
{{- if and .Values.ingress.enabled (hasPrefix "http://" $url) -}}
{{- $hosts := dict "gateway.publicURL" (urlParse $url).hostname "ingress.host" .Values.ingress.host -}}
{{- with .Values.vessel.baseDomain }}{{ $_ := set $hosts "vessel.baseDomain" . }}{{ end -}}
{{- range $what, $host := $hosts -}}
{{- $h := lower (trimSuffix "." $host) -}}
{{- if not (or (eq $h "localhost") (hasSuffix ".localhost" $h)) -}}
{{- fail (printf "gateway.publicURL is http:// with ingress on, which serves Poseidon unencrypted: %s must be localhost or end in .localhost (got %q); use https:// anywhere else" $what $host) -}}
{{- end -}}
{{- end -}}
http
{{- else -}}
https
{{- end -}}
{{- end -}}

{{- /* poseidon.envoyClass is the GatewayClass of one Envoy fleet, set up by the EnvoyProxy of the same name: (dict "root" . "name" …). */ -}}
{{- define "poseidon.envoyClass" -}}
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: {{ .name }}
  labels:
    {{- include "poseidon.labels" .root | nindent 4 }}
spec:
  controllerName: {{ .root.Values.ingress.envoy.controllerName }}
  parametersRef:
    group: gateway.envoyproxy.io
    kind: EnvoyProxy
    name: {{ .name }}
    namespace: {{ include "poseidon.namespace" .root }}
{{- end -}}

{{- /* poseidon.envoyProvider is an EnvoyProxy's spec.provider from a fleet's replicas, resources and service: (dict "root" . "fleet" …). */ -}}
{{- define "poseidon.envoyProvider" -}}
provider:
  type: Kubernetes
  kubernetes:
    envoyDeployment:
      replicas: {{ .fleet.replicas }}
      {{- with include "poseidon.podLabels" .root }}
      pod:
        labels:
          {{- . | nindent 10 }}
      {{- end }}
      container:
        resources:
          {{- toYaml .fleet.resources | nindent 10 }}
    envoyService:
      type: {{ .fleet.service.type }}
      {{- with .fleet.service.loadBalancerIP }}
      loadBalancerIP: {{ . | quote }}
      {{- end }}
      {{- with .fleet.service.annotations }}
      annotations:
        {{- toYaml . | nindent 8 }}
      {{- end }}
{{- end -}}

{{- /*
poseidon.tcpHost is where raw TCP exposures answer, empty while they are off. Browsers send a host's cookies to every
port, and a vessel holds the key of its *.<vessel>.<baseDomain> cert, so it must be no host that signs people in.
*/ -}}
{{- define "poseidon.tcpHost" -}}
{{- $tcp := .Values.ingress.envoy.tcp -}}
{{- if and .Values.ingress.enabled $tcp.enabled -}}
{{- $host := lower (trimSuffix "." $tcp.host) -}}
{{- if not $host }}{{ fail "ingress.envoy.tcp.host is required while ingress.envoy.tcp.enabled" }}{{ end -}}
{{- if not (and .Values.vessel.baseDomain (or .Values.vessel.sessionCertIssuer (eq (include "poseidon.sessionScheme" .) "http"))) }}{{ fail "ingress.envoy.tcp needs session hosts: set vessel.baseDomain and vessel.sessionCertIssuer" }}{{ end -}}
{{- if gt (add $tcp.firstPort $tcp.ports -1) 65535 }}{{ fail "ingress.envoy.tcp: firstPort + ports runs past 65535" }}{{ end -}}
{{- range list .Values.ingress.host .Values.vessel.baseDomain (urlParse (.Values.gateway.publicURL | default "")).hostname -}}
{{- $signedIn := lower (trimSuffix "." .) -}}
{{- if and $signedIn (or (eq $host $signedIn) (hasSuffix (printf ".%s" $signedIn) $host) (hasSuffix (printf ".%s" $host) $signedIn)) -}}
{{- fail (printf "ingress.envoy.tcp.host %q must not be, contain or sit under %q: browsers share that host's cookies with every port" $host $signedIn) -}}
{{- end -}}
{{- end -}}
{{- $host -}}
{{- end -}}
{{- end -}}

{{/* poseidon.authzWebhook is "true" when the roles and bindings admission webhook is on. */}}
{{- define "poseidon.authzWebhook" -}}
{{- $w := dig "webhook" dict (.Values.gateway.authz | default dict) -}}
{{- if and $w.certManagerIssuer $w.caBundle -}}
{{- fail "gateway.authz.webhook: set certManagerIssuer or caBundle, not both" -}}
{{- end -}}
{{- if or $w.certManagerIssuer $w.caBundle -}}true{{- end -}}
{{- end }}

{{- /* A Deployment's annotations with Reloader's (stakater/reloader, installed by the deployment) rolling it when a
ConfigMap its envFrom loads changes; names already in the configured key are kept. Module ConfigMaps come from sibling
charts, so no checksum here can see them. Usage: {{ include "poseidon.annotations" (list .Values.gateway.annotations $names) }} */ -}}
{{- define "poseidon.annotations" -}}
{{- $out := deepCopy (index . 0 | default dict) -}}
{{- $key := "configmap.reloader.stakater.com/reload" -}}
{{- $names := list -}}
{{- range concat (splitList "," (get $out $key | default "")) (index . 1) }}{{ $n := trim . }}{{ if and $n (not (has $n $names)) }}{{ $names = append $names $n }}{{ end }}{{ end -}}
{{- with $names }}{{ $_ := set $out $key (join "," (sortAlpha .)) }}{{ end -}}
{{- with $out }}{{ toYaml . }}{{ end -}}
{{- end -}}

{{- /* The ConfigMaps a list of env, envFrom and volume entries loads (configMapRef, valueFrom.configMapKeyRef,
configMap, projected.sources[].configMap), for poseidon.annotations. */ -}}
{{- define "poseidon.loadedConfigMaps" -}}
{{- $out := list -}}
{{- range . -}}
{{- with dig "configMapRef" "name" (dig "valueFrom" "configMapKeyRef" "name" (dig "configMap" "name" "" .) .) . }}{{ $out = append $out . }}{{ end -}}
{{- range (dig "projected" "sources" list .) }}{{ with dig "configMap" "name" "" . }}{{ $out = append $out . }}{{ end }}{{ end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}
