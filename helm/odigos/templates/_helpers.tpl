{{- define "utils.imagePrefix" -}}
{{- $odigosRegistry := "registry.odigos.io" -}}
{{- $redHatRegistry := "registry.connect.redhat.com/odigos" -}}
{{- if $.Values.imagePrefix -}}
    {{- $.Values.imagePrefix -}}
{{- else if $.Values.openshift.enabled -}}
    {{- $redHatRegistry -}}
{{- else -}}
    {{- $odigosRegistry -}}
{{- end -}}
{{- end -}}

{{- define "odigos.onPremToken" -}}
{{- if .Values.onPremToken -}}
{{- .Values.onPremToken -}}
{{- else -}}
{{- $sec := lookup "v1" "Secret" .Release.Namespace "odigos-pro" -}}
{{- if $sec -}}
{{- if index $sec.data "odigos-onprem-token" -}}
{{- index $sec.data "odigos-onprem-token" | b64dec -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "odigos.enterpriseRegistryPullSecretName" -}}
odigos-enterprise-registry
{{- end -}}

{{- define "odigos.createEnterpriseRegistryPullSecret" -}}
{{- if and (include "odigos.usesOdigosRegistry" .) (include "odigos.onPremToken" .) (not (.Values.externalOnpremPullSecret | default false)) -}}
true
{{- end -}}
{{- end -}}

{{- define "odigos.usesOdigosRegistry" -}}
{{- if eq (include "utils.imagePrefix" .) "registry.odigos.io" -}}
true
{{- end -}}
{{- end -}}

{{- define "odigos.enterpriseRegistryPullSecretToMount" -}}
{{- if include "odigos.usesOdigosRegistry" . -}}
{{- include "odigos.enterpriseRegistryPullSecretName" . -}}
{{- end -}}
{{- end -}}

{{- define "odigos.validateEnterpriseRegistryPullSecrets" -}}
{{- if and (include "odigos.secretExists" .) (include "odigos.usesOdigosRegistry" .) (not (include "odigos.onPremToken" .)) (not (.Values.externalOnpremPullSecret | default false)) -}}
{{- fail "Odigos images pull from registry.odigos.io but no on-prem token is available to the chart. Set onPremToken, set externalOnpremPullSecret to true when providing odigos-enterprise-registry externally, or ensure the odigos-pro secret exists in the release namespace before install/upgrade." -}}
{{- end -}}
{{- end -}}

{{- define "odigos.enterpriseRegistryDockerConfigJson" -}}
{{- $token := include "odigos.onPremToken" . -}}
{{- $auth := printf "odigos:%s" $token | b64enc -}}
{{- dict "auths" (dict "registry.odigos.io" (dict "username" "odigos" "password" $token "auth" $auth)) | toJson -}}
{{- end -}}

{{- define "utils.imageName" -}}
{{- /* Check for component-specific image override in .Values.images.<component> */ -}}
{{- $images := $.Values.images | default dict -}}
{{- $componentImage := get $images .Component -}}
{{- if $componentImage -}}
  {{- $componentImage -}}
{{- else -}}
  {{- $certified := $.Values.openshift.enabled }}
  {{- if hasKey $.Values.openshift "certifiedImageTags" }}
    {{- $certified = $.Values.openshift.certifiedImageTags }}
  {{- end }}
  {{- $prefix := include "utils.imagePrefix" . -}}
  {{- printf "%s/odigos-%s%s:%s" $prefix .Component (ternary "-rhel-certified" "" (and $.Values.openshift.enabled $certified)) .Tag }}
{{- end -}}
{{- end -}}
{{/*
Returns "true" if any userInstrumentationEnvs.language is enabled or has env vars
*/}}
{{- define "utils.shouldRenderUserInstrumentationEnvs" -}}
  {{- $languages := .Values.userInstrumentationEnvs.languages | default dict }}
  {{- $shouldRender := false }}
  {{- range $lang, $config := $languages }}
    {{- if or $config.enabled $config.env }}
      {{- $shouldRender = true }}
    {{- end }}
  {{- end }}
  {{- print $shouldRender }}
{{- end }}

{{- define "odigos.secretExists" -}}
  {{- $sec   := lookup "v1" "Secret" .Release.Namespace "odigos-pro" -}}
  {{- $token := default "" .Values.onPremToken -}}
  {{- $externalSecret := .Values.externalOnpremTokenSecret | default false -}}
  {{- if or $sec (ne $token "") $externalSecret -}}
