#!/usr/bin/env bash
# Runs the test that shares one brain between this mnemos and a released one
# from before decisions kept their versions (ADR 0052, section 7).
#
# usage: scripts/test-older-release.sh [version]
set -euo pipefail

# The last release without decision versions. It stays at this one: later
# releases know the versions and are not what the test is about.
version="${1:-v0.141.1}"

cd "$(dirname "$0")/.."
bin="$(mktemp -d)"
trap 'rm -rf "$bin"' EXIT
GOBIN="$bin" go install "go.klarlabs.de/mnemos/cmd/mnemos@${version}"

out="$(MNEMOS_TEST_OLDER_RELEASE="$bin/mnemos" go test -count=1 -v -run '^TestOlderReleaseOnTheSameBrain$' ./cmd/mnemos/ 2>&1)" || {
  echo "$out"
  exit 1
}
# A skipped or renamed test would pass without having tested anything.
grep -q -- '--- PASS: TestOlderReleaseOnTheSameBrain' <<<"$out" || {
  echo "$out"
  echo "the test did not run" >&2
  exit 1
}
echo "ok: ${version} and this mnemos share one brain"
