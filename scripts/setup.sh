#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export GOWORK=off CGO_ENABLED=1
export PATH="$PWD/.tools/bin:$PWD/.tools/go/bin:$PATH"
os=$(uname -s)
case $(uname -m) in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "Unsupported CPU: $(uname -m)" >&2; exit 1 ;;
esac

if [[ $os == Linux ]]; then
  if ! (for tool in cc make git python3 curl tar gzip sha256sum; do command -v "$tool" || exit 1; done
        python3 -c 'import sys; sys.exit(sys.version_info < (3,10))' && test -s /etc/ssl/certs/ca-certificates.crt) >/dev/null; then
    elevate=()
    if (( EUID != 0 )); then elevate=(sudo -n); fi
    "${elevate[@]}" apt-get update
    "${elevate[@]}" env DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates curl git make build-essential python3 gzip tar
  fi
fi
python3 -c 'import sys; sys.exit(0 if sys.version_info >= (3,10) else "Need Python 3.10+")'
git_help=$(LC_ALL=C git show-ref -h 2>&1 || true)
if [[ "$git_help" != *--exists* ]]; then
  echo "Release tests need Git with show-ref --exists. Upgrade Git or use Debian 13." >&2
  exit 1
fi
mkdir -p .tools/bin
tmp=$(mktemp -d .tools/setup.XXXXXXXX)
trap 'rm -rf "$tmp"' EXIT
fetch() {
  curl --retry 3 -fsSL "$1" -o "$tmp/archive"
  local digest=(sha256sum)
  if [[ $os == Darwin ]]; then digest=(shasum -a 256); fi
  printf '%s  %s\n' "$2" "$tmp/archive" | "${digest[@]}" -c -
  tar -xzf "$tmp/archive" -C "$tmp"
}

if [[ $(go env GOVERSION 2>/dev/null || true) != go1.27.5 ]]; then
  case "$os-$arch" in
    Linux-amd64) sum=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 ;;
    Linux-arm64) sum=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb ;;
    *) echo "Install Go 1.27.5 first" >&2; exit 1 ;;
  esac
  fetch "https://go.dev/dl/go1.27.5.linux-$arch.tar.gz" "$sum"
  if [[ -e .tools/go ]]; then mv .tools/go "$tmp/previous"; fi
  mv "$tmp/go" .tools/go
  hash -r
fi
test "$(go env GOVERSION)" = go1.27.5
if ! golangci-lint version 2>/dev/null | grep -q 'version 2\.16\.0 '; then
  case "$os-$arch" in
    Linux-amd64) sum=9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758 ;;
    Linux-arm64) sum=528fd13315d32c624407cbd1f8e0193cbb469c3911ff5c998fbc5a40091e1066 ;;
    Darwin-amd64) sum=7710ab59de86192b35ec8426689c2f872a76ee4bd9bb32d1b5250a46bcdbe073 ;;
    Darwin-arm64) sum=8f3104e0d219eab74e020263cc3b7a19f5b8868bbf4778ccce2eaaa86bfe5bcf ;;
    *) echo "Unsupported platform: $os" >&2; exit 1 ;;
  esac
  name=golangci-lint-2.16.0-$(echo "$os" | tr '[:upper:]' '[:lower:]')-$arch
  fetch "https://github.com/golangci/golangci-lint/releases/download/v2.16.0/$name.tar.gz" "$sum"
  install -m 755 "$tmp/$name/golangci-lint" .tools/bin/
fi
modules=$(make --no-print-directory -s modules)
for module in $modules; do
  (cd "$module" && go mod download && go mod verify)
done
