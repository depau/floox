#!/bin/sh
# Assembles the website (https://depau.github.io/floox/) into a directory: site/ plus the fonts
# and the favicon the server also uses. .github/workflows/pages.yml publishes the result.
#
# Preview: d=$(mktemp -d) && scripts/site.sh "$d/floox" && python3 -m http.server -b 127.0.0.1 -d "$d" 8000
# and open http://127.0.0.1:8000/floox/
set -eu

out=${1:?usage: scripts/site.sh <output directory>}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$(dirname "$0")/.."

cp -R site/. "$out"
mkdir -p "$out/fonts"
cp internal/web/static/favicon.svg "$out"
for font in archivo inter instrument-serif-italic geist-mono; do
  cp "internal/web/static/fonts/$font.woff2" "$out/fonts"
done
cp internal/web/static/fonts/*-OFL.txt "$out/fonts"