true
  {{- end -}}
{{- end -}}


{{/*
  Return cleaned Kubernetes version, keeping leading 'v', removing vendor suffix like -eks-...
  */}}
  {{- define "utils.cleanKubeVersion" -}}
  {{- regexReplaceAll "-.*" .Capabilities.KubeVersion.Version "" -}}
  {{- end }}

{{- define "odigos.odiglet.resolvedResources" -}}
{{- $defaults := dict "cpu" "500m" "memory" "512Mi" -}}
{{- $resources := deepCopy (.Values.odiglet.resources | default dict) -}}

{{- $requests := get $resources "requests" | default dict -}}
{{- $limits := get $resources "limits" | default dict -}}

{{- if and (empty $limits) (not (empty $requests)) -}}
  {{- $_ := set $resources "limits" $requests -}}

{{- else if and (empty $requests) (not (empty $limits)) -}}
  {{- $_ := set $resources "requests" $limits -}}

{{- else if and (empty $limits) (empty $requests) -}}
  {{- $sizingYaml := include "odigos.odiglet.sizing.resources" . -}}
  {{- $sizing := $sizingYaml | fromYaml -}}
  {{- if $sizing }}
    {{- $_ := set $resources "limits" $sizing -}}
    {{- $_ := set $resources "requests" $sizing -}}
  {{- else }}
    {{- $_ := set $resources "limits" $defaults -}}
    {{- $_ := set $resources "requests" $defaults -}}
  {{- end }}
{{- end }}

{{- toYaml $resources -}}
{{- end }}


{{- define "odigos.gomemlimitFromResources" -}}
{{- $resources := .Resources | default dict -}}
{{- $limits := get $resources "limits" -}}
{{- $requests := get $resources "requests" -}}

{{- $raw := (get $limits "memory") | default (get $requests "memory") -}}
{{- $number := regexFind "^[0-9]+" $raw -}}
{{- $unit := regexFind "[a-zA-Z]+$" $raw -}}

{{- if and $number $unit }}
  {{- $num := int $number -}}
  {{- if eq $unit "Ki" -}}
    {{- $num = div $num 1024 -}}
  {{- else if eq $unit "Gi" -}}
    {{- $num = mul $num 1024 -}}
  {{- else if eq $unit "Ti" -}}
    {{- $num = mul $num 1048576 -}}
  {{- else if ne $unit "Mi" -}}
    {{- fail (printf "Unsupported memory unit %q in %q for GOMEMLIMIT: use Ki, Mi, Gi, or Ti" $unit $raw) -}}
  {{- end -}}
  {{- $val := div (mul $num 80) 100 -}}
  {{- printf "%dMiB" $val -}}
{{- else }}
   {{- fail (printf "Invalid memory limit format for GOMEMLIMIT: %q" $raw) -}}
{{- end }}
{{- end }}

{{/*
  Odiglet-specific GOMEMLIMIT: odiglet allocates significant memory for eBPF maps
  which live outside the Go heap. The Go runtime is unaware of this memory, so we
  use a lower GOMEMLIMIT percentage (default 60%) for memory limits >= 500Mi to
  leave enough headroom for eBPF allocations. Below 500Mi the standard 80% is used.
*/}}
{{- define "odigos.odiglet.gomemlimit" -}}
{{- $resources := include "odigos.odiglet.resolvedResources" . | fromYaml -}}
{{- $limits := get $resources "limits" -}}
{{- $requests := get $resources "requests" -}}

{{- $raw := (get $limits "memory") | default (get $requests "memory") -}}
{{- $number := regexFind "^[0-9]+" $raw -}}
{{- $unit := regexFind "[a-zA-Z]+$" $raw -}}

{{- if and $number $unit }}
  {{- $num := int $number -}}
  {{- if eq $unit "Ki" -}}
    {{- $num = div $num 1024 -}}
  {{- else if eq $unit "Gi" -}}
    {{- $num = mul $num 1024 -}}
  {{- else if eq $unit "Ti" -}}
    {{- $num = mul $num 1048576 -}}
  {{- else if ne $unit "Mi" -}}
    {{- fail (printf "Unsupported memory unit %q in %q for GOMEMLIMIT: use Ki, Mi, Gi, or Ti" $unit $raw) -}}
  {{- end -}}
  {{- $pct := 80 -}}
  {{- if ge $num 500 -}}
    {{- $pct = int (default 60 .Values.odiglet.odiglet.goMemLimitPercentage) -}}
  {{- end -}}
  {{- $val := div (mul $num $pct) 100 -}}
  {{- printf "%dMiB" $val -}}
{{- else }}
  {{- fail (printf "Invalid memory limit format for GOMEMLIMIT: %q" $raw) -}}
{{- end }}
{{- end }}

