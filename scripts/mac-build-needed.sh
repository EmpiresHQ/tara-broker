#!/bin/sh
# Decides whether the macOS build must run for a push.
# Usage: mac-build-needed.sh <event> <before> <after>
# Prints "true" or "false" and explains the decision on stderr.
set -eu

event=${1:-}
before=${2:-}
after=${3:-}

note() {
    printf 'mac-build-needed: %s\n' "$*" >&2
}

build() {
    note "$1"
    printf 'true\n'
    exit 0
}

skip() {
    note "$1"
    printf 'false\n'
    exit 0
}

if [ "$event" = "workflow_dispatch" ]; then
    build "manual dispatch"
fi
if [ "$event" != "push" ]; then
    build "event '$event' is not a push; building"
fi

zero=0000000000000000000000000000000000000000
if [ -z "$before" ] || [ "$before" = "$zero" ] || [ -z "$after" ]; then
    build "the previous commit is not known; building"
fi
if ! git cat-file -e "$before^{commit}" 2>/dev/null ||
    ! git cat-file -e "$after^{commit}" 2>/dev/null; then
    build "the changed files cannot be determined; building"
fi
if ! git merge-base --is-ancestor "$before" "$after" 2>/dev/null; then
    build "the base is not an ancestor of the pushed commit; building"
fi

status=0
git diff --quiet --no-renames "$before" "$after" -- macos/ .github/workflows/build.yml || status=$?
if [ "$status" -eq 0 ]; then
    skip "no changes in macos/ or .github/workflows/build.yml"
fi
if [ "$status" -eq 1 ]; then
    build "relevant files changed"
fi
build "the changed files could not be compared; building"
