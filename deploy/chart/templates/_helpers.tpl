{{- define "frp-ingress.manager" -}}
{{- not (or .Values.domainSuffix .Values.gateways .Values.frp.serverAddr) -}}
{{- end -}}

{{- define "frp-ingress.fullname" -}}
{{- default .Release.Name .GatewayFullname -}}
{{- end -}}

{{- define "frp-ingress.clustername" -}}
{{- printf "%s-%s-frp" .Release.Namespace .Release.Name -}}
{{- end -}}

{{- define "frp-ingress.labels" -}}
app.kubernetes.io/name: frp-ingress-controller
app.kubernetes.io/instance: {{ default .Release.Name .GatewayFullname | quote }}
{{- with .GatewayName }}
frp-ingress-gateway: {{ . | quote }}
{{- end }}
{{- end -}}

{{- /* Must stay identical to routing.ControllerName in internal/routing/routes.go. It is an identifier, not a network address. */ -}}
{{- define "frp-ingress.controllerName" -}}
{{- default "example.com/frp-ingress-controller" .Values.ingressClass.controller -}}
{{- end -}}

{{- define "frp-ingress.deploymentConfigChecks" -}}
{{- if not (has .Values.http.mode (list "disabled" "redirect" "proxy")) -}}
{{- fail "http.mode must be disabled, redirect or proxy" -}}
{{- end -}}
{{- $suffix := required "domainSuffix is required, for example k8s.example.com" .Values.domainSuffix -}}
{{- if not (regexMatch `^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$` $suffix) -}}
{{- fail "domainSuffix must be a lowercase DNS suffix without a wildcard" -}}
{{- end -}}
{{- if not (regexMatch `^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$` .Values.ingressClass.name) -}}
{{- fail "ingressClass.name must be a lowercase DNS subdomain" -}}
{{- end -}}
{{- if not (kindIs "bool" .Values.watchAllNamespaces) -}}
{{- fail "watchAllNamespaces must be a boolean" -}}
{{- end -}}
{{- if and .Values.watchAllNamespaces .Values.watchNamespaces -}}
{{- fail "watchNamespaces must be empty in all-namespaces mode" -}}
{{- end -}}
{{- if and (not .Values.watchAllNamespaces) (not .Values.watchNamespaces) -}}
{{- fail "configure watchNamespaces with at least one existing namespace" -}}
{{- end -}}
{{- if ne (len .Values.watchNamespaces) (len (uniq .Values.watchNamespaces)) -}}
{{- fail "watchNamespaces must not contain duplicates" -}}
{{- end -}}
{{- range .Values.watchNamespaces -}}
{{- if or (gt (len .) 63) (not (regexMatch `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$` .)) -}}
{{- fail (printf "invalid watchNamespaces entry %q" .) -}}
{{- end -}}
{{- end -}}
{{- if or (lt (int .Values.frp.serverPort) 1) (gt (int .Values.frp.serverPort) 65535) -}}
{{- fail "frp.serverPort must be from 1 to 65535" -}}
{{- end -}}
{{- range $value := list .Values.frp.user .Values.frp.proxyName -}}
{{- if or (gt (len $value) 63) (and (ne $value "") (not (regexMatch `^[a-zA-Z0-9][a-zA-Z0-9_-]*$` $value))) -}}
{{- fail "frp.user (optional) and frp.proxyName must be at most 63 letters, digits, underscores or hyphens, starting with a letter or digit" -}}
{{- end -}}
{{- end -}}
{{- if not (has .Values.frp.mode (list "https" "stcp")) -}}
{{- fail "frp.mode must be https or stcp" -}}
{{- end -}}
{{- if eq .Values.frp.mode "https" -}}
{{- $secret := required "certificate.secretName is required when frp.mode is https" .Values.certificate.secretName -}}
{{- with .Values.certificate.certManager -}}
{{- if .enabled -}}
{{- $_ := required "certificate.certManager.issuerRef.name is required when certificate.certManager.enabled is true" .issuerRef.name -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "frp-ingress.controllerImage" -}}
{{- $repository := required "set image.repository to the built controller image repository" .Values.image.repository -}}
{{- with .Values.image.digest -}}
{{- if not (regexMatch `^sha256:[a-f0-9]{64}$` .) -}}
{{- fail "image.digest must be sha256 followed by 64 lowercase hexadecimal digits" -}}
{{- end -}}
{{- printf "%s@%s" $repository . -}}
{{- else -}}
{{- printf "%s:%s" $repository (required "set image.tag or image.digest" .Values.image.tag) -}}
{{- end -}}
{{- end -}}

