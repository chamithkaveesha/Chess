{{/* Both take a list: the root context and the name of the component. */}}
{{- define "chess.selector" -}}
app.kubernetes.io/instance: {{ (index . 0).Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end }}

{{- define "chess.labels" -}}
app.kubernetes.io/name: chess
app.kubernetes.io/managed-by: {{ (index . 0).Release.Service }}
{{ include "chess.selector" . }}
{{- end }}

{{- define "chess.image" -}}
{{ $v := (index . 0).Values.image -}}
image: {{ printf "%s%s:%s" $v.prefix (index . 1) $v.tag | quote }}
imagePullPolicy: IfNotPresent
{{- end }}

{{/* For our own programs, which need nothing but the network. */}}
{{- define "chess.locked" -}}
runAsNonRoot: true
runAsUser: 65532
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: [ALL]
{{- end }}

{{- define "chess.databaseEnv" -}}
- name: POSTGRES_PASSWORD
  valueFrom:
    secretKeyRef: { name: {{ .Release.Name }}-secrets, key: postgres-password }
- name: DATABASE_URL
  value: postgres://chess:$(POSTGRES_PASSWORD)@{{ .Release.Name }}-postgres:5432/chess?sslmode=disable
{{- end }}
