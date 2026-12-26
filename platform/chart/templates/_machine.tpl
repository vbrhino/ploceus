{{- /* network.machine is where pods reach the page around the ingress controller. Policies only add up, so no rule may
hold that port of that address. internal/machine has the same two rules for environments. */ -}}
{{- define "ploceus.machine.block" -}}{{ (splitList ":" .Values.network.machine) | first }}/32{{- end -}}
{{- /* Stands inside the quotes of the address range of the pods: it closes them and adds one more. */ -}}
{{- define "ploceus.machine.except" -}}
{{- if .Values.network.machine }}", "{{ include "ploceus.machine.block" . }}{{ end -}}
{{- end -}}
{{- /* The address on every other port. */ -}}
{{- define "ploceus.machine.ports" -}}
{{- $port := splitList ":" .Values.network.machine | last | int -}}
- to: [{ipBlock: {cidr: {{ include "ploceus.machine.block" . }}}}]
  ports:
{{- if gt $port 1 }}
    - {protocol: TCP, port: 1, endPort: {{ sub $port 1 }}}
{{- end }}
{{- if lt $port 65535 }}
    - {protocol: TCP, port: {{ add1 $port }}, endPort: 65535}
{{- end }}
    - {protocol: UDP, port: 1, endPort: 65535}
{{- end -}}
