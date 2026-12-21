#!/bin/sh
# Disposable standalone SG fixture. Tear down: docker compose -p floox-sg-test
# -f test/sg/compose.yml down -v. Never point setup at a real cluster.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
cd "$root"
export FLOOX_TEST_SG_PROJECT="${FLOOX_TEST_SG_PROJECT:-floox-sg-test}"
export FLOOX_TEST_SG_PASSWORD="${FLOOX_TEST_SG_PASSWORD:-flooxtestcb}"
export FLOOX_TEST_SG_DB="${FLOOX_TEST_SG_DB:-neocloud}"
export FLOOX_TEST_SG_ADMIN="http://127.0.0.1:${FLOOX_TEST_SG_ADMIN_PORT:-14985}"
export FLOOX_TEST_CB="http://127.0.0.1:${FLOOX_TEST_CB_PORT:-18095}"
compose() { docker compose -p "$FLOOX_TEST_SG_PROJECT" -f test/sg/compose.yml "$@"; }
mkdir -p test/sg/.runtime
compose up -d couchbase
# Only readiness is retried. Provisioning/auth/ownership failures fail closed.
curl --fail --silent --show-error --retry 90 --retry-delay 1 --retry-all-errors --max-time 2 \
  -u "Administrator:$FLOOX_TEST_SG_PASSWORD" "$FLOOX_TEST_CB/pools" >/dev/null

go run ./test/sg/setup -cluster-only -bootstrap test/sg/.runtime/gateway.json
compose up -d --wait --wait-timeout 120 sync-gateway
go run ./test/sg/setup
