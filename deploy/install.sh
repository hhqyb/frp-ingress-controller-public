#!/bin/sh
# Install or upgrade the chart from this checkout.
# Usage: sh deploy/install.sh IMAGE_REPOSITORY TOKEN_FILE [Helm flags...]
# Environment:
#   STCP_KEY_FILE     only for frp.mode=stcp; 64 hex characters, no newline
#   RELEASE_NAME      default frp-ingress
#   RELEASE_NAMESPACE default frp-system
#   FRP_SECRET_NAME   default frp-ingress-auth
#   KUBE_CONTEXT      default: the current kubectl context
# Pass domainSuffix, watchNamespaces, frp.serverAddr and the certificate
# settings as Helm flags or with -f your-values.yaml, as shown in
# docs/DEPLOYMENT.md. Namespaces must already exist. Files holding secrets are
# read, not printed or copied.
set -eu
if [ "$#" -lt 2 ]; then
    printf '%s\n' 'Usage: sh deploy/install.sh IMAGE_REPOSITORY TOKEN_FILE [Helm flags...]' >&2
    exit 2
fi
image_repo=$1 token_file=$2
shift 2
release=${RELEASE_NAME:-frp-ingress}
namespace=${RELEASE_NAMESPACE:-frp-system}
secret=${FRP_SECRET_NAME:-frp-ingress-auth}
chart_dir=$(CDPATH='' cd -- "$(dirname -- "$0")/chart" && pwd)

if [ ! -s "$token_file" ] || ! LC_ALL=C grep -q '[^[:space:]]' "$token_file"; then
    printf '%s\n' 'The frps token file must not be empty.' >&2
    exit 2
fi
key_file=${STCP_KEY_FILE:-}
if [ -n "$key_file" ]; then
    # e.g. openssl rand -hex 32 | tr -d '\n' > stcp.key (umask 077)
    if [ ! -f "$key_file" ] || [ "$(wc -c < "$key_file" | tr -d '[:space:]')" -ne 64 ] ||
        ! LC_ALL=C grep -Eq '^[0-9a-fA-F]{64}$' "$key_file"; then
        printf '%s\n' 'The STCP key file must contain exactly 64 hex characters without a newline.' >&2
        exit 2
    fi
fi

# The Helm/Kubernetes manifests deliberately do not own this Secret; recreate
# it explicitly and restart the Deployment if rotating a value later.
context=${KUBE_CONTEXT:-$(kubectl config current-context)}
existing=$(kubectl --context "$context" -n "$namespace" get secret "$secret" --ignore-not-found -o name)
if [ -z "$existing" ]; then
    if [ -n "$key_file" ]; then
        kubectl --context "$context" -n "$namespace" create secret generic "$secret" \
            --from-file="token=$token_file" --from-file="stcp-key=$key_file"
    else
        kubectl --context "$context" -n "$namespace" create secret generic "$secret" \
            --from-file="token=$token_file"
    fi
else
    printf '%s\n' "Reusing existing Secret $namespace/$secret; the supplied files will not overwrite it." >&2
fi
helm upgrade --install "$release" "$chart_dir" "$@" --kube-context "$context" --namespace "$namespace" \
    --set-string "image.repository=$image_repo" --set-string "frp.existingSecret=$secret" \
    --wait --timeout 3m
