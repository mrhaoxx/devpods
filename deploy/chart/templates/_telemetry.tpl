{{/* Live telemetry wiring shared by the controller and the webui. */}}

{{/* devpod.telemetry.on: "true" when telemetry is enabled; fails when
     its prerequisites are off. Old (--reuse-values) releases have no
     telemetry values and render as off. */}}
{{/* devpod.telemetry.forward: "true" in a cluster managed from
     elsewhere whose agent passes telemetry on to the console's receiver:
     no receiver, no store and no key of its own here. */}}
{{- define "devpod.telemetry.forward" -}}
{{- $a := .Values.agent | default dict -}}
{{- if and (dig "enabled" false $a) (not .Values.webui.enabled) -}}true{{- end -}}
{{- end -}}

{{/* devpod.telemetry.viaAgent: "true" when this cluster's DevPods post
     their telemetry and dp's calls to the agent, which takes them to the
     console over its link: wherever there is an agent — in a cluster
     managed from elsewhere always, and in the console's own cluster
     unless agent.telemetryOverLink is false. A DevPod's machine may
     reach nothing else: on the host network the receiver's policy does
     not admit it, and a job's machine may have its network held in. */}}
{{- define "devpod.telemetry.viaAgent" -}}
{{- $a := .Values.agent | default dict -}}
{{- if or (include "devpod.telemetry.forward" .) (and (dig "enabled" false $a) (ne (toString (dig "telemetryOverLink" true $a)) "false")) -}}true{{- end -}}
{{- end -}}
{{- define "devpod.telemetry.on" -}}
{{- $t := .Values.telemetry | default dict -}}
{{- if and $t.enabled (include "devpod.telemetry.forward" .) -}}
true
{{- else if $t.enabled -}}
{{- if not (include "devpod.audit.on" .) -}}
{{- fail "telemetry.enabled requires audit.enabled (metrics are stored in the audit ClickHouse)" -}}
{{- end -}}
{{- if not .Values.webui.enabled -}}
{{- fail "telemetry.enabled requires webui.enabled (the webui leader receives the telemetry)" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}

{{- define "devpod.telemetry.ingestURL" -}}
{{- if include "devpod.telemetry.viaAgent" . -}}
http://devpod-agent-ingest.{{ .Values.namespaces.system }}.svc:8081/ingest/v1/batch
{{- else -}}
http://devpod-webui-ingest.{{ .Values.namespaces.system }}.svc:8081/ingest/v1/batch
{{- end -}}
{{- end -}}

{{- define "devpod.telemetry.keyMount" -}}
- {name: ingest-key, mountPath: /etc/devpod/ingest, readOnly: true}
{{- end -}}

{{- define "devpod.telemetry.keyVolume" -}}
- name: ingest-key
  secret:
    secretName: devpod-ingest-key
{{- end -}}

{{/* devpod.ingest.public: the console of several clusters takes their
     telemetry at <baseURL>/ingest/v1/batch through its HTTPRoute. */}}
{{- define "devpod.ingest.public" -}}
{{- if and (include "devpod.telemetry.on" .) (not (include "devpod.telemetry.forward" .)) .Values.webui.enabled (dig "clusters" "enabled" false .Values.webui) (dig "httpRoute" "enabled" false .Values.webui) -}}
true
{{- end -}}
{{- end }}

{{/* devpod.ingest.proxyNamespace: where the route's proxy Pods run. */}}
{{- define "devpod.ingest.proxyNamespace" -}}
{{- $r := .Values.webui.httpRoute -}}
{{- $r.proxyNamespace | default $r.gateway.namespace | default .Values.namespaces.system -}}
{{- end }}
