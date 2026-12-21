#!/bin/sh
# Rebuilds internal/web/static/vendor/webadb.js, the Tango (ya-webadb) bundle of the "Pair with a
# cable" page. Needs npm. The bundle is committed, so building Floox needs no Node.
#
# To update: change the versions, move BEFORE to today, run this and commit the result.
set -eu

ADB=2.6.4
WEBUSB=2.3.2
CREDENTIAL=2.1.0
ESBUILD=0.28.2
# Transitive dependencies resolve to their newest version published before this date.
BEFORE=2026-12-21

out=$(cd "$(dirname "$0")/../internal/web/static" && pwd)/vendor
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"

echo '{"private":true}' > package.json
npm install --silent --no-audit --no-fund --ignore-scripts --save-exact --before="$BEFORE" \
  "@yume-chan/adb@$ADB" "@yume-chan/adb-daemon-webusb@$WEBUSB" \
  "@yume-chan/adb-credential-web@$CREDENTIAL" "esbuild@$ESBUILD"

cat > entry.js <<'EOF'
export { Adb, AdbDaemonTransport } from "@yume-chan/adb";
export { AdbDaemonWebUsbDeviceManager } from "@yume-chan/adb-daemon-webusb";
export { default as AdbWebCredentialStore } from "@yume-chan/adb-credential-web";
EOF

mkdir -p "$out"
npx --no-install esbuild entry.js --bundle --minify --format=esm --target=es2022 \
  --legal-comments=none --log-level=warning --outfile="$out/webadb.js" \
  --banner:js="// Tango (ya-webadb): adb $ADB, adb-daemon-webusb $WEBUSB, adb-credential-web $CREDENTIAL. MIT, see webadb-LICENSE.txt. Built by scripts/vendor-webadb.sh."
cp node_modules/@yume-chan/adb/LICENSE "$out/webadb-LICENSE.txt"
