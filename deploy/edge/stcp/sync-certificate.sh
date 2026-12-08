#!/bin/bash
# Run from the authenticated K3s management machine after cert-manager renews the wildcard.
# Usage: bash sync-certificate.sh root@YOUR_VPS [KUBECTL_CONTEXT]
# Only the newly installed frp-ingress-https unit is reloaded (via restart).
set -euo pipefail
if [[ $# -lt 1 || $# -gt 2 || ! "$1" =~ ^[a-zA-Z0-9_.-]+@[a-zA-Z0-9][a-zA-Z0-9_.-]+$ ]]; then
    printf '%s\n' 'Usage: bash sync-certificate.sh root@YOUR_VPS [KUBECTL_CONTEXT]' >&2
    exit 2
fi
host=$1
context=${2:-$(kubectl config current-context)}
kubectl --context "$context" -n frp-system --request-timeout=15s get secret frp-ingress-web-tls -o json |
    jq -er '.data["tls.crt"], .data["tls.key"]' |
    ssh -T -o BatchMode=yes -o ConnectTimeout=8 -o StrictHostKeyChecking=yes -o UpdateHostKeys=no \
        -o ClearAllForwardings=yes "$host" 'set -eu
umask 077
d=/etc/frp-ingress/credentials
test -d "$d" && test -f "$d/fullchain.pem" && test -f "$d/privkey.pem"
lock="$d/certificate-sync.lock"
mkdir "$lock"
trap "rm -f -- \"$lock/fullchain.pem\" \"$lock/privkey.pem\" \"$lock/previous-chain.pem\" \"$lock/previous-key.pem\"; rmdir -- \"$lock\"" EXIT
IFS= read -r encoded_cert; IFS= read -r encoded_key
printf "%s" "$encoded_cert" | base64 -d > "$lock/fullchain.pem"
printf "%s" "$encoded_key" | base64 -d > "$lock/privkey.pem"
openssl x509 -in "$lock/fullchain.pem" -noout -checkend 3600 >/dev/null
openssl verify -verify_hostname demo.k8s.example.com -untrusted "$lock/fullchain.pem" "$lock/fullchain.pem" >/dev/null
cert_pub=$(openssl x509 -in "$lock/fullchain.pem" -pubkey -noout)
key_pub=$(openssl pkey -in "$lock/privkey.pem" -pubout)
test "$cert_pub" = "$key_pub"
if cmp -s "$lock/fullchain.pem" "$d/fullchain.pem" && cmp -s "$lock/privkey.pem" "$d/privkey.pem"; then
    openssl x509 -in "$d/fullchain.pem" -noout -enddate
    exit 0
fi
cp -p -- "$d/fullchain.pem" "$lock/previous-chain.pem"
cp -p -- "$d/privkey.pem" "$lock/previous-key.pem"
install -m 0600 "$lock/fullchain.pem" "$d/fullchain.pem"
install -m 0600 "$lock/privkey.pem" "$d/privkey.pem"
if ! systemctl restart frp-ingress-https.service; then
    install -m 0600 "$lock/previous-chain.pem" "$d/fullchain.pem"
    install -m 0600 "$lock/previous-key.pem" "$d/privkey.pem"
    systemctl restart frp-ingress-https.service
    exit 1
fi
openssl x509 -in "$d/fullchain.pem" -noout -enddate'
