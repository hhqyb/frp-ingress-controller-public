#!/bin/sh
# Run as root on the Linux VPS AFTER reviewing the TOML and systemd unit.
# Only installs and restarts frp-ingress-visitor.service; does not touch frps.
set -eu
if [ "$(id -u)" -ne 0 ] || [ "$#" -ne 2 ]; then
    printf '%s\n' 'Usage (root): sh setup-visitor.sh TOKEN_FILE STCP_KEY_FILE' >&2
    exit 2
fi
edge_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
token_file=$1 key_file=$2
if [ ! -s "$token_file" ] || ! LC_ALL=C grep -q '[^[:space:]]' "$token_file"; then
    printf '%s\n' 'The existing frps token file must not be empty.' >&2
    exit 2
fi
if [ ! -f "$key_file" ] || [ "$(wc -c < "$key_file" | tr -d '[:space:]')" -ne 64 ] ||
    ! LC_ALL=C grep -Eq '^[0-9a-fA-F]{64}$' "$key_file"; then
    printf '%s\n' 'The STCP key file must contain exactly 64 hex characters without a newline.' >&2
    exit 2
fi
umask 077
frpc=/opt/frp_0.72.0_linux_amd64/frpc
if [ "$("$frpc" --version)" != "0.72.0" ]; then
    printf '%s\n' "Expected frpc 0.72.0 at $frpc." >&2
    exit 2
fi
stage=$(mktemp -d)
trap 'rm -f -- "$stage/frp-token" "$stage/visitor.env"; rmdir -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM
install -m 0600 "$token_file" "$stage/frp-token"
FRP_STCP_KEY=$(tr -d '\n' < "$key_file") CREDENTIALS_DIRECTORY=$stage \
    "$frpc" verify -c "$edge_dir/frpc-visitor.toml"
printf 'FRP_STCP_KEY=%s\n' "$(tr -d '\n' < "$key_file")" > "$stage/visitor.env"

install -d -m 0755 /etc/frp-ingress
install -m 0600 "$stage/frp-token" /etc/frp-ingress/token
install -m 0600 "$stage/visitor.env" /etc/frp-ingress/visitor.env
install -m 0644 "$edge_dir/frpc-visitor.toml" /etc/frp-ingress/frpc-visitor.toml
install -m 0644 "$edge_dir/frp-ingress-visitor.service" /etc/systemd/system/frp-ingress-visitor.service
systemctl daemon-reload
systemctl enable frp-ingress-visitor.service
systemctl restart frp-ingress-visitor.service
systemctl --no-pager status frp-ingress-visitor.service
