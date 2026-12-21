#!/bin/sh
# CBL CE's Linux JNI library needs ICU 71, which current Linux distributions
# do not necessarily ship. Use the vendor's support bundle without installing
# anything system-wide. See https://docs.couchbase.com/couchbase-lite/3.2/java/gs-prereqs.html
set -eu
cd "$(dirname "$0")"
mvn -q dependency:copy-dependencies
if [ "$(uname -s)" = Linux ]; then
  if [ "$(uname -m)" != x86_64 ]; then
    echo 'CBL Java 3.2.2 Linux runtime requires x86_64' >&2
    exit 1
  fi
  if [ ! -f target/native/.ready ]; then
    curl -fsSL --max-time 120 -o target/supportlibs.zip \
      https://packages.couchbase.com/releases/couchbase-lite-java/3.2.2/couchbase-lite-java-linux-supportlibs-3.2.2.zip
    printf '%s\n' '6663508f5edf048f691608dce2697974ceb4ef642f975cc18f26454f158b031d  target/supportlibs.zip' | sha256sum -c -
    mkdir -p target/native
    unzip -oq target/supportlibs.zip -d target/native
    touch target/native/.ready
  fi
fi
