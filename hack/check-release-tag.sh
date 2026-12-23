#!/usr/bin/env bash
# Checks that a release tag is "v" and a Semantic Versioning 2.0.0 version
# without build metadata. The release workflow runs it before it builds or
# publishes anything; helm package would reject the version only after the
# images are pushed.
set -euo pipefail

tag="${1-}"
number='(0|[1-9][0-9]*)'
identifier='(0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)'
semver="^v${number}\.${number}\.${number}(-${identifier}(\.${identifier})*)?$"

if [[ "${tag}" == *+* ]]; then
	echo "${tag}: a release tag has no build metadata (+...), because an image tag cannot hold a +." >&2
	exit 1
fi
if [[ ! "${tag}" =~ ${semver} ]]; then
	echo "${tag}: a release tag is v and a Semantic Versioning version, such as v1.2.3 or v1.2.3-rc.1." >&2
	exit 1
fi
