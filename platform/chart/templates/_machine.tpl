{{- /* The addresses where a cloud answers its machines, and network.machine, where pods reach the page around the ingress
controller. Policies only add up, so no rule may hold them. internal/machine has the same for environments. */ -}}
{{- define "ploceus.closed4" -}}169.254.0.0/16 168.63.129.16/32{{- end -}}
{{- define "ploceus.closed6" -}}fe80::/10 fd00:ec2::254/128 fd00:ec2::23/128 fd00:c1::a9fe:a9fe/128 fd20:ce::254/128{{- end -}}
{{- /* Stands inside the quotes of an entry of "except": it closes them and adds the IPv4 list. */ -}}
{{- define "ploceus.closed4.after" -}}
{{- range splitList " " (include "ploceus.closed4" .) }}", "{{ . }}{{ end -}}
{{- end -}}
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
{{- /* The whole egress of a namespace in which pods run what people wrote, in the order of internal/machine. */ -}}
{{- define "ploceus.machine.egress" -}}
{{- $except := splitList " " (include "ploceus.closed4" .) -}}
{{- if .Values.network.machine }}{{ $except = append $except (include "ploceus.machine.block" .) }}{{ end -}}
- to: [{namespaceSelector: {}}]
- to: [{ipBlock: {cidr: 0.0.0.0/0, except: {{ toJson $except }}}}]
{{- if .Values.network.machine }}
{{ include "ploceus.machine.ports" . }}
{{- else }}
- to: [{ipBlock: {cidr: "::/0", except: {{ splitList " " (include "ploceus.closed6" .) | toJson }}}}]
{{- end }}
{{- with .Values.network.dns }}
- to:
  {{- range . }}
    - {ipBlock: {cidr: "{{ . }}/32"}}
  {{- end }}
  ports: [{port: 53, protocol: UDP}, {port: 53, protocol: TCP}]
{{- end }}
{{- end -}}
