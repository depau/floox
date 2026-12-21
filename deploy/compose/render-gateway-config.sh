#!/bin/sh
# Renders the Sync Gateway bootstrap config from FLOOX_GATEWAY_PASSWORD into
# gateway.json, which compose mounts read-only. Only the disposable sg
# profile uses this; never point it at a production cluster.
set -eu
dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
: "${FLOOX_GATEWAY_PASSWORD:?Set FLOOX_GATEWAY_PASSWORD}"
umask 077
jq -n '{
  bootstrap: {server: "couchbase://couchbase", username: "Administrator",
    password: env.FLOOX_GATEWAY_PASSWORD, use_tls_server: false},
  api: {public_interface: "0.0.0.0:4984", admin_interface: "0.0.0.0:4985",
    admin_interface_authentication: true},
  logging: {redaction_level: "full"}
}' >"$dir/gateway.json"
