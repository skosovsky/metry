#!/bin/bash
# Isolated, exact-source releases. No caller files or refs are changed.
set -euo pipefail
export GOWORK=off GIT_ALLOW_PROTOCOL=https:file GIT_NO_REPLACE_OBJECTS=1
unset MAKEFLAGS MFLAGS MAKEOVERRIDES MODULES GOFLAGS
for signing_key in commit.gpgSign tag.gpgSign push.gpgSign; do
  n=${GIT_CONFIG_COUNT:-0}
  export "GIT_CONFIG_KEY_$n=$signing_key" "GIT_CONFIG_VALUE_$n=false" GIT_CONFIG_COUNT=$((n+1))
done
git() { command git -c commit.gpgSign=false -c tag.gpgSign=false -c push.gpgSign=false "$@"; }
umask 077
fail() { echo "release: $*" >&2; exit 1; }
for key in GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE GIT_CONFIG; do
  [[ -z ${!key:-} ]] || fail "unsupported repository selector: $key"
done
repo=$(git rev-parse --show-toplevel)
cd "$repo"
common=$(git rev-parse --git-common-dir)
[[ "$common" = /* ]] || common="$repo/$common"
base="$common/library-releases"
[[ ! -L "$base" ]] || fail 'state directory must not be a symlink'
mkdir -p "$base"
for legacy in "$common"/*-releases; do
  [[ "$legacy" == "$base" ]] && continue
  [[ ! -e "$legacy/active" && ! -e "$legacy/shell-active" ]] || fail "legacy active release at $legacy; inspect/finish with the previous tooling revision"
done
active="$base/active"
lock="$base/lock"
mkdir "$lock" 2>/dev/null || fail "another release is running; inspect stale lock manually: $lock"
trap 'rmdir "$lock" 2>/dev/null || true' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
put() {
  [[ ! -L "$active/$1" && ! -L "$active/$1.tmp" ]] || fail "record must not be a symlink: $1"
  printf '%s\n' "$2" > "$active/$1.tmp"; mv "$active/$1.tmp" "$active/$1"
}
get() {
  local value
  [[ -f "$active/$1" && ! -L "$active/$1" ]] || fail "invalid record $1"
  value=$(cat "$active/$1") || fail "unreadable record $1"
  [[ -n "$value" ]] && printf '%s\n' "$value" | cmp -s - "$active/$1" || fail "truncated record $1"
  printf '%s\n' "$value"
}
clean() {
  local state
  state=$(git status --porcelain --untracked-files=no) || fail 'cannot read caller status'
  [[ -z "$state" ]] || fail 'tracked files and index must be clean'
}
clean_candidate() {
  local state
  state=$(git -C "$checkout" status --porcelain --untracked-files=all --ignored --ignore-submodules=none) || fail 'cannot read candidate status'
  [[ -z "$state" ]] || fail 'candidate is dirty'
  state=$(git -C "$checkout" ls-files -v | awk '$1 != "H" {print "masked"; exit}') || fail 'cannot inspect candidate index'
  [[ -z "$state" ]] || fail 'candidate contains masked paths'
}
local_tag() {
  if git -C "$1" show-ref --exists "$2" 2>/dev/null; then
    git -C "$1" show-ref --verify --hash "$2" || fail 'cannot read tag'
  else
    [[ $? == 2 ]] || fail 'cannot query local tags'
  fi
}
absent_tag() {
  local value
  value=$(local_tag "$repo" "$1") || fail 'cannot query local tags'
  [[ -z "$value" ]] || fail "local tag collision: $1"
}
resumable() {
  local status
  status=$(get status) || fail 'invalid status'
  case "$status" in
    none|complete) ;;
    *) fail 'run inspect before resuming an unknown/colliding publication' ;;
  esac
}
main_source() {
  [[ $(git symbolic-ref --quiet HEAD) == refs/heads/main ]] || fail 'release requires local main checkout'
  git merge-base --is-ancestor "$source" refs/heads/main || fail 'source must belong to local main'
}
destination() {
  local raw effective url
  raw=$(git config --get-all remote.origin.url) || fail 'missing origin'
  [[ -n "$raw" && "$raw" != *$'\n'* ]] || fail 'single origin required'
  effective=$(git config --get-all remote.origin.pushurl) || [[ $? == 1 ]] || fail "cannot inspect push URL"
  [[ -z "$effective" || "$effective" == "$raw" ]] || fail 'distinct push destination'
  [[ $(git remote get-url --all origin) == "$raw" && $(git remote get-url --push --all origin) == "$raw" ]] || fail 'rewritten origin'
  case "$raw" in
    https://github.com/skosovsky/metry.git|git@github.com:skosovsky/metry.git|ssh://git@github.com/skosovsky/metry.git)
      url=https://github.com/skosovsky/metry.git ;;
    /*) url=$raw ;;
    *) fail 'unsupported origin' ;;
  esac
  printf '%s\n' "$url"
}
remote=$(destination)
check_url() {
  local dir=$1 url=$2
  local prefixes prefix key values keys
  keys=$(git -C "$dir" config --name-only --get-regexp '^remote\.') || [[ $? == 1 ]] || fail 'cannot inspect remotes'
  while IFS= read -r key; do
    [[ "$key" != "remote.$url."* ]] || fail 'URL aliases a configured remote'
  done <<< "$keys"
  [[ $(git -C "$dir" ls-remote --get-url -- "$url") == "$url" ]] || fail 'URL rewrite rejected'
  prefixes=$(git -C "$dir" config --get-regexp --name-only '^url\..*\.(pushinsteadof|insteadof)$') || [[ $? == 1 ]] || fail 'cannot inspect Git rewrites'
  if [[ -n "$prefixes" ]]; then
    while IFS= read -r key; do
      values=$(git -C "$dir" config --get-all "$key") || fail 'invalid rewrite'
      while IFS= read -r prefix; do
        [[ "$url" != "$prefix"* ]] || fail 'URL rewrite rejected'
      done <<< "$values"
    done <<< "$prefixes"
  fi
}
check_url "$repo" "$remote"
remote_main() {
  local rows
  rows=$(git ls-remote --refs -- "$remote" refs/heads/main) || return 1
  remote_oid=$(printf '%s\n' "$rows" | awk '$2=="refs/heads/main" {print $1}')
  [[ "$remote_oid" =~ ^[0-9a-f]{40}$ ]] || return 1
  git -C "$checkout" fetch --quiet --no-tags -- "$remote" "$remote_oid" || return 1
}
fast_forward() {
  remote_main || fail 'cannot read existing remote main'
  git -C "$checkout" merge-base --is-ancestor "$remote_oid" "$source" || fail 'remote main cannot fast-forward to selected source'
  put remote-main "$remote_oid"
}
observe() {
  local rows ref oid found count=0 total=0 delivered=0
  if ! remote_main; then put status unknown; return 1; fi
  if git -C "$checkout" merge-base --is-ancestor "$source" "$remote_oid"; then
    delivered=1
  elif [[ $? != 1 ]]; then
    put status unknown
    return 1
  fi
  if ! rows=$(git ls-remote --refs -- "$remote" 'refs/tags/*'); then put status unknown; return 1; fi
  while IFS=' ' read -r ref oid; do
    [[ -n "$ref" ]] || continue
    total=$((total+1))
    found=$(printf '%s\n' "$rows" | awk -v r="$ref" '$2==r {print $1}') || { put status unknown; return 1; }
    if [[ -n "$found" && "$found" != "$oid" ]]; then put status collision; return 1; fi
    [[ -z "$found" ]] || count=$((count+1))
  done < "$active/refs"
  if (( total == 0 )) || [[ "$total" != "$(awk 'END {print NR}' "$active/modules")" ]]; then put status unknown; return 1; fi
  if (( count == total && delivered == 1 )); then put status complete
  elif (( count == 0 && delivered == 1 )) && [[ -e "$active/attempted" && "$(get baseline)" != "$source" ]]; then put status partial
  elif (( count == 0 )); then put status none
  else put status partial; fi
}
load() {
  [[ -d "$active" && ! -L "$active" ]] || fail 'no active shell release'
  [[ $(get format) == 4 ]] || fail 'unsupported active record format; recover using its original tooling revision'
  [[ $(get branch) == refs/heads/main ]] || fail 'release branch record changed'
  [[ $(get remote) == "$remote" ]] || fail 'origin destination changed'
  phase=$(get phase)
  [[ "$phase" == preparing || "$phase" == prepared ]] || fail 'invalid release phase'
  status=$(get status)
  case "$status" in
    none|unknown|collision|partial|complete) ;;
    *) fail 'invalid release status' ;;
  esac
  source=$(get source); version=$(get version); kind=$(get kind)
  [[ "$source" =~ ^[0-9a-f]{40}$ && "$version" =~ ^v[01]\.[0-9]+\.[0-9]+$ ]] || fail 'invalid source/version record'
  [[ "$kind" == patch || "$kind" == break ]] || fail 'invalid release kind'
  checkout="$active/checkout"
  [[ -d "$checkout/.git" && ! -L "$checkout" && ! -L "$checkout/.git" ]] || fail 'invalid candidate checkout'
  check_url "$checkout" "$remote"
}
verify_inventory() {
  local actual
  actual=$(cd "$checkout" && make --no-print-directory -s modules) || fail 'module discovery failed'
  [[ -n "$actual" && "$actual" == "$1" ]] || fail 'module inventory record changed'
}
validate() {
  local candidate parent changed path expected module ref allowed inventory
  inventory=$(get modules)
  refs=("$source:refs/heads/main")
  candidate=$(get candidate)
  [[ "$candidate" =~ ^[0-9a-f]{40}$ && $(git -C "$checkout" rev-parse HEAD) == "$candidate" ]] || fail 'candidate identity changed'
  clean_candidate
  verify_inventory "$inventory"
  expected=$(while read -r module; do
    (cd "$checkout/$module" && go list -m -f '{{.Path}}') || exit 1
  done <<< "$inventory")
  [[ "$expected" == "$(get module-paths)" ]] || fail 'module path record changed'
  if [[ "$candidate" != "$source" ]]; then
    parent=$(git -C "$checkout" rev-list --parents -n 1 HEAD)
    [[ "$parent" == "$candidate $source" ]] || fail 'candidate ancestry changed'
  fi
  expected=$(while IFS= read -r module; do
    ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
    printf '%s %s\n' "$ref" "$candidate"
  done <<< "$inventory")
  [[ "$(get refs)" == "$expected" ]] || fail 'ref inventory record changed'
  allowed=$(while IFS= read -r module; do
    if [[ "$module" == . ]]; then printf 'go.mod\ngo.sum\n'; else printf '%s/go.mod\n%s/go.sum\n' "$module" "$module"; fi
  done <<< "$inventory")
  [[ "$(get files)" == "$allowed" ]] || fail 'manifest allowlist record changed'
  changed=$(git -C "$checkout" diff --name-only "$source" "$candidate")
  while IFS= read -r path; do
    [[ -z "$path" ]] || grep -Fxq -- "$path" <<< "$allowed" || fail "unexpected candidate file: $path"
  done <<< "$changed"
  while IFS=' ' read -r ref oid; do
    refs+=("$candidate:$ref")
    [[ "$oid" == "$candidate" ]] || fail 'ref record changed'
    [[ $(git -C "$checkout" rev-parse "$ref") == "$candidate" ]] || fail 'candidate tag changed'
  done <<< "$expected"
}
seal() {
  local module ref oid existing
  [[ ! -L "$active/refs" ]] || fail "invalid refs path"
  : > "$active/refs"
  while IFS= read -r module; do
    ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
    oid=$(get candidate)
    existing=$(local_tag "$checkout" "$ref") || fail "cannot read isolated tag"
    [[ -z "$existing" || "$existing" == "$oid" ]] || fail "isolated tag collision: $ref"
    [[ -n "$existing" ]] || git -C "$checkout" update-ref "$ref" "$oid" "$(printf '%040d' 0)"
    printf '%s %s\n' "$ref" "$oid" >> "$active/refs"
  done < "$active/modules"
}
prepare() {
  local module modpath dependency canonical file
  # Rebuild incomplete preparation from the same immutable source in the owned checkout.
  git -C "$checkout" reset --hard --quiet "$source"
  git -C "$checkout" clean -fdq
  clean_candidate
  for file in modules module-paths; do get "$file" >/dev/null; done
  verify_inventory "$(get modules)"

  [[ ! -L "$active/files" ]] || fail "invalid files path"
  : > "$active/files"
  while IFS= read -r module; do
    [[ "$module" == . || "$module" =~ ^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$ ]] || fail "invalid module: $module"
    [[ "$module" != *..* ]] || fail 'invalid module traversal'
    modpath="$checkout/$module/go.mod"
    [[ -f "$modpath" && ! -L "$modpath" ]] || fail "invalid manifest: $module"
    [[ ! -L "$checkout/$module/go.sum" ]] || fail "symlink go.sum"
    canonical=$(cd "$checkout/$module" && go mod edit -print)
    while IFS= read -r dependency; do
      [[ -n "$dependency" ]] || continue
      if printf '%s\n' "$canonical" | awk -v p="$dependency" '$1=="require" && $2==p {found=1} $1=="require" && $2=="(" {block=1;next} block && $1==")" {block=0} block && $1==p {found=1} END {exit !found}'; then
        (cd "$checkout/$module" && go mod edit "-require=$dependency@$version")
      fi
      (cd "$checkout/$module" && go mod edit "-dropreplace=$dependency")
    done < "$active/module-paths"
    file=go.mod; [[ "$module" == . ]] || file="$module/go.mod"
    printf '%s\n' "$file" >> "$active/files"
    if [[ "$module" == . ]]; then printf 'go.sum\n' >> "$active/files"; else printf '%s/go.sum\n' "$module" >> "$active/files"; fi
  done < "$active/modules"
  (cd "$checkout" && python3 scripts/candidate.py "$active")
  while IFS= read -r file; do
    [[ ! -L "$checkout/$file" ]] || fail "manifest must not be a symlink: $file"
    if [[ -f "$checkout/$file" ]]; then git -C "$checkout" add -- "$file"; fi
  done < "$active/files"
  if git -C "$checkout" diff --cached --quiet; then
    :
  else
    [[ $? == 1 ]] || fail 'cannot read staged manifests'
    git -C "$checkout" commit --no-gpg-sign --quiet -m "chore: release $version"
  fi
  put candidate "$(git -C "$checkout" rev-parse HEAD)"
  seal
  put phase prepared
}
next_version() {
    rows=$(git ls-remote --refs -- "$remote" 'refs/tags/*')
    version=$(printf '%s\n' "$rows" | python3 -c '
import re
import sys

def roots():
    for line in sys.stdin:
        if not line.strip():
            continue
        oid, ref = line.split()
        match = re.fullmatch(r"refs/tags/v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", ref)
        if match:
            yield tuple(map(int, match.groups()))

major, minor, patch = max(roots(), default=(0, 0, 0))
if sys.argv[1] == "patch" and major < 2:
    patch += 1
elif sys.argv[1] == "break" and major == 0:
    minor, patch = minor + 1, 0
else:
    sys.exit("v2+ requires a semantic import-version migration")
print(f"v{major}.{minor}.{patch}")
' "$kind")
}
check_notice() {
  if [[ "$kind" == break ]]; then
    file="docs/releases/$version/NOTICE.md"
    [[ $(git ls-tree "$source" -- "$file" | awk '{print $1}') == 100644 ]] || fail 'missing tracked NOTICE'
    git show "$source:$file" | awk -v v="$version" 'NR==1 && $1=="#" && $2=="metry" && $NF==v {ok=1} END{exit !ok}' || fail 'wrong NOTICE version'
  fi
}
remote_tag_absent() {
  local found
  found=$(printf '%s\n' "$rows" | awk -v r="$1" '$2==r {print $1}') || fail 'cannot verify remote tags'
  [[ -z "$found" ]] || fail "remote tag collision: $1"
}
fresh() {
  [[ "$(destination)" == "$remote" ]] || fail 'destination changed'
  check_url "$repo" "$remote"
  check_url "$checkout" "$remote"
  fast_forward
  next_version
  [[ "$version" == "$(get version)" ]] || fail 'remote version changed'
  check_notice
  for pair in "${refs[@]:1}"; do
    ref=${pair#*:}
    remote_tag_absent "$ref"
    absent_tag "$ref"
  done
}
proof() {
  get source
  get version
  get kind
  get remote
  get candidate
  get modules
  get module-paths
}
gate() {
  if [[ -e "$active/passed" || -L "$active/passed" ]]; then
    [[ "$(get passed)" == "$(proof)" ]] || fail 'candidate proof changed'
    return
  fi
  for target in modules lint test test-integration test-e2e test-live vuln cover fuzz bench; do
    validate
    (cd "$checkout" && make "$target") 2>&1 | tee "$active/$target.log"
  done
  validate
  put passed "$(proof)"
}
operation=${1:-}
case "$operation" in
 abandon)
  load
  inventory=$(get modules)
  verify_inventory "$inventory"
  [[ ! -e "$active/attempted" && $(get status) == none ]] || fail 'cannot abandon attempted or ambiguous release'
  remote_main && [[ "$remote_oid" == "$(get baseline)" ]] || fail 'main changed'
  rows=$(git ls-remote --refs -- "$remote" 'refs/tags/*')
  while read -r module; do
    ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
    remote_tag_absent "$ref"
  done <<< "$inventory"
  mkdir -p "$base/history"
  mv "$active" "$(mktemp -d "$base/history/abandoned.XXXXXXXX")/"
  exit 0;;
 inspect)
  load
  if [[ $(get phase) == prepared ]]; then
    validate
    observe || true
  else
    printf 'Preparation incomplete. Remote delivery has not been verified.\n'
  fi
  for field in format branch remote-main source version kind phase candidate status; do [[ ! -f "$active/$field" ]] || printf '%s: %s\n' "$field" "$(get "$field")"; done
  exit 0;;
 finish)
  load; clean; validate
  [[ "$(get passed)" == "$(proof)" ]] || fail 'missing proof'
  observe || fail 'cannot confirm publication'
  [[ $(get status) == complete ]] || fail 'publication is not complete'
  mkdir -p "$base/history"; mv "$active" "$base/history/$version-$(get candidate)-shell"; exit 0;;
 resume)
  load; clean; main_source
  resumable;;
 patch|break)
  clean
  [[ -z ${2:-} || "$2" =~ ^[0-9a-f]{40}$ ]] || fail 'RELEASE_SOURCE must be a full commit SHA'
  requested=$(git rev-parse --verify "${2:-HEAD}^{commit}")
  source="$requested"; main_source
  if [[ -e "$active" ]]; then
    load
    [[ "$source" == "$requested" && "$kind" == "$operation" ]] || fail 'finish or resume the existing candidate first'
    resumable
  else
    kind=$operation
    next_version
    check_notice
    [[ ! -L "$active" ]] || fail 'invalid active path'
    active=$(mktemp -d "$base/preflight.XXXXXXXX")
    put format 4; put branch refs/heads/main
    put source "$source"; put version "$version"; put kind "$kind"; put remote "$remote"; put phase preparing; put status none
    checkout="$active/checkout"
    git init --quiet "$checkout"
    check_url "$checkout" "$remote"
    check_url "$checkout" "$repo"
    git -C "$checkout" fetch --quiet --no-tags "$repo" "$source"
    git -C "$checkout" config core.hooksPath /dev/null
    git -C "$checkout" checkout --quiet --detach "$source"
    for key in user.name user.email; do
      value=$(git config --get "$key" || true); [[ -z "$value" ]] || git -C "$checkout" config "$key" "$value"
    done
    (cd "$checkout" && unset MAKEFLAGS MAKEOVERRIDES MODULES && make --no-print-directory -s modules) > "$active/modules"
    [[ $(head -n 1 "$active/modules") == . && $(sort "$active/modules" | uniq -d | wc -l | tr -d ' ') == 0 ]] || fail 'invalid release module inventory'
    : > "$active/module-paths"
    while IFS= read -r module; do
      [[ "$module" == . || "$module" =~ ^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$ ]] || fail 'invalid module directory'
      [[ "$module" != *..* ]] || fail 'invalid module traversal'
      file=go.mod; [[ "$module" == . ]] || file="$module/go.mod"
      mode=$(git -C "$checkout" ls-tree "$source" -- "$file" | awk '{print $1}')
      [[ "$mode" == 100644 || "$mode" == 100755 ]] || fail "manifest must be a tracked regular file: $file"
      path=$(cd "$checkout/$module" && go list -m -f '{{.Path}}')
      [[ "$module" == . || "$path" == "$(head -n 1 "$active/module-paths")/$module" ]] || fail "unexpected module path: $path"
      printf '%s\n' "$path" >> "$active/module-paths"
      ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
      absent_tag "$ref"
      remote_tag_absent "$ref"
    done < "$active/modules"
    fast_forward
    put baseline "$(get remote-main)"
    mv "$active" "$base/active"
    active="$base/active"; checkout="$active/checkout"
  fi;;
 *) fail 'usage: release.sh patch|break [SOURCE] | inspect|resume|finish|abandon';;
esac
check_notice
cache=$(go env GOMODCACHE)
proxy=$(python3 -c 'from pathlib import Path; import sys; print(",".join(Path(p).as_uri() for p in sys.argv[1:]))' "$active/proxy" "$cache/cache/download")
export GOPROXY="$proxy,https://proxy.golang.org" GOSUMDB=sum.golang.org GONOSUMDB="$(head -1 "$active/module-paths")"
export GOFLAGS=-modcacherw GOMODCACHE="$active/cache" GONOPROXY=none GOPRIVATE= GOENV=off
phase=$(get phase)
[[ "$phase" == preparing || "$phase" == prepared ]] || fail 'invalid phase'
if [[ "$phase" == preparing ]]; then
  if [[ -f "$active/candidate" ]]; then
    [[ $(git -C "$checkout" rev-parse HEAD) == "$(get candidate)" ]] || fail 'interrupted candidate identity changed'
    clean_candidate
    seal; validate; put phase prepared
  else prepare; fi
fi
validate
observe || fail "publication $(get status); inspect before retry"
if [[ $(get status) == complete ]]; then
  gate
else
  [[ $(get status) == none ]] || fail 'partial delivery, cannot fast-forward safely'
  fresh
  gate
  fresh
  printf 'Source: %s\nCandidate: %s\nVersion: %s\nDestination: %s\n' "$source" "$(get candidate)" "$version" "$remote"
  printf 'refs/heads/main %s\n' "$source"
  cat "$active/refs"
  read -r -p 'Publish these exact refs? [y/N] ' answer
  [[ "$answer" == y || "$answer" == Y ]] || fail 'aborted; candidate retained'
  clean; main_source; validate; fresh
  [[ "$(get passed)" == "$(proof)" ]] || fail 'missing proof'
  put attempted yes
  put status unknown
  git -C "$checkout" push --atomic --no-signed --no-follow-tags -- "$remote" "${refs[@]}" || true
  observe || fail 'publication unknown/collision; run inspect'
  [[ $(get status) == complete ]] || fail "publication $(get status); candidate retained"
fi
printf 'Published and verified remote refs for %s (%s). Run release.sh finish to archive the record.\n' "$version" "$(get candidate)"
