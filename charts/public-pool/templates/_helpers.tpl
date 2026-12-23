{{/*
Public Pool chart helpers.
Names, labels, role checks, and image references. No `lookup` is used
anywhere in this chart (charts are often rendered with `helm template`, e.g. by
Argo CD); runtime preflight replaces install-time detection. See ADR-0010.
*/}}

{{- define "public-pool.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "public-pool.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "public-pool.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Namespace for hub/agent components. */}}
{{- define "public-pool.systemNamespace" -}}
{{- default .Release.Namespace .Values.namespaces.system -}}
{{- end -}}

{{- define "public-pool.selectorLabels" -}}
app.kubernetes.io/name: {{ include "public-pool.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "public-pool.labels" -}}
helm.sh/chart: {{ include "public-pool.chart" . }}
{{ include "public-pool.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: public-pool
public-pool.io/role: {{ .Values.role | replace "+" "-" | quote }}
{{- with .Values.global.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{- define "public-pool.annotations" -}}
{{- with .Values.global.commonAnnotations }}
{{- toYaml . }}
{{- end }}
{{- end -}}

{{/* Role checks: return "true" or "". Use with `if include ...`. */}}
{{- define "public-pool.isHub" -}}
{{- if or (eq .Values.role "hub") (eq .Values.role "hub+site") -}}true{{- end -}}
{{- end -}}

{{- define "public-pool.isSite" -}}
{{- if or (eq .Values.role "site") (eq .Values.role "hub+site") -}}true{{- end -}}
{{- end -}}

{{/* Site name: engine.site.name, else global.clusterName. */}}
{{- define "public-pool.siteName" -}}
{{- default .Values.global.clusterName .Values.engine.site.name -}}
{{- end -}}

{{/*
Image reference.
Usage: {{ include "public-pool.image" (dict "img" .Values.images.agent "root" $) }}
- global.imageRegistry replaces the registry host of the repository (or is
  prefixed when the repository has no registry host).
- digest wins over tag; empty tag means .Chart.AppVersion. Never `latest`
  (also rejected by values.schema.json).
*/}}
{{- define "public-pool.image" -}}
{{- $root := .root -}}
{{- $repo := .img.repository -}}
{{- with $root.Values.global.imageRegistry -}}
{{- $parts := splitList "/" $repo -}}
{{- $first := first $parts -}}
{{- if or (contains "." $first) (contains ":" $first) (eq $first "localhost") -}}
{{- $repo = printf "%s/%s" . (rest $parts | join "/") -}}
{{- else -}}
{{- $repo = printf "%s/%s" . $repo -}}
{{- end -}}
{{- end -}}
{{- $tag := default $root.Chart.AppVersion .img.tag -}}
{{- if eq $tag "latest" -}}
{{- fail "image tag 'latest' is not allowed; pin a version or digest" -}}
{{- end -}}
{{- if .img.digest -}}
{{- printf "%s@%s" $repo .img.digest -}}
{{- else -}}
{{- printf "%s:%s" $repo $tag -}}
{{- end -}}
{{- end -}}

{{- /*
The site's own templates (ADR-0034), as JSON: a `desktop` template with no
image runs this release's desktop image (images.desktop).
*/ -}}
{{- define "public-pool.siteTemplates" -}}
{{- $out := list -}}
{{- range .Values.publicPool.sessions.templates | default list -}}
{{- $t := deepCopy . -}}
{{- if and (eq (toString $t.kind) "desktop") (empty $t.image) -}}
{{- $_ := set $t "image" (include "public-pool.image" (dict "root" $ "img" $.Values.images.desktop)) -}}
{{- end -}}
{{- $out = append $out $t -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/* Where the site's machines run (templates/site/machines.yaml, ADR-0041). */}}
{{- define "public-pool.machinesNamespace" -}}
{{- printf "%s-machines" (include "public-pool.systemNamespace" . | trunc 54 | trimSuffix "-") -}}
{{- end -}}

{{- define "public-pool.imagePullSecrets" -}}
{{- with .Values.global.imagePullSecrets }}
imagePullSecrets:
{{- range . }}
{{- if kindIs "string" . }}
  - name: {{ . }}
{{- else }}
  - name: {{ .name }}
{{- end }}
{{- end }}
{{- end }}
{{- end -}}

{{/* Restricted-PSS-compatible pod and container security contexts. */}}
{{- define "public-pool.podSecurityContext" -}}
runAsNonRoot: true
seccompProfile:
  type: RuntimeDefault
{{- end -}}

{{- define "public-pool.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: ["ALL"]
{{- end -}}

{{/* Scheduling block for a component: hub | agent | sessions. */}}
{{- define "public-pool.scheduling" -}}
{{- $s := index .root.Values.platform.scheduling .component | default dict -}}
{{- with $s.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with $s.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with $s.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with $s.priorityClassName }}
priorityClassName: {{ . }}
{{- end }}
{{- with $s.topologySpreadConstraints }}
topologySpreadConstraints:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{/* With several replicas, prefer different nodes, unless the pool sets its own
spread for the component. */}}
{{- define "public-pool.spread" -}}
{{- $s := index .root.Values.platform.scheduling .component | default dict -}}
{{- if and (gt (int .root.Values.engine.hub.replicas) 1) (not $s.topologySpreadConstraints) }}
topologySpreadConstraints:
  - maxSkew: 1
    topologyKey: kubernetes.io/hostname
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels:
        {{- include "public-pool.selectorLabels" .root | nindent 8 }}
        app.kubernetes.io/component: {{ .component }}
{{- end }}
{{- end -}}

{{/* With several replicas, a node drain takes one at a time. */}}
{{- define "public-pool.hubPDB" -}}
{{- if gt (int .root.Values.engine.hub.replicas) 1 }}
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ .name }}
  namespace: {{ include "public-pool.systemNamespace" .root }}
  labels:
    {{- include "public-pool.labels" .root | nindent 4 }}
    app.kubernetes.io/component: {{ .component }}
spec:
  maxUnavailable: 1
  selector:
    matchLabels:
      {{- include "public-pool.selectorLabels" .root | nindent 6 }}
      app.kubernetes.io/component: {{ .component }}
{{- end }}
{{- end -}}

{{/* Site agent identities and the session role (templates/site/rbac.yaml). */}}
{{- define "public-pool.agentServiceAccount" -}}
{{- printf "%s-agent" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- define "public-pool.preflightServiceAccount" -}}
{{- printf "%s-preflight" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- /*
The preflight Job's name ends in a hash of its pod template and the agent
config. A Job's pod template can't be changed in place, so an upgrade that
changes the image or config must create a new Job (Helm then deletes the old
one); an upgrade that changes neither keeps the same Job.
*/ -}}
{{- define "public-pool.preflightJobName" -}}
{{- $sum := print (include "public-pool.preflightPodTemplate" .) (include (print $.Template.BasePath "/site/agent-config.yaml") .) | sha256sum | trunc 8 -}}
{{- printf "%s-%s" (include "public-pool.preflightServiceAccount" . | trunc 54 | trimSuffix "-") $sum -}}
{{- end -}}
{{- define "public-pool.sessionClusterRole" -}}
{{- printf "%s-session" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* The agent's credential Secret (engine.site.credentialSecret, else chart-derived). */}}
{{- define "public-pool.credentialSecret" -}}
{{- default (printf "%s-credential" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-") .Values.engine.site.credentialSecret -}}
{{- end -}}

{{/*
ConfigMap where identity provider "allocate" keeps the uids it has handed out.
*/}}
{{- define "public-pool.identityAllocations" -}}
{{- default (printf "%s-identity-allocations" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-") .Values.publicPool.identityMapping.allocate.configMap -}}
{{- end -}}

{{/*
The hub's own cluster (role hub+site with engine.site.localJoin, ADR-0015):
the agent writes its key fingerprint to this Secret and the hub mounts it.
localJoin renders "true" or nothing.
*/}}
{{- define "public-pool.localJoin" -}}
{{- if and (eq .Values.role "hub+site") .Values.engine.site.localJoin -}}true{{- end -}}
{{- end -}}

{{- define "public-pool.localSiteSecret" -}}
{{- printf "%s-local-site" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Hub host names and URLs (templates in platform.ingress.*Host). */}}
{{- define "public-pool.hubHost" -}}
{{- tpl .Values.platform.ingress.hubHost . -}}
{{- end -}}
{{- define "public-pool.agentHost" -}}
{{- tpl .Values.platform.ingress.agentHost . -}}
{{- end -}}

{{/* The one host tunneled sessions are served on, under /s/<id>/ (ADR-0018). */}}
{{- define "public-pool.sessionHost" -}}
{{- tpl .Values.engine.hub.tunnel.sessionHost . -}}
{{- end -}}

{{/* The OIDC issuer everyone signs in with. provider=cilogon is a shorthand for its issuer (ADR-0036). */}}
{{- define "public-pool.oidcIssuer" -}}
{{- if .Values.publicPool.auth.issuer -}}
{{- .Values.publicPool.auth.issuer -}}
{{- else if eq .Values.publicPool.auth.provider "cilogon" -}}
https://cilogon.org
{{- end -}}
{{- end -}}

{{- define "public-pool.hubName" -}}
{{- printf "%s-hub" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* OpenBao (ADR-0023): the bundled server's name, and how components reach it. */}}
{{- define "public-pool.openbaoName" -}}
{{- printf "%s-openbao" (include "public-pool.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "public-pool.openbaoAddress" -}}
{{- if eq .Values.openbao.mode "bundled" -}}
{{- printf "http://%s.%s.svc:8200" (include "public-pool.openbaoName" .) (include "public-pool.systemNamespace" .) -}}
{{- else -}}
{{- .Values.openbao.address -}}
{{- end -}}
{{- end -}}

{{- define "public-pool.openbaoAuthMount" -}}
{{- if .Values.openbao.authMount -}}
{{- .Values.openbao.authMount -}}
{{- else if eq .Values.openbao.mode "bundled" -}}
kubernetes
{{- else -}}
jwt
{{- end -}}
{{- end -}}

{{/* runtime.openbao for a component: (dict "root" . "component" "hub"|"site"). */}}
{{- define "public-pool.openbaoRuntime" -}}
{{- $root := .root -}}
{{- $o := $root.Values.openbao -}}
{{- $c := index $o .component -}}
{{- toJson (dict "address" (include "public-pool.openbaoAddress" $root) "transitMount" $o.transitMount "key" $c.key "authMount" (include "public-pool.openbaoAuthMount" $root) "role" $c.role "tokenFile" "/var/run/secrets/openbao/token" "namespace" $o.namespace "caBundleFile" (ternary "/etc/public-pool/openbao-ca/ca.crt" "" (not (empty $o.caBundleRef.name)))) -}}
{{- end -}}

{{/* The projected ServiceAccount token (audience openbao.tokenAudience) a pod signs in to OpenBao with. */}}
{{- define "public-pool.openbaoVolume" -}}
- name: openbao-token
  projected:
    sources:
      - serviceAccountToken: { audience: {{ .Values.openbao.tokenAudience }}, expirationSeconds: 3600, path: token }
{{- if .Values.openbao.caBundleRef.name }}
- name: openbao-ca
  configMap:
    name: {{ .Values.openbao.caBundleRef.name }}
    items: [{ key: {{ .Values.openbao.caBundleRef.key | default "ca.crt" }}, path: ca.crt }]
{{- end }}
{{- end -}}

{{- define "public-pool.openbaoMounts" -}}
- { name: openbao-token, mountPath: /var/run/secrets/openbao, readOnly: true }
{{- if .Values.openbao.caBundleRef.name }}
- { name: openbao-ca, mountPath: /etc/public-pool/openbao-ca, readOnly: true }
{{- end }}
{{- end -}}

{{/*
Ranges no session may ever reach: engine/netguard.AlwaysDenied, which writes
them into every session NetworkPolicy. The agent's admission fence checks a
session policy keeps every one of them closed (ADR-0028 §2). A Go test
(engine/netguard) keeps this list and AlwaysDenied identical.
*/}}
{{/*
Seconds in a site's session timeout cap (ADR-0033): "" or "0" → 0 (no cap);
one whole number with one unit: 90m, 12h, 7d (validate.yaml refuses others).
*/}}
{{- define "public-pool.timeoutSeconds" -}}
{{- $v := . | toString | trim | lower -}}
{{- if or (eq $v "") (eq $v "0") (eq $v "none") (eq $v "never") -}}0
{{- else if regexMatch "^[0-9]+s$" $v -}}{{ trimSuffix "s" $v | int64 }}
{{- else if regexMatch "^[0-9]+m$" $v -}}{{ mul (trimSuffix "m" $v | int64) 60 }}
{{- else if regexMatch "^[0-9]+h$" $v -}}{{ mul (trimSuffix "h" $v | int64) 3600 }}
{{- else if regexMatch "^[0-9]+d$" $v -}}{{ mul (trimSuffix "d" $v | int64) 86400 }}
{{- else -}}invalid
{{- end -}}
{{- end -}}

{{- define "public-pool.alwaysDeniedCIDRs" -}}
- 0.0.0.0/8
- 10.0.0.0/8
- 100.64.0.0/10
- 127.0.0.0/8
- 169.254.0.0/16
- 172.16.0.0/12
- 192.0.0.0/24
- 192.0.2.0/24
- 192.168.0.0/16
- 198.18.0.0/15
- 198.51.100.0/24
- 203.0.113.0/24
- 224.0.0.0/4
- 240.0.0.0/4
- ::/127
- ::ffff:0:0/96
- 64:ff9b::/96
- 64:ff9b:1::/48
- 100::/64
- 2001:db8::/32
- fc00::/7
- fe80::/10
- ff00::/8
{{- end -}}

{{/*
The Kubernetes API token, short-lived (ADR-0028 §2): instead of the default
automounted token (which some clusters extend to a year for old clients), a
projected, pod-bound token that lives 10 minutes and that the kubelet
refreshes; client-go re-reads it. A copied token stops working within
minutes, and as soon as its pod is gone. Mounted where client-go looks for
it. Pods using it set automountServiceAccountToken: false.
*/}}
{{- define "public-pool.kubeTokenVolume" -}}
- name: kube-api-token
  projected:
    defaultMode: 0444
    sources:
      - serviceAccountToken: { path: token, expirationSeconds: 600 }
      - configMap: { name: kube-root-ca.crt, items: [{ key: ca.crt, path: ca.crt }] }
      - downwardAPI: { items: [{ path: namespace, fieldRef: { apiVersion: v1, fieldPath: metadata.namespace } }] }
{{- end -}}

{{- define "public-pool.kubeTokenMount" -}}
- { name: kube-api-token, mountPath: /var/run/secrets/kubernetes.io/serviceaccount, readOnly: true }
{{- end -}}

{{/*
The hosts the Ingress routes to the hub for sessions (ADR-0029): the one
sessions host, or with {site} in it, each of engine.hub.tunnel.sessionSites,
else "*.<domain>" (any site; the hub answers only for active sites' hosts).
A YAML list.
*/}}
{{/*
The hub's sessions DNS records (ADR-0029 §6), as runtime.sessionRecords JSON:
what the hub writes and what hub/dns-records.yaml lets it write. Targets
default to the hub host for a CNAME.
*/}}
{{- define "public-pool.sessionRecords" -}}
{{- $r := .Values.platform.dns.externalDNS.sessionRecords -}}
{{- $on := and $r.enabled .Values.engine.hub.tunnel.enabled (include "public-pool.isHub" .) -}}
{{- $targets := $r.targets | default list -}}
{{- if and (not $targets) (eq $r.recordType "CNAME") }}{{ $targets = list (include "public-pool.hubHost" .) }}{{ end -}}
{{- toJson (dict "enabled" (not (not $on)) "namespace" (include "public-pool.systemNamespace" .) "namePrefix" (printf "%s-sessions-" (include "public-pool.hubName" .)) "recordType" $r.recordType "targets" $targets "ttl" ($r.ttl | int) "providerSpecific" ($r.providerSpecific | default list)) -}}
{{- end -}}

{{- define "public-pool.sessionIngressHosts" -}}
{{- $sh := include "public-pool.sessionHost" . -}}
{{- if contains "{site}" $sh -}}
{{- $sites := .Values.engine.hub.tunnel.sessionSites | default list -}}
{{- if $sites -}}
{{- range $sites }}
- {{ replace "{site}" . $sh | quote }}
{{- end -}}
{{- else }}
- {{ printf "*.%s" (regexReplaceAll "^[^.]*\\." $sh "") | quote }}
{{- end -}}
{{- else }}
- {{ $sh | quote }}
{{- end -}}
{{- end -}}
