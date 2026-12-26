#!/usr/bin/env bash
# Security gate: scan with the pinned nox and fail on net-new critical/high
# findings (anything .nox/baseline.json does not list). Run by warden's
# pre-push hook; merges go through warden, so this is the security check on
# the path to main.
#
# The nox version is pinned, and the archive is checked against a committed
# sha256 before it runs, every time. It must match the nox-version that
# .github/workflows/ci.yml passes to the shared go-ci workflow, because
# fingerprints differ between nox releases: a baseline written by one version
# looks entirely net-new to another.
#
#   NOX_GATE_WRITE_BASELINE=1 scripts/nox-gate.sh   # re-baseline to current findings
set -euo pipefail

NOX_VERSION=1.63.0
# From nox's checksums.txt for v1.63.0 (linux_amd64 matches the
# nox-sha256 in .github/workflows/ci.yml).
case "$(uname -s)/$(uname -m)" in
  Darwin/arm64)        plat=darwin_arm64; want=0a173a421ab8c108a3bd19da51e2bd6d70770a670bd6abaa24bbe178a4223bdd ;;
  Darwin/x86_64)       plat=darwin_amd64; want=1905894e5df6173671357f23df44c59b64d61dd055d384a6f40dd4919a55738c ;;
  Linux/x86_64)        plat=linux_amd64;  want=58c4f348675d2d965e6577bb5d040d387eea82e2d0a4baeb288721f1b0d1b453 ;;
  Linux/aarch64|Linux/arm64) plat=linux_arm64; want=af6a4d6eb95dd0bb33f10fceac65470e0b25eea873da4b5f2bb59c5cb171527d ;;
  *) echo "nox-gate: unsupported platform $(uname -s)/$(uname -m)" >&2; exit 1 ;;
esac

sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }

cache="${XDG_CACHE_HOME:-$HOME/.cache}/mnemos/nox/${NOX_VERSION}"
archive="${cache}/nox_${NOX_VERSION}_${plat}.tar.gz"
mkdir -p "$cache"
if [ ! -f "$archive" ] || [ "$(sha256 "$archive")" != "$want" ]; then
  url="https://github.com/nox-hq/nox/releases/download/v${NOX_VERSION}/nox_${NOX_VERSION}_${plat}.tar.gz"
  if ! curl -fsSL --retry 5 --retry-all-errors -o "${archive}.part" "$url"; then
    echo "nox-gate: could not download ${url}, after 5 retries; nothing was scanned" >&2
    exit 1
  fi
  mv "${archive}.part" "$archive"
fi
got="$(sha256 "$archive")"
if [ "$got" != "$want" ]; then
  echo "nox-gate: nox ${NOX_VERSION} archive sha256 ${got}, want ${want}; refusing to run it" >&2
  rm -f "$archive"
  exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
tar -xzf "$archive" -C "$work" nox

# nox exits non-zero on any unsuppressed finding at any severity; noxgate,
# not that exit code, decides what blocks.
"$work/nox" scan . -format json -output "$work/out" >/dev/null 2>&1 || true
[ -s "$work/out/findings.json" ] || { echo "nox-gate: scan produced no findings.json" >&2; exit 1; }

if [ "${NOX_GATE_WRITE_BASELINE:-}" = "1" ]; then
  go run ./tools/noxgate -findings "$work/out/findings.json" -write
  echo "nox-gate: baseline rewritten; cover any new entry in .nox/waivers.yaml"
else
  go run ./tools/noxgate -findings "$work/out/findings.json"
fi