{{- define "frp-ingress.clientConfig" -}}
serverAddr = {{ required "frp.serverAddr is required, for example the public name or address of the VPS running frps" .Values.frp.serverAddr | toJson }}
serverPort = {{ int .Values.frp.serverPort }}
user = {{ .Values.frp.user | toJson }}
clientID = {{ printf "%s-pod" .Values.frp.proxyName | toJson }}
loginFailExit = false
log.to = "console"
log.disablePrintColor = true
auth.method = "token"
auth.additionalScopes = ["HeartBeats", "NewWorkConns"]
auth.tokenSource.type = "file"
auth.tokenSource.file.path = "/etc/frp/auth/token"
transport.tls.enable = true
transport.tls.useSystemCa = {{ .Values.frp.tls.verify }}
transport.tls.serverName = {{ default .Values.frp.serverAddr .Values.frp.tls.serverName | toJson }}
{{- if .Values.frp.tls.caSecretName }}
transport.tls.trustedCaFile = "/etc/frp/ca/ca.crt"
{{- end }}
{{- if eq .Values.frp.mode "https" }}

# Loopback admin API. The runner script asks frpc to reload its configuration
# after the certificate Secret changes, which also reloads the plugin files.
webServer.addr = "127.0.0.1"
webServer.port = 7400

[[proxies]]
name = {{ .Values.frp.proxyName | toJson }}
type = "https"
customDomains = ["*.{{ .Values.domainSuffix }}"]

# frps routes by SNI and forwards the encrypted stream; TLS ends here.
[proxies.plugin]
type = "https2http"
localAddr = "127.0.0.1:8080"
crtPath = "/etc/frp/tls/tls.crt"
keyPath = "/etc/frp/tls/tls.key"
{{- if ne .Values.http.mode "disabled" }}

[[proxies]]
name = {{ printf "%s-http" .Values.frp.proxyName | toJson }}
type = "http"
customDomains = ["*.{{ .Values.domainSuffix }}"]
localIP = "127.0.0.1"
localPort = 8082
{{- end }}
{{- else }}

[[proxies]]
name = {{ .Values.frp.proxyName | toJson }}
type = "stcp"
secretKey = {{ `{{ printf "%q" .Envs.FRP_STCP_KEY }}` }}
allowUsers = [{{ .Values.frp.user | toJson }}]
localIP = "127.0.0.1"
localPort = 8080
{{- end }}
{{- end -}}

{{- define "frp-ingress.frpcRunner" -}}
#!/bin/sh
# Runs frpc in https mode. The https2http plugin reads the certificate files
# when frpc starts and when its configuration is reloaded, so a renewed
# certificate is applied by polling the files and calling the loopback admin
# API. A failed reload keeps the previous certificate and is retried.
set -eu

config=/etc/frp/config/frpc.toml
certificate=/etc/frp/tls/tls.crt
private_key=/etc/frp/tls/tls.key
reload_api=http://127.0.0.1:7400/api/reload
interval="${FRP_CERT_CHECK_INTERVAL:-30}"

digest() {
    cat "$certificate" "$private_key" | sha256sum
}

loaded=$(digest)
/usr/bin/frpc verify -c "$config"

child=
stopping=
on_signal() {
    stopping=1
    kill -TERM "$child" 2>/dev/null || :
}
trap on_signal TERM INT

while :; do
    /usr/bin/frpc -c "$config" &
    child=$!
    while kill -0 "$child" 2>/dev/null; do
        # Background sleep: a trapped signal interrupts wait but not sleep.
        sleep "$interval" &
        wait "$!" 2>/dev/null || :
        kill -0 "$child" 2>/dev/null || break
        current=$(digest)
        if [ "$current" != "$loaded" ]; then
            if wget -q -O /dev/null -T 5 "$reload_api"; then
                loaded=$current
                echo "reload: applied the changed TLS certificate"
            else
                echo "reload: frpc kept the previous certificate; check that the certificate and key match, retrying" >&2
            fi
        fi
    done
    wait "$child" 2>/dev/null || :
    [ -n "$stopping" ] && exit 0
    echo "frpc exited unexpectedly; restarting in 2 seconds" >&2
    sleep 2
done
{{- end -}}
