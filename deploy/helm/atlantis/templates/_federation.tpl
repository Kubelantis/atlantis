{{/*
Checks the installation map with the server's rules, as far as templates can.
They can't tell whether different owned_dirs expressions overlap, or could
never match. For that, run `atlantis validate-instances`; the server also
refuses to start.
Fails with every problem found, or renders nothing.
*/}}
{{- define "atlantis.validateFederation" -}}
{{- $federation := .Values.federation -}}
{{- $config := fromYaml .Values.repoConfig -}}
{{- if hasKey $config "instance" -}}
{{- fail "set federation.instance instead of instance in repoConfig" -}}
{{- end -}}
{{- if and (not $federation.instance) $federation.installationMap -}}
{{- fail "federation.installationMap needs federation.instance: without it, this server would act on every directory" -}}
{{- end -}}
{{- if $federation.instance -}}
{{- if not (kindIs "string" $federation.installationMap) -}}
{{- fail "federation.installationMap must be text: pass the file with --set-file federation.installationMap=installation.yaml" -}}
{{- end -}}
{{- if not $federation.installationMap -}}
{{- fail "federation.instance needs federation.installationMap: pass the file with --set-file federation.installationMap=installation.yaml" -}}
{{- end -}}
{{- $map := fromYaml $federation.installationMap -}}
{{- if hasKey $map "Error" -}}
{{- fail (printf "federation.installationMap: %s" $map.Error) -}}
{{- end -}}
{{- $errors := list -}}
{{- $name := "^[a-z0-9]+(-[a-z0-9]+)*$" -}}
{{- $instances := default dict $map.instances -}}
{{- range $key := keys $map | sortAlpha -}}
{{- if not (has $key (list "shared_command" "default_instance" "automerge" "instances")) -}}
{{- $errors = append $errors (printf "unknown key %q" $key) -}}
{{- end -}}
{{- end -}}
{{- if not $map.default_instance -}}
{{- $errors = append $errors "default_instance is required" -}}
{{- else if not (hasKey $instances $map.default_instance) -}}
{{- $errors = append $errors (printf "default_instance %q is not in instances" $map.default_instance) -}}
{{- end -}}
{{- if not (hasKey $instances $federation.instance) -}}
{{- $errors = append $errors (printf "federation.instance %q is not in instances, which has %s" $federation.instance (keys $instances | sortAlpha | join ", ")) -}}
{{- end -}}
{{- with $map.shared_command -}}
{{- if or (not (regexMatch $name .)) (has . (list "run" "terraform")) -}}
{{- $errors = append $errors (printf "shared_command %q isn't allowed" .) -}}
{{- end -}}
{{- end -}}
{{- with $map.automerge -}}
{{- if not (kindIs "map" .) -}}
{{- $errors = append $errors "automerge must have the keys enabled, method and disable_label" -}}
{{- else -}}
{{- range $field := keys . | sortAlpha -}}
{{- if not (has $field (list "enabled" "method" "disable_label")) -}}
{{- $errors = append $errors (printf "automerge: unknown key %q" $field) -}}
{{- end -}}
{{- end -}}
{{- if and .method (not (has .method (list "merge" "rebase" "squash"))) -}}
{{- $errors = append $errors (printf "automerge: method %q must be one of merge, rebase, squash" (toString .method)) -}}
{{- end -}}
{{- if and (not .enabled) (or .method .disable_label) -}}
{{- $errors = append $errors "automerge: method and disable_label need enabled: true" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $used := dict -}}
{{- range $key := keys $instances | sortAlpha -}}
{{- $entry := default dict (get $instances $key) -}}
{{- $isDefault := eq $key (toString $map.default_instance) -}}
{{- $prefix := printf "instance %q:" $key -}}
{{- range $field := keys $entry | sortAlpha -}}
{{- if not (has $field (list "owned_dirs" "bot" "user" "executable_name" "vcs_status_name" "address")) -}}
{{- $errors = append $errors (printf "%s unknown key %q" $prefix $field) -}}
{{- end -}}
{{- end -}}
{{- if not (regexMatch $name $key) -}}
{{- $errors = append $errors (printf "%s name must be lowercase letters, digits and single hyphens" $prefix) -}}
{{- end -}}
{{- $bot := $entry.bot | default "" | toString | trim | lower | trimSuffix "[bot]" -}}
{{- $user := $entry.user | default "" | toString | trim | lower -}}
{{- if not (or $bot $user) -}}
{{- $errors = append $errors (printf "%s bot is required, or user for an instance with a token" $prefix) -}}
{{- else if and $bot $user -}}
{{- $errors = append $errors (printf "%s bot and user can't both be set" $prefix) -}}
{{- else if and $bot (not (regexMatch $name $bot)) -}}
{{- $errors = append $errors (printf "%s bot %q is not a GitHub App slug" $prefix $bot) -}}
{{- else if and $user (not (regexMatch "^[a-z0-9][a-z0-9_-]*$" $user)) -}}
{{- $errors = append $errors (printf "%s user %q is not a GitHub username" $prefix $user) -}}
{{- end -}}
{{- $command := default (printf "atlantis-%s" $key) $entry.executable_name -}}
{{- if or (not (regexMatch $name $command)) (has $command (list "run" "terraform")) -}}
{{- $errors = append $errors (printf "%s executable_name %q isn't allowed" $prefix $command) -}}
{{- end -}}
{{- if eq $command (default "" $map.shared_command) -}}
{{- $errors = append $errors (printf "%s command %q is the shared_command" $prefix $command) -}}
{{- end -}}
{{- $status := default (printf "atlantis-%s" $key) $entry.vcs_status_name -}}
{{- if not (regexMatch "^[A-Za-z0-9._-]+$" $status) -}}
{{- $errors = append $errors (printf "%s vcs_status_name %q isn't allowed" $prefix $status) -}}
{{- end -}}
{{- $claims := list (list "bot or user" (default $bot $user)) (list "command" $command) (list "commit status name" (lower $status)) -}}
{{- range $entry.owned_dirs -}}
{{- /* Fails if the expression is invalid. */ -}}
{{- $_ := mustRegexMatch (toString .) "" -}}
{{- $claims = append $claims (list "owned_dirs" (toString .)) -}}
{{- end -}}
{{- range $claim := $claims -}}
{{- $id := join "\n" $claim -}}
{{- if and (index $claim 1) (hasKey $used $id) (ne (get $used $id) $key) -}}
{{- $errors = append $errors (printf "instances %q and %q have the same %s %q" (get $used $id) $key (index $claim 0) (index $claim 1)) -}}
{{- end -}}
{{- $_ := set $used $id $key -}}
{{- end -}}
{{- if and (not $entry.owned_dirs) (not $isDefault) -}}
{{- $errors = append $errors (printf "%s owned_dirs is required, except for the default instance" $prefix) -}}
{{- end -}}
{{- if $entry.address -}}
{{- $errors = append $errors (printf "%s address isn't supported yet" $prefix) -}}
{{- end -}}
{{- end -}}
{{- if $errors -}}
{{- fail (printf "federation.installationMap:\n- %s" (join "\n- " $errors)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
