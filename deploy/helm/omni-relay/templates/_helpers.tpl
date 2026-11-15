{{- define "omni-relay.name" -}}
{{- printf "%s-relay" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- define "omni-relay.selectorLabels" -}}
app.kubernetes.io/name: omni-relay
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{- define "omni-relay.labels" -}}
{{ include "omni-relay.selectorLabels" . }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}
