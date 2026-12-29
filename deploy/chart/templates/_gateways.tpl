{{/* Build independent rendering contexts. Keep one release-level ServiceAccount and class. */}}
{{- define "frp-ingress.gateways" -}}
{{- $v := .Values -}}
{{- $result := list -}}
{{- if not (kindIs "slice" $v.gateways) -}}{{ fail "gateways must be a list" }}{{- end -}}
{{- if eq (include "frp-ingress.manager" .) "true" -}}
  {{- if or $v.offlineController.existingClaim (ne $v.frp.mode "https") -}}{{ fail "manager requires an image and HTTPS mode" }}{{- end -}}
{{- else if not $v.gateways -}}
  {{- $result = list (dict "Values" $v "Release" .Release) -}}
{{- else -}}
  {{- if or $v.domainSuffix $v.frp.serverAddr -}}{{ fail "remove top-level domainSuffix and frp.serverAddr when using gateways" }}{{- end -}}
  {{- if ne $v.frp.mode "https" -}}{{ fail "gateways require frp.mode=https" }}{{- end -}}
  {{- if $v.offlineController.existingClaim -}}{{ fail "gateways require a controller image, not a shared offline PVC" }}{{- end -}}
  {{- $names := dict -}}{{- $domains := dict -}}{{- $secrets := dict -}}{{- $proxies := dict -}}
  {{- range $i, $gw := $v.gateways -}}
    {{- if not (kindIs "map" $gw) -}}{{ fail "each gateway must be a mapping" }}{{- end -}}
    {{- range $key := keys $gw -}}
      {{- if not (has $key (list "name" "domainSuffix" "serverAddr" "serverPort" "existingSecret" "tls" "user" "http" "certificate")) -}}{{ fail (printf "unknown gateway key: %s" $key) }}{{- end -}}
    {{- end -}}
    {{- $name := required "gateways[].name is required" $gw.name -}}
    {{- $full := printf "%s-%s" $.Release.Name $name -}}
    {{- if or (gt (len $full) 63) (not (regexMatch `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$` $name)) (hasKey $names $name) -}}{{ fail (printf "invalid or duplicate gateway name %s (release-name + hyphen + name must fit 63 characters)" $name) }}{{- end -}}
    {{- $_ := set $names $name true -}}
    {{- $suffix := required "gateways[].domainSuffix is required" $gw.domainSuffix -}}
    {{- range $existing := keys $domains -}}
      {{- if or (eq $existing $suffix) (hasSuffix (printf ".%s" $existing) $suffix) (hasSuffix (printf ".%s" $suffix) $existing) -}}{{ fail (printf "overlapping gateway domains: %s and %s" $existing $suffix) }}{{- end -}}
    {{- end -}}
    {{- $_ := set $domains $suffix true -}}
    {{- $cfg := deepCopy (omit $v "gateways") -}}
    {{- $_ := set $cfg "domainSuffix" $suffix -}}
    {{- $_ := set $cfg.frp "serverAddr" (required "gateways[].serverAddr is required" $gw.serverAddr) -}}
    {{- $_ := set $cfg.frp "existingSecret" (required "gateways[].existingSecret is required" $gw.existingSecret) -}}
    {{- range $key := list "serverPort" "user" -}}
      {{- if hasKey $gw $key -}}{{- $_ := set $cfg.frp $key (get $gw $key) -}}{{- end -}}
    {{- end -}}
    {{- if hasKey $gw "tls" -}}{{- $_ := mergeOverwrite $cfg.frp.tls (deepCopy $gw.tls) -}}{{- end -}}
    {{- if hasKey $gw "http" -}}{{- $_ := mergeOverwrite $cfg.http (deepCopy $gw.http) -}}{{- end -}}
    {{- $proxy := printf "gw-%s" $name -}}
    {{- range $id := list $proxy (printf "%s-http" $proxy) -}}
      {{- if hasKey $proxies $id -}}{{ fail (printf "gateway proxy name collision: %s" $id) }}{{- end -}}
      {{- $_ := set $proxies $id true -}}
    {{- end -}}
    {{- $_ := set $cfg.frp "proxyName" $proxy -}}
    {{- $cert := required "gateways[].certificate is required" $gw.certificate -}}
    {{- $secret := required "gateways[].certificate.secretName is required" $cert.secretName -}}
    {{- if hasKey $secrets $secret -}}{{ fail (printf "duplicate gateway certificate Secret: %s" $secret) }}{{- end -}}
    {{- $_ := set $secrets $secret true -}}
    {{- $_ := set $cfg.certificate "secretName" $secret -}}
    {{- $_ := set $cfg.certificate.certManager "dnsNames" (list) -}}
    {{- if hasKey $cert "certManager" -}}{{- $_ := mergeOverwrite $cfg.certificate.certManager (deepCopy $cert.certManager) -}}{{- end -}}
    {{- if hasKey $cert "issuerRef" -}}
      {{- if hasKey $cert "certManager" -}}{{ fail "choose certificate.issuerRef or certificate.certManager, not both" }}{{- end -}}
      {{- $_ := set $cfg.certificate.certManager "enabled" true -}}
      {{- if kindIs "string" $cert.issuerRef -}}
        {{- $_ := set $cfg.certificate.certManager "issuerRef" (dict "name" $cert.issuerRef "kind" "ClusterIssuer" "group" "cert-manager.io") -}}
      {{- else -}}
        {{- $_ := mergeOverwrite $cfg.certificate.certManager.issuerRef (deepCopy $cert.issuerRef) -}}
      {{- end -}}
    {{- end -}}
    {{- $result = append $result (dict "Values" $cfg "Release" $.Release "GatewayName" $name "GatewayFullname" $full) -}}
  {{- end -}}
{{- end -}}
{{- toJson $result -}}
{{- end -}}
