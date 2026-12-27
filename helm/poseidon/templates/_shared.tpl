{{- /* What core's chart shares with a chart that renders beside it from the same values: hack/gen-module-schema -helpers
prints this file for the other chart's templates/. A helper here reads a missing block without failing and falls back as
core does, so both charts name the same objects; poseidon.coreKey is for a key that has no fallback. */ -}}

{{- /* A core key the render needs, as text (a map or list as YAML). Usage:
  {{ include "poseidon.coreKey" (dict "root" . "key" "gateway.port") }} */ -}}
{{- define "poseidon.coreKey" -}}
{{- $v := .root.Values -}}
{{- range splitList "." .key }}{{ $v = index ($v | default dict) . }}{{ end -}}
{{- if or (kindIs "invalid" $v) (eq (toString $v) "") -}}
{{- fail (printf "%s: set it in the shared values file, or build the deployment with poseidon-build, which generates it from core's values" .key) -}}
{{- end -}}
{{- if or (kindIs "map" $v) (kindIs "slice" $v) }}{{ toYaml $v }}{{ else }}{{ include "poseidon.text" $v }}{{ end -}}
{{- end -}}

{{- /* A scalar as text, a whole number without an exponent. */ -}}
{{- define "poseidon.text" -}}
{{- if and (kindIs "float64" .) (eq (float64 (int64 .)) .) }}{{ int64 . }}{{ else }}{{ toString . }}{{ end -}}
{{- end -}}

{{- define "poseidon.namespace" -}}
{{ dig "namespace" "" (.Values.global | default dict) | default "poseidon" }}
{{- end -}}

{{- /* Where session pods run: sessions.namespace, else the gateway's own. */ -}}
{{- define "poseidon.sessionsNamespace" -}}
{{ dig "namespace" "" (.Values.sessions | default dict) | default (include "poseidon.namespace" .) }}
{{- end -}}

{{- /* The chart's version by its semver core alone: a "-<release>" suffix would relabel every object per deploy, and Flux's
OCIRepository appends "+<digest>", which is no valid label value. */ -}}
{{- define "poseidon.labels" -}}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: poseidon
helm.sh/chart: {{ .Chart.Name }}-{{ regexReplaceAll "[-+].*" .Chart.Version "" }}
{{- end -}}

{{- /* The labels every Poseidon pod carries, for pod templates only. */ -}}
{{- define "poseidon.podLabels" -}}
{{- with dig "podLabels" dict (.Values.global | default dict) }}
{{- toYaml . }}
{{- end }}
{{- end -}}

{{- define "poseidon.imagePullSecrets" -}}
{{- with dig "pullSecrets" list (.Values.images | default dict) }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{- /* The tag of an image the chart ships: its own, then global.imageTag, then the chart's appVersion. Usage:
  {{ include "poseidon.ownImageTag" (dict "root" $ "tag" .image.tag) }} */ -}}
{{- define "poseidon.ownImageTag" -}}
{{- $tag := .root.Chart.AppVersion -}}
{{- range $t := list (dig "imageTag" "" (.root.Values.global | default dict)) .tag -}}
{{- if and (not (kindIs "invalid" $t)) (ne (toString $t) "") }}{{ $tag = $t }}{{ end -}}
{{- end -}}
{{- include "poseidon.text" $tag -}}
{{- end -}}

{{- /* One of core's own images, as core's chart names it; a module's runs at the platform's tag. Usage:
  {{ include "poseidon.coreImage" (dict "root" . "key" "operator") }} */ -}}
{{- define "poseidon.coreImage" -}}
{{- $tag := include "poseidon.ownImageTag" (dict "root" .root "tag" (dig (ternary "platform" .key (eq .key "modules")) "tag" "" (.root.Values.images | default dict))) -}}
{{- printf "%s:%s" (include "poseidon.coreKey" (dict "root" .root "key" (printf "images.%s.repository" .key))) $tag -}}
{{- end -}}

{{- /* "true" when the ingress objects carry GKE's CRs and annotations. */ -}}
{{- define "poseidon.gkeIngress" -}}
{{- $provider := dig "provider" "generic" (.Values.ingress | default dict) -}}
{{- if not (has $provider (list "gke" "generic")) -}}
{{- fail (printf "ingress.provider must be gke or generic, got %q" $provider) -}}
{{- end -}}
{{- if eq $provider "gke" }}true{{ end -}}
{{- end -}}

{{- /* "true" when the deployment renders ExternalSecrets, "" when the cluster supplies plain Secrets. */ -}}
{{- define "poseidon.externalSecrets" -}}
{{- $mode := dig "mode" "external-secrets" (.Values.secrets | default dict) -}}
{{- if not (has $mode (list "external-secrets" "existing")) -}}
{{- fail (printf "secrets.mode must be external-secrets or existing, got %q" $mode) -}}
{{- end -}}
{{- if eq $mode "external-secrets" }}true{{ end -}}
{{- end -}}

{{- define "poseidon.secretStoreName" -}}
{{- dig "secretStore" "name" "" (.Values.secrets | default dict) | default "poseidon-secret-store" -}}
{{- end -}}

{{- define "poseidon.secretStoreKind" -}}
{{- dig "secretStore" "kind" "" (.Values.secrets | default dict) | default "SecretStore" -}}
{{- end -}}

{{- /* A duration ("500ms", "60s", "1m", or bare milliseconds) as the bare milliseconds the OTel SDK's *_INTERVAL
variables require. */ -}}
{{- define "poseidon.durationMillis" -}}
{{- $d := toString . | trim -}}
{{- if regexMatch "^[0-9]+$" $d -}}{{ $d }}
{{- else if regexMatch "^[0-9]+ms$" $d -}}{{ trimSuffix "ms" $d }}
{{- else if regexMatch "^[0-9]+s$" $d -}}{{ mul (trimSuffix "s" $d | atoi) 1000 }}
{{- else if regexMatch "^[0-9]+m$" $d -}}{{ mul (trimSuffix "m" $d | atoi) 60000 }}
{{- else -}}{{ fail (printf "observability.metrics.interval %q is not a duration like 60s, 1m, 500ms or 60000" $d) }}
{{- end -}}
{{- end -}}
