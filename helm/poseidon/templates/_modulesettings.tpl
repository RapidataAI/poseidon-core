{{- /* The value at a dotted path of a module's block (dict "module" "path"), as JSON under "v"; no "v" when it is unset:
absent, null, "" or []. */ -}}
{{- define "poseidon.moduleValue" -}}
{{- $v := .module -}}
{{- range splitList "." .path -}}
{{- if kindIs "map" $v }}{{ $v = get $v . }}{{ else }}{{ $v = "" }}{{ end -}}
{{- end -}}
{{- if or (kindIs "invalid" $v) (and (or (kindIs "string" $v) (kindIs "slice" $v)) (not $v)) }}{}{{ else }}{{ dict "v" $v | toJson }}{{ end -}}
{{- end -}}

{{- /* The env entries core renders from a module's block (dict "id" "module" "settings"), as JSON. settings is its part
of a module-settings.yaml: variable → {path, kind, min, max, secretRef: {name, key, keyPath, optional}}. */ -}}
{{- define "poseidon.settingsEnv" -}}
{{- $id := .id -}}
{{- $module := .module -}}
{{- $out := list -}}
{{- $types := dict "string" "string" "url" "string" "duration" "string" "bool" "boolean" "int" "integer" "list" (list "array" "string") "json" (list "object" "array") -}}
{{- range $env, $s := .settings -}}
{{- if $s.secretRef -}}
{{- $ref := $s.secretRef -}}
{{- $name := include "poseidon.moduleValue" (dict "module" $module "path" $ref.name) | fromJson -}}
{{- if hasKey $name "v" -}}
{{- $key := $ref.key -}}
{{- with $ref.keyPath -}}
{{- $key = (include "poseidon.moduleValue" (dict "module" $module "path" .) | fromJson).v -}}
{{- if not $key }}{{ fail (printf "modules.%s.%s is required once modules.%s.%s is set" $id . $id $ref.name) }}{{ end -}}
{{- end -}}
{{- range list (list $ref.name $name.v) (list ($ref.keyPath | default "key") $key) -}}
{{- include "poseidon.checkHookValue" (dict "at" (printf "modules.%s" $id) "path" (first .) "v" (last .) "s" (dict "type" "string")) -}}
{{- end -}}
{{- $keyRef := dict "name" $name.v "key" $key -}}
{{- if $ref.optional }}{{ $_ := set $keyRef "optional" true }}{{ end -}}
{{- $out = append $out (dict "name" $env "valueFrom" (dict "secretKeyRef" $keyRef)) -}}
{{- end -}}
{{- else -}}
{{- $got := include "poseidon.moduleValue" (dict "module" $module "path" $s.path) | fromJson -}}
{{- if hasKey $got "v" -}}
{{- $v := $got.v -}}
{{- $schema := dict "type" (get $types $s.kind) -}}
{{- if eq $s.kind "list" }}{{ $_ := set $schema "items" (dict "type" "string") }}{{ end -}}
{{- include "poseidon.checkHookValue" (dict "at" (printf "modules.%s" $id) "path" $s.path "v" $v "s" $schema) -}}
{{- if eq $s.kind "int" }}{{ $v = int64 $v | toString -}}
{{- else if and (eq $s.kind "list") (kindIs "slice" $v) }}{{ $v = join "," $v -}}
{{- else if eq $s.kind "json" }}{{ $v = toJson $v -}}
{{- end -}}
{{- /* Kubernetes expands $(NAME) in an env value, and $$ is its escape. */ -}}
{{- $out = append $out (dict "name" $env "value" (toString $v | replace "$" "$$")) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{- /* One env list from several (a list of dict "at" "env"), as JSON: an entry two of them share renders once, and one
variable with two values fails the render. */ -}}
{{- define "poseidon.mergeEnv" -}}
{{- $out := list -}}
{{- $seen := dict -}}
{{- range $part := . -}}
{{- range $e := $part.env -}}
{{- $had := get $seen $e.name -}}
{{- if not $had -}}
{{- $_ := set $seen $e.name (dict "at" $part.at "entry" $e) -}}
{{- $out = append $out $e -}}
{{- else if ne (toJson $had.entry) (toJson $e) -}}
{{- fail (printf "%s has two values, one in %s and one in %s: remove one" $e.name $had.at $part.at) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}
