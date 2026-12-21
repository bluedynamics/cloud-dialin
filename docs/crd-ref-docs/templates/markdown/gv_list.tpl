{{- define "gvList" -}}
{{- $groupVersions := . -}}
---
myst:
  heading_anchors: 4
---

# API reference

This page lists the fields of `DialinGateway` and `DialinSite`.
It is generated from the Go types by `make docs-api`.

## Packages
{{- range $groupVersions }}
- {{ markdownRenderGVLink . }}
{{- end }}

{{ range $groupVersions }}
{{ template "gvDetails" . }}
{{ end }}

{{- end -}}