{{/* Returns "true" when UI requires write permissions (non-readonly UI or central backend set) */}}
{{- define "odigos.ui.requiresWritePermissions" -}}
  {{- if or (ne .Values.ui.uiMode "readonly") (ne .Values.centralProxy.centralBackendURL "") -}}
true
  {{- end -}}
{{- end -}}

{{- define "odigos.odiglet.sizing.resources" -}}
{{- $s := default "size_m" .Values.ResourceSizePreset -}}
{{- $sizes := dict
  "size_s" (dict "cpu" "150m" "memory" "300Mi")
  "size_m" (dict "cpu" "500m" "memory" "500Mi")
  "size_l" (dict "cpu" "750m" "memory" "750Mi")
  "size_xl" (dict "cpu" "1000m" "memory" "1024Mi")
-}}
{{- with (get $sizes $s) -}}
{{ toYaml . }}
{{- end -}}
{{- end }}

{{/* Comma-join pull secret names for CLI args */}}
{{- define "odigos.joinPullSecrets" -}}
{{- if .Values.imagePullSecrets -}}
{{- join "," .Values.imagePullSecrets -}}
{{- end -}}
{{- end }}

{{/* Render imagePullSecrets, including the on-prem registry pull secret when pulling from registry.odigos.io. */}}
{{- define "odigos.renderPullSecrets" -}}
{{- $enterpriseSecret := include "odigos.enterpriseRegistryPullSecretToMount" . -}}
{{- if or .Values.imagePullSecrets $enterpriseSecret }}
imagePullSecrets:
{{- range .Values.imagePullSecrets }}
  - name: {{ . | quote }}
{{- end }}
{{- if $enterpriseSecret }}
  - name: {{ $enterpriseSecret | quote }}
{{- end }}
{{- end }}
{{- end }}

{{/* Returns "true" when k8sClusterMetrics.enabled or the deprecated clusterMetricsEnabled is true, "false" otherwise. */}}
{{- define "odigos.k8sClusterMetrics.enabled" -}}
{{- $k8sClusterMetrics := .Values.collectorGateway.k8sClusterMetrics | default dict -}}
{{- if or $k8sClusterMetrics.enabled .Values.collectorGateway.clusterMetricsEnabled -}}
true
{{- else -}}
false
{{- end -}}
{{- end }}

{{/* Returns true when URL templatization live traffic learning is enabled. */}}
{{- define "cardinalityControl.urlTemplatization.liveTrafficLearning.enabled" -}}
{{- and .Values.cardinalityControl .Values.cardinalityControl.urlTemplatization .Values.cardinalityControl.urlTemplatization.liveTrafficLearning .Values.cardinalityControl.urlTemplatization.liveTrafficLearning.enabled -}}
{{- end }}

{{/* Fail install/upgrade when automaticRules.enabled is set without liveTrafficLearning.enabled. */}}
{{- define "cardinalityControl.urlTemplatization.liveTrafficLearning.validate" -}}
{{- $ltl := dict -}}
{{- if and .Values.cardinalityControl .Values.cardinalityControl.urlTemplatization .Values.cardinalityControl.urlTemplatization.liveTrafficLearning -}}
{{- $ltl = .Values.cardinalityControl.urlTemplatization.liveTrafficLearning -}}
{{- end -}}
{{- $automaticRules := get $ltl "automaticRules" | default dict -}}
{{- if and (get $automaticRules "enabled") (not (get $ltl "enabled")) -}}
{{- fail "cardinalityControl.urlTemplatization.liveTrafficLearning.automaticRules.enabled requires cardinalityControl.urlTemplatization.liveTrafficLearning.enabled to be true." -}}
{{- end -}}
{{- end }}

{{/* Returns true when interrogation is enabled (insights.interrogation.enabled). */}}
{{- define "odigos.interrogationEnabled" -}}
{{- if .Values.insights.interrogation.enabled -}}
true
{{- end -}}
{{- end -}}

