#!/usr/bin/env bash
# Prints this build's version as KEY=value lines, for $GITHUB_OUTPUT. CalVer: YY.M.N, no
# leading zeros.
#
#   version  a vYY.M.N tag: YY.M.N
#            a main push (nightly): YY.M.<commits on main>, YY.M the commit's month (UTC)
#            anything else: 0.1.0
#   code     the companion's Android versionCode: the commit time in minutes for tags and
#            nightlies, so a release (always a tested nightly's commit) installs over its
#            nightly and later nightlies install over it; 1 otherwise
#   channel  release | nightly | dev
#   chart    the Helm chart's version: 0.0.0-nightly.<commits on main> for nightlies, a
#            prerelease below every release that Helm skips by default; version otherwise
#   app      the chart's appVersion, its default image tag: nightly for nightlies, version
#            otherwise
#
# Reads GITHUB_EVENT_NAME, GITHUB_REF and GITHUB_REF_NAME, and the checked-out commit (a full
# clone on main).
set -euo pipefail

event="${GITHUB_EVENT_NAME:-}"
ref="${GITHUB_REF:-}"
ts="$(git show -s --format=%ct HEAD)"

if [[ "$event" == push && "$ref" == refs/tags/v* ]]; then
	tag="${GITHUB_REF_NAME:?}"
	if [[ ! "$tag" =~ ^v([0-9]{2})\.([1-9]|1[0-2])\.(0|[1-9][0-9]*)$ ]]; then
		echo "::error::$tag is not a release tag: use vYY.M.N (e.g. v26.12.0, no leading zeros)" >&2
		exit 1
	fi
	version="${tag#v}"
	code="$((ts / 60))"
	channel=release
elif [[ "$event" == push && "$ref" == refs/heads/main ]]; then
	if [[ "$(git rev-parse --is-shallow-repository)" == true ]]; then
		echo "::error::nightly versions count main's commits: check out with fetch-depth: 0" >&2
		exit 1
	fi
	count="$(git rev-list --count HEAD)"
	version="$((10#$(date -u -d "@$ts" +%y))).$(date -u -d "@$ts" +%-m).$count"
	code="$((ts / 60))"
	channel=nightly
	chart="0.0.0-nightly.$count"
	app=nightly
else
	version=0.1.0
	code=1
	channel=dev
fi

printf 'version=%s\ncode=%s\nchannel=%s\nchart=%s\napp=%s\n' \
	"$version" "$code" "$channel" "${chart:-$version}" "${app:-$version}"
