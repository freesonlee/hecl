{{- define "prefix" -}}
{{ .Values.project }}-{{ .Values.environment }}
{{- end -}}
