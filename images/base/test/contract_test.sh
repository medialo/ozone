#!/bin/sh
# Functional test of the o3 image contract library, outside Docker.
# usage: sh images/base/test/contract_test.sh <repository root>  (needs git; run by the base module's contract-test phase)
set -eu
OZ=$1
fail=0
check() { # check <name> <got> <want>
	if [ "$2" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: got '$2', want '$3'"; fail=1; fi
}

# A throwaway git repository with two modules.
repo=$(mktemp -d)
cd "$repo"
git init -q
git config user.email t@t
git config user.name t
mkdir -p a b
echo 1 >a/f && git add . && git commit -qm a
sha_a=$(git rev-parse --short HEAD)
echo 1 >b/f && git add . && git commit -qm b
sha_b=$(git rev-parse --short HEAD)

export O3_ROOT="$repo" O3_PHASES_DIR="$repo/phases"
. "$OZ/images/base/lib/o3.sh"

# Q59: the suffix sha is the last commit touching the module, not HEAD.
O3_WATCH="a" O3_VERSIONING=suffix
check "suffix uses the module's last commit" "$(o3_version 1.4.2)" "1.4.2+$sha_a"
O3_WATCH="a b"
check "suffix follows watched dependencies" "$(o3_version 1.4.2)" "1.4.2+$sha_b"
O3_VERSIONING=strict
check "strict" "$(o3_version 1.4.2)" "1.4.2"
O3_VERSIONING=pr O3_PR_NUMBER=42 O3_WATCH=a
check "pr" "$(o3_version 1.4.2)" "1.4.2-pr42.$sha_a"
O3_VERSIONING=suffix O3_SUFFIX_SEP=-g
check "npm-safe separator" "$(o3_version 1.4.2)" "1.4.2-g$sha_a"
unset O3_SUFFIX_SEP
O3_VERSION_FROM="9.9.9+abc"
check "version.from wins" "$(o3_version 1.4.2)" "9.9.9+abc"
unset O3_VERSION_FROM
check "docker tag" "$(o3_tag 1.4.2+abc)" "1.4.2-abc"

# Outputs and registries
O3_OUTPUT="$repo/out.env"
o3_output version 1.4.2 2>/dev/null
o3_output image docker.io/x/api:1.4.2 2>/dev/null
check "outputs" "$(tr '\n' ' ' <"$O3_OUTPUT")" "version=1.4.2 image=docker.io/x/api:1.4.2 "
O3_REGISTRY_DOCKER_HUB_URL=docker.io/o3hub
check "registry lookup with a dash" "$(o3_reg docker-hub URL)" "docker.io/o3hub"

# Docker image reference (same function in version, build and publish)
eval "$(sed "s#/usr/local/lib/o3/o3.sh#$OZ/images/base/lib/o3.sh#" "$OZ/images/docker-buildx/phases/_docker.sh")"
O3_MODULE=api-container O3_IMAGE_NAME=api O3_PUBLISH_TO="docker-hub" O3_REGISTRY_DOCKER_HUB_TYPE=docker
check "image ref" "$(o3_image_ref 1.4.2+abc)" "docker.io/o3hub/api:1.4.2-abc"
O3_PUBLISH_TO=""
check "image ref without registry" "$(o3_image_ref 1.0.0)" "o3-local/api:1.0.0"

# Version file
cd a
check "no VERSION file" "$(o3_version_file)" "0.0.0"
printf '2.1.0\r\n' >VERSION
check "VERSION file, CRLF tolerated" "$(o3_version_file)" "2.1.0"
cd ..

# Dispatcher: unsupported phase, helper files hidden, contract
mkdir -p phases
printf '. "%s/images/base/lib/o3.sh"\no3_output built yes\n' "$OZ" >phases/build
echo 'echo helper' >phases/_helper.sh
sed "s#/usr/local/lib/o3/o3.sh#$OZ/images/base/lib/o3.sh#" "$OZ/images/base/bin/o3" >o3
check "contract lists phases, not helpers" "$(O3_IMAGE=t sh o3 --contract | sed -n 's/^phases=//p')" "build"
set +e
msg=$(O3_IMAGE=t sh o3 test 2>&1); code=$?
set -e
check "unsupported phase exit code" "$code" "64"
case "$msg" in *"phase 'test' is not supported by image t (supported: build)"*) echo "ok   unsupported phase message" ;; *) echo "FAIL message: $msg"; fail=1 ;; esac
set +e
O3_IMAGE=t sh o3 _helper.sh >/dev/null 2>&1; code=$?
set -e
check "helpers cannot be called as phases" "$code" "64"
: >"$O3_OUTPUT"
export O3_OUTPUT
sh o3 build 2>/dev/null
check "dispatcher runs the phase" "$(cat "$O3_OUTPUT")" "built=yes"

rm -rf "$repo"
exit $fail
