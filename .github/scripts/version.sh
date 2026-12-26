#!/usr/bin/env bash
# Prints this build's version as KEY=value lines, for $GITHUB_OUTPUT. SemVer; the Helm chart
# has the same version.
#
#   version  a vX.Y.Z tag: X.Y.Z
#            a main push (nightly): 0.0.0-nightly.<commits on main>, a prerelease below every
#            release, which Helm skips by default
#            anything else: 0.1.0
#   code     the companion's Android versionCode: the commits on main for tags and nightlies,
#            so a release (always a tested nightly's commit) installs over its nightly and
#            later nightlies install over it; 1 otherwise
#   companion  the code of the last commit that changed the companion app, so servers offer tablets
#            an update only when there is one; 1 otherwise
#   channel  release | nightly | dev
#   app      the chart's appVersion, its default image tag: nightly for nightlies, version
#            otherwise
#
# Reads GITHUB_EVENT_NAME, GITHUB_REF and GITHUB_REF_NAME, and the checked-out commit (a full
# clone for tags and main).
set -euo pipefail

app_paths=(companion/app/src/main companion/app/build.gradle.kts)
event="${GITHUB_EVENT_NAME:-}"
ref="${GITHUB_REF:-}"

# commits prints how many commits HEAD has; a shallow clone would undercount them.
# With a commit, it counts up to that one.
commits() {
	if [[ "$(git rev-parse --is-shallow-repository)" == true ]]; then
		echo "::error::versions count main's commits: check out with fetch-depth: 0" >&2
		exit 1
	fi
	git rev-list --count "${1:-HEAD}"
}

if [[ "$event" == push && "$ref" == refs/tags/v* ]]; then
	tag="${GITHUB_REF_NAME:?}"
	if [[ ! "$tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
		echo "::error::$tag is not a release tag: use vX.Y.Z (e.g. v1.2.0, no leading zeros)" >&2
		exit 1
	fi
	version="${tag#v}"
	code="$(commits)"
	companion="$(commits "$(git log -1 --format=%H -- "${app_paths[@]}")")"
	channel=release
elif [[ "$event" == push && "$ref" == refs/heads/main ]]; then
	code="$(commits)"
	companion="$(commits "$(git log -1 --format=%H -- "${app_paths[@]}")")"
	version="0.0.0-nightly.$code"
	channel=nightly
	app=nightly
else
	version=0.1.0
	code=1
	companion=1
	channel=dev
fi

printf 'version=%s\ncode=%s\ncompanion=%s\nchannel=%s\napp=%s\n' \
	"$version" "$code" "$companion" "$channel" "${app:-$version}"