{{/*
  Fail install/upgrade when interrogation is on and insights is not enabled,
  or when profiles explicitly omits "insights". Unset profiles get "insights"
  added in odigos-configuration-cm.yaml.
*/}}
{{- define "odigos.validateInterrogationDeps" -}}
{{- if include "odigos.interrogationEnabled" . -}}
{{- if not .Values.insights.enabled -}}
{{- fail "insights.interrogation.enabled=true requires insights, but insights.enabled is not true. Set insights.enabled=true, or disable interrogation." -}}
{{- end -}}
{{- $profiles := .Values.profiles -}}
{{- if and (kindIs "slice" $profiles) $profiles (not (has "insights" $profiles)) -}}
{{- fail (printf "insights.interrogation.enabled=true requires the insights profile. profiles is set to %v, which does not include \"insights\". Omit profiles (defaults to [insights]) or add \"insights\" to the list." $profiles) -}}
{{- end -}}
{{- $model := .Values.insights.interrogation.model -}}
{{- /* The default model name is an OpenAI model. */ -}}
{{- if and $model.provider (ne $model.provider "openai") (not $model.name) -}}
{{- fail (printf "insights.interrogation.model.provider=%s requires insights.interrogation.model.name." $model.provider) -}}
{{- end -}}
{{- if and $model.apiBase (not $model.name) -}}
{{- fail "insights.interrogation.model.apiBase requires insights.interrogation.model.name, the model that endpoint serves." -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
  Provider API key the chart stores in Secret odigos-litellm: model.apiKey,
  else, for a provider (no apiBase, which must not get a provider's key),
  the key an earlier install stored. Empty with model.existingSecret.
*/}}
{{- define "odigos.interrogationStoredApiKey" -}}
{{- $model := .Values.insights.interrogation.model -}}
{{- if not $model.existingSecret -}}
{{- if $model.apiKey -}}
{{- $model.apiKey -}}
{{- else if not $model.apiBase -}}
{{- $existing := lookup "v1" "Secret" .Release.Namespace "odigos-litellm" -}}
{{- if and $existing $existing.data (index $existing.data "upstream-api-key") -}}
{{- index $existing.data "upstream-api-key" | b64dec -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
  Interrogation has a model when the chart is given a provider key or a BYO
  endpoint, or an earlier install stored a provider key.
*/}}
{{- define "odigos.interrogationModelConfigured" -}}
{{- $model := .Values.insights.interrogation.model -}}
{{- if or $model.existingSecret $model.apiBase (include "odigos.interrogationStoredApiKey" .) -}}
true
{{- end -}}
{{- end -}}

{{/*
  Returns true when the bundled LiteLLM (odigos-litellm) is deployed: with
  interrogation and a model. Without one interrogation calls no model.
*/}}
{{- define "odigos.litellmEnabled" -}}
{{- if and (include "odigos.interrogationEnabled" .) (include "odigos.interrogationModelConfigured" .) -}}
true
{{- end -}}
{{- end -}}

{{/*
  Master key insights uses to call odigos-litellm, when the chart generates
  it. Same lifecycle as the insights database password
  (insights/database/secret.yaml): generated on first install, reused from
  the live Secret on upgrade, and regenerated on every `helm template` render,
  where lookup returns empty.
*/}}
{{- define "odigos.litellmGeneratedMasterKey" -}}
{{- $litellm := .Values.insights.interrogation.litellm -}}
{{- /* Kept in .Values so the Secret and the checksum annotations of one render agree. */ -}}
{{- if not (hasKey $litellm "generatedMasterKey") -}}
{{- $existing := lookup "v1" "Secret" .Release.Namespace "odigos-litellm" -}}
{{- if and $existing $existing.data (index $existing.data "master-key") -}}
{{- $_ := set $litellm "generatedMasterKey" (index $existing.data "master-key" | b64dec) -}}
{{- else -}}
{{- $_ := set $litellm "generatedMasterKey" (randAlphaNum 24) -}}
{{- end -}}
{{- end -}}
{{- $litellm.generatedMasterKey -}}
{{- end -}}

{{/*
  Secret name and key holding the LiteLLM master key.
*/}}
{{- define "odigos.litellmMasterKeySecretName" -}}
{{- .Values.insights.interrogation.litellm.masterKey.existingSecret | default "odigos-litellm" -}}
{{- end -}}

{{- define "odigos.litellmMasterKeySecretKey" -}}
{{- if .Values.insights.interrogation.litellm.masterKey.existingSecret -}}
{{- .Values.insights.interrogation.litellm.masterKey.existingSecretKey | default "master-key" -}}
{{- else -}}
master-key
{{- end -}}
{{- end -}}

{{/* LiteLLM upstream provider: model.provider. */}}
{{- define "odigos.interrogationModelProvider" -}}
{{- .Values.insights.interrogation.model.provider | default "openai" -}}
{{- end -}}

{{/* LiteLLM upstream model name: model.name. */}}
{{- define "odigos.interrogationModelName" -}}
{{- .Values.insights.interrogation.model.name | default "gpt-5.4-mini" -}}
{{- end -}}

{{/* Optional LiteLLM api_base: model.apiBase. */}}
{{- define "odigos.interrogationApiBase" -}}
{{- if .Values.insights.interrogation.model.apiBase -}}
{{- .Values.insights.interrogation.model.apiBase | trimSuffix "/" -}}
{{- end -}}
{{- end -}}

{{/* Returns true when the shared cache DB should be deployed (any consuming feature enabled). */}}
{{- define "cacheDb.enabled" -}}
{{- $ltl := eq (include "cardinalityControl.urlTemplatization.liveTrafficLearning.enabled" .) "true" -}}
{{- $interrogation := include "odigos.interrogationEnabled" . -}}
{{- if or $ltl $interrogation -}}
true
{{- end -}}
{{- end }}

{{/*
  Soft memory cap for the cache process. User override, else ~85% of the
  memory limit (Mi → mb) to leave process overhead headroom.
*/}}
{{- define "cacheDb.resolvedMaxmemory" -}}
{{- $cacheDb := .Values.cacheDb | default dict -}}
{{- if get $cacheDb "maxmemory" -}}
{{- get $cacheDb "maxmemory" -}}
{{- else -}}
{{- $resources := get $cacheDb "resources" | default dict -}}
{{- $raw := (get (get $resources "limits" | default dict) "memory") | default (get (get $resources "requests" | default dict) "memory") -}}
{{- $number := regexFind "^[0-9]+" ($raw | toString) -}}
{{- $unit := regexFind "[a-zA-Z]+$" ($raw | toString) -}}
{{- $num := int $number -}}
{{- if eq $unit "Ki" -}}
  {{- $num = div $num 1024 -}}
{{- else if eq $unit "Gi" -}}
  {{- $num = mul $num 1024 -}}
{{- else if eq $unit "Ti" -}}
  {{- $num = mul $num 1048576 -}}
{{- else if and (ne $unit "Mi") (ne $unit "") -}}
  {{- fail (printf "Unsupported memory unit %q in cacheDb resources for maxmemory derivation" $unit) -}}
{{- end -}}
{{- printf "%dmb" (div (mul $num 85) 100) -}}
{{- end -}}
{{- end }}

{{/*
Insights database provider: bundled (default) or external. A future "cnpg"
value will render an operator-managed HA Postgres.
*/}}
{{- define "insights.database.provider" -}}
{{- .Values.insights.database.provider | default "bundled" -}}
{{- end -}}

{{/*
True when the chart runs the bundled single-replica Postgres.
*/}}
{{- define "insights.database.bundled" -}}
{{- if eq (include "insights.database.provider" .) "bundled" -}}
true
{{- end -}}
{{- end -}}

{{/*
True when an external Postgres is referenced through an existing Secret (the
chart then renders no DSN Secret of its own).
*/}}
{{- define "insights.database.usesExistingSecret" -}}
{{- if and (eq (include "insights.database.provider" .) "external") .Values.insights.database.external.existingSecret -}}
true
{{- end -}}
{{- end -}}

{{/*
Secret name and key holding the Insights Postgres connection URI.
*/}}
{{- define "insights.database.dsnSecretName" -}}
{{- if include "insights.database.usesExistingSecret" . -}}
{{- .Values.insights.database.external.existingSecret -}}
{{- else -}}
odigos-insights-db
{{- end -}}
{{- end -}}

{{- define "insights.database.dsnSecretKey" -}}
{{- if include "insights.database.usesExistingSecret" . -}}
{{- .Values.insights.database.external.existingSecretKey | default "dsn" -}}
{{- else -}}
dsn
{{- end -}}
{{- end -}}
