#!/usr/bin/env bash
# Build, package, and verify the candidate release assets.
# Run from the root of a clean Git checkout:
#   bash scripts/release-proof.sh <tag> <absolute-run-directory>

set -euo pipefail
export LC_ALL=C

# Keep caller build settings out of Go without putting proxy URLs in argv.
with_go_env() (
  set +x
  local name
  for name in PATH HOME TMPDIR XDG_CACHE_HOME GOCACHE GOMODCACHE GOPROXY \
    HTTP_PROXY HTTPS_PROXY NO_PROXY http_proxy https_proxy no_proxy SSL_CERT_FILE SSL_CERT_DIR; do
    if [ -n "${!name:-}" ]; then
      printf '%s\0' "$name=${!name}"
    fi
  done | env -i LC_ALL=C GOTOOLCHAIN=auto GOWORK=off GOENV=off \
    "$BASH" "${BASH_SOURCE[0]%/*}/release-proof-go.sh" "$@"
)

fail() {
  printf 'release-proof: %s\n' "$*" >&2
  exit 1
}

physical_directory() (
  cd -P "$1" || exit 1
  # The final slash protects trailing newlines from command substitution.
  printf '%s/' "$PWD"
)

git_path_reply() {
  local reply
  # Keep the final LF through command substitution, without hiding Git failures.
  reply=$(git rev-parse "$1" 2>/dev/null && printf '.') || return 1
  case "$reply" in
    ?*$'\n.') printf '%s/' "${reply%$'\n.'}" ;;
    *) return 1 ;;
  esac
}

require_linked_layout() {
  local top admin common worktrees backlink size parent
  local target=''
  local layout_error='invalid linked worktree layout'
  local backlink_error='invalid or unreadable linked worktree gitdir backlink'
  [[ -f "$ROOT_PHYS/.git" && ! -L "$ROOT_PHYS/.git" ]] || fail "$layout_error"
  top=$(git_path_reply --show-toplevel) || fail "cannot read Git top-level directory"
  admin=$(git_path_reply --absolute-git-dir) || fail "cannot read Git admin directory"
  common=$(git_path_reply --git-common-dir) || fail "cannot read Git common directory"
  # git_path_reply uses a final slash to preserve trailing path bytes.
  top=${top%/}
  admin=${admin%/}
  common=${common%/}
  [[ "$top" = /* && "$admin" = /* ]] || fail "$layout_error"
  [[ "$common" = /* ]] || common="$ROOT_PHYS/$common"
  top=$(physical_directory "$top" 2>/dev/null) || fail "$layout_error"
  admin=$(physical_directory "$admin" 2>/dev/null) || fail "$layout_error"
  common=$(physical_directory "$common" 2>/dev/null) || fail "$layout_error"
  worktrees=$(physical_directory "${common}worktrees" 2>/dev/null) || fail "$layout_error"
  admin=${admin%/}
  [[ "$top" -ef "$ROOT_PHYS/" && ! "$admin/" -ef "$common" && "${admin%/*}/" -ef "$worktrees" ]] || fail "$layout_error"

  backlink="$admin/gitdir"
  [[ -f "$backlink" && ! -L "$backlink" ]] || fail "$backlink_error"
  if [ "$UNAME_S" = Darwin ]; then
    size=$(stat -f '%z' "$backlink" 2>/dev/null) || fail "$backlink_error"
  else
    size=$(stat -c '%s' "$backlink" 2>/dev/null) || fail "$backlink_error"
  fi
  [[ "$size" =~ ^[0-9]+$ && ${#size} -le 5 ]] || fail "$backlink_error"
  # Limit the complete file to 64 KiB. A successful read found a NUL or overflow.
  # If opening fails, target stays empty and cannot match the checked size.
  (( 10#$size >= 1 && 10#$size <= 65536 )) || fail "$backlink_error"
  if IFS= read -r -d '' -n 65537 target 2>/dev/null < "$backlink"; then
    fail "$backlink_error"
  fi
  [[ ${#target} -eq $size && "$target" = *$'\n' ]] || fail "$backlink_error"
  target=${target%$'\n'}
  [ -n "$target" ] || fail "$backlink_error"
  [ "${target##*/}" = .git ] || fail "$layout_error"
  case "$target" in
    /*) parent="${target%/*}/" ;;
    */*) parent="$admin/${target%/*}/" ;;
    *) parent="$admin/" ;;
  esac
  parent=$(physical_directory "$parent" 2>/dev/null) || fail "$layout_error"
  [[ "$parent" -ef "$ROOT_PHYS/" ]] || fail "$layout_error"
}

if [ "$#" -ne 2 ]; then
  printf 'usage: release-proof.sh <tag> <absolute-run-directory>\n' >&2
  exit 2
fi

TAG=$1
RUN=$2

# The tag must be a strict vX.Y.Z version.
tag_rule='^v[0-9]+\.[0-9]+\.[0-9]+$'
if [[ "$TAG" =~ $tag_rule ]]; then
  :
else
  fail "tag must match vX.Y.Z: $TAG"
fi

# The run directory must be absolute and sit under an existing parent owned by
# the current user without group or other write permission.
case "$RUN" in
  /*) ;;
  *) fail "run directory must be absolute: $RUN" ;;
esac
case "$RUN" in
  */) fail "run directory must not end with a slash: $RUN" ;;
esac
PARENT=${RUN%/*}
PARENT=${PARENT:-/}
if [ ! -d "$PARENT" ]; then
  fail "run directory parent must be an existing directory: $PARENT"
fi
PARENT_PHYS=$(physical_directory "$PARENT") || fail "cannot resolve run directory parent: $PARENT"
PARENT_PHYS=${PARENT_PHYS%/}
RUN="${PARENT_PHYS%/}/${RUN##*/}"
# go version -m prints the executable path in a line-oriented header.
case "$RUN" in
  *$'\n'*) fail "resolved run directory path must not contain a newline" ;;
esac

# Run from the root of a Git work tree.
ROOT_PHYS=$(physical_directory "$PWD") || fail "cannot resolve repository root"
ROOT_PHYS=${ROOT_PHYS%/}
UNAME_S=$(uname -s)
LINKED=false
if [[ -f "$ROOT_PHYS/.git" && ! -L "$ROOT_PHYS/.git" ]]; then
  LINKED=true
  # Inspect the registration selected by this checkout, not by caller overrides.
  git_vars=$(git rev-parse --local-env-vars 2>/dev/null) || fail "cannot read Git repository environment names"
  while IFS= read -r name; do
    unset -- "$name" || fail "cannot unset Git repository environment"
  done <<< "$git_vars"
  # Git emits an empty line at the root. A sentinel preserves its LF.
  ROOT_PREFIX=$(git rev-parse --show-prefix 2>/dev/null && printf '.') || fail "not inside a Git work tree"
  [ "$ROOT_PREFIX" = $'\n.' ] || fail "run from the Git root"
  # A gitfile can select another worktree's index even when its HEAD matches.
  require_linked_layout
else
  ROOT_PREFIX=$(git rev-parse --show-prefix) || fail "not inside a Git work tree"
  [ -z "$ROOT_PREFIX" ] || fail "run from the Git root"
  [ -d "$ROOT_PHYS/.git" ] || fail "checkout must have a Git directory or a valid linked worktree gitfile"
fi

# The parent must stay outside the checkout, even through symlinks.
case "$PARENT_PHYS/" in
  "${ROOT_PHYS%/}/"*) fail "run directory parent must be outside the checkout: $PARENT_PHYS" ;;
esac

# The parent must belong to the current user and must not be group- or
# other-writable.
if [ "$UNAME_S" = Darwin ]; then
  PARENT_MODE=$(stat -f '%Lp' "$PARENT_PHYS") || fail "cannot read parent permissions: $PARENT_PHYS"
  PARENT_OWNER=$(stat -f '%u' "$PARENT_PHYS") || fail "cannot read parent owner: $PARENT_PHYS"
else
  PARENT_MODE=$(stat -c '%a' "$PARENT_PHYS") || fail "cannot read parent permissions: $PARENT_PHYS"
  PARENT_OWNER=$(stat -c '%u' "$PARENT_PHYS") || fail "cannot read parent owner: $PARENT_PHYS"
fi
case "$PARENT_MODE" in
  ''|*[!0-7]*) fail "unexpected parent mode ($PARENT_MODE): $PARENT_PHYS" ;;
esac
case "$PARENT_OWNER" in
  ''|*[!0-9]*) fail "unexpected parent owner ($PARENT_OWNER): $PARENT_PHYS" ;;
esac
CURRENT_UID=$(id -u) || fail "cannot determine current user id"
if [ "$PARENT_OWNER" != "$CURRENT_UID" ]; then
  fail "run directory parent must be owned by the current user (owner $PARENT_OWNER, current user $CURRENT_UID): $PARENT_PHYS"
fi
if (( 8#$PARENT_MODE & 8#022 )); then
  fail "run directory parent must not be group- or other-writable (mode $PARENT_MODE): $PARENT_PHYS"
fi

require_clean_checkout() {
  local status
  # Untracked and ignored files can still be Go source or embed inputs.
  status=$(git status --porcelain --untracked-files=normal --ignored=matching) || fail "git status failed"
  [ -z "$status" ] || fail "$1"
  # Git may omit edits to tracked files marked assume-unchanged (lowercase)
  # or skip-worktree (S) from status, including files left by a sparse checkout.
  local hidden
  hidden=$(git ls-files -v | awk '/^[a-zS] / { hidden = 1 } END { if (hidden) print "yes" }') || fail "cannot check Git index flags"
  [ -z "$hidden" ] || fail "cannot verify checkout with assume-unchanged or skip-worktree paths"
}

require_clean_checkout "checkout must be clean (including ignored files)"
HEAD=$(git rev-parse HEAD) || fail "git rev-parse HEAD failed"
case "$HEAD" in
  ''|*[!0-9a-f]*) fail "unexpected HEAD: $HEAD" ;;
esac

# The release workflow runs the current verifier against tagged source.
# Older tags still put the main package at the module root.
MAIN_SOURCE=cmd/psi/main.go
BUILD_TARGET=./cmd/psi
MODULE_PATH=github.com/hypernewbie/psi
PACKAGE_PATH=$MODULE_PATH/cmd/psi
if [ ! -e "$MAIN_SOURCE" ] && [ ! -L "$MAIN_SOURCE" ]; then
  MAIN_SOURCE=main.go
  BUILD_TARGET=.
  PACKAGE_PATH=$MODULE_PATH
fi
[ -f "$MAIN_SOURCE" ] && [ ! -L "$MAIN_SOURCE" ] || fail "expected a regular $MAIN_SOURCE"

# The tag must equal the single anchored version declaration.
MAIN_VERSION=$(awk '
  /^var version = "[0-9]+\.[0-9]+\.[0-9]+"$/ {
    count++
    version = $0
    sub(/^var version = "/, "", version)
    sub(/"$/, "", version)
  }
  END {
    if (count != 1) {
      exit 1
    }
    print version
  }
' "$MAIN_SOURCE") || fail "$MAIN_SOURCE must declare exactly one version line"
if [ "$TAG" != "v$MAIN_VERSION" ]; then
  fail "tag $TAG does not match $MAIN_SOURCE version $MAIN_VERSION"
fi
VERSION=$MAIN_VERSION

# Reserve the run directory; never reuse or delete existing output.
mkdir "$RUN" || fail "cannot create run directory: $RUN"
mkdir "$RUN/stage" || fail "cannot create stage directory: $RUN/stage"
WORK="$RUN/work"
mkdir "$WORK" || fail "cannot create work directory: $WORK"

# Resolve (and, if needed, download) the toolchain before starting workers.
GO_VERSION=$(with_go_env go env GOVERSION) || fail "cannot select Go toolchain"
printf 'release-proof: using %s\n' "$GO_VERSION"

TARGETS=(linux/amd64 linux/arm64 darwin/arm64 windows/amd64 windows/arm64)

build_target() {
  local target=$1
  local os=${target%%/*}
  local arch=${target#*/}
  local stem="psi_${VERSION}_${os}_${arch}"
  local exe_suffix=
  if [ "$os" = windows ]; then
    exe_suffix=.exe
  fi
  # The default executable keeps native symbols but omits DWARF.
  if ! with_go_env CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -mod=readonly -trimpath -buildvcs=true -ldflags=-w -o "$RUN/stage/$stem$exe_suffix" "$BUILD_TARGET"; then
    printf 'release-proof: build failed for %s (production)\n' "$target" >&2
    return 1
  fi
  # Only the archive of the full-symbol build is a release asset.
  if ! with_go_env CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -mod=readonly -trimpath -buildvcs=true -o "$WORK/${stem}_debug$exe_suffix" "$BUILD_TARGET"; then
    printf 'release-proof: build failed for %s (debug)\n' "$target" >&2
    return 1
  fi
}

# Check go version -m output against the expected module, target, and stamps.
check_metadata() {
  local target=$1
  local file=$2
  local metadata=$3
  local os=${target%%/*}
  local arch=${target#*/}
  if ! with_go_env go version -m "$file" > "$metadata"; then
    fail "cannot read build metadata for $target ($file)"
  fi
  if ! awk -v want_path="$PACKAGE_PATH" -v want_module="$MODULE_PATH" \
    -v want_os="$os" -v want_arch="$arch" -v want_head="$HEAD" -v want_toolchain="$GO_VERSION" '
    BEGIN {
      expected["GOOS"] = want_os
      expected["GOARCH"] = want_arch
      expected["CGO_ENABLED"] = "0"
      expected["-trimpath"] = "true"
      expected["vcs.revision"] = want_head
      expected["vcs.modified"] = "false"
    }
    # The header ends in the Go version; the executable path can contain spaces.
    NR == 1 {
      if ($NF != want_toolchain) bad = 1
      next
    }
    $1 == "path" {
      path_count++
      if (NF != 2 || $2 != want_path) bad = 1
      next
    }
    $1 == "mod" {
      mod_count++
      if (NF < 2 || $2 != want_module) bad = 1
      next
    }
    $1 == "build" {
      if (NF != 2) { bad = 1; next }
      eq = index($2, "=")
      if (eq == 0) { bad = 1; next }
      key = substr($2, 1, eq - 1)
      val = substr($2, eq + 1)
      if (key in expected) {
        seen[key]++
        if (val != expected[key]) bad = 1
      } else if (key == "vcs.time") {
        time_count++
        if (val == "") bad = 1
      }
      next
    }
    END {
      if (bad || path_count != 1 || mod_count != 1 || time_count != 1) exit 1
      for (key in expected) {
        if (seen[key] != 1) exit 1
      }
    }
  ' "$metadata"; then
    fail "build metadata check failed for $target ($file)"
  fi
}

package_target() {
  local target=$1
  local variant=$2
  local os=${target%%/*}
  local arch=${target#*/}
  local stem="psi_${VERSION}_${os}_${arch}"
  local binary_dir="$RUN/stage"
  if [ "$variant" = debug ]; then
    stem="${stem}_debug"
    binary_dir="$WORK"
  fi
  local exe=psi
  local standalone="$binary_dir/$stem"
  local archive="$RUN/stage/$stem.tar.gz"
  if [ "$os" = windows ]; then
    exe=psi.exe
    standalone="$binary_dir/$stem.exe"
    archive="$RUN/stage/$stem.zip"
  fi
  local scratch="$WORK/${os}_${arch}_$variant"
  local pack="$scratch/pack"
  local extract="$scratch/extract"

  printf 'release-proof: packaging %s (%s)\n' "$target" "$variant"
  mkdir "$scratch" || fail "cannot create scratch directory for $target"
  mkdir "$pack" || fail "cannot create pack directory for $target"
  mkdir "$extract" || fail "cannot create extract directory for $target"

  cp "$standalone" "$pack/$exe" || fail "cannot copy executable for $target"
  chmod 0755 "$pack/$exe" || fail "cannot set executable mode for $target"
  cp LICENSE "$pack/LICENSE" || fail "cannot copy LICENSE for $target"
  chmod 0644 "$pack/LICENSE" || fail "cannot set LICENSE mode for $target"
  mkdir "$pack/licenses" || fail "cannot create licenses directory for $target"
  cp internal/ac/LICENSE "$pack/licenses/ac.LICENSE" || fail "cannot copy ac license for $target"
  cp internal/loop/LICENSE "$pack/licenses/loop.LICENSE" || fail "cannot copy loop license for $target"
  cp cmd/catalog-bake/LICENSE.pi "$pack/licenses/pi.LICENSE" || fail "cannot copy pi license for $target"
  chmod 0644 "$pack/licenses/ac.LICENSE" "$pack/licenses/loop.LICENSE" "$pack/licenses/pi.LICENSE" || fail "cannot set license modes for $target"

  if [ "$os" = windows ]; then
    ( cd "$pack" && zip -X "$archive" "$exe" LICENSE licenses/ac.LICENSE licenses/loop.LICENSE licenses/pi.LICENSE > /dev/null ) || fail "cannot create archive for $target"
  else
    ( cd "$pack" && COPYFILE_DISABLE=1 tar -czf "$archive" "$exe" LICENSE licenses/ac.LICENSE licenses/loop.LICENSE licenses/pi.LICENSE ) || fail "cannot create archive for $target"
  fi

  local expected="$scratch/expected.txt"
  printf '%s\n' LICENSE licenses/ac.LICENSE licenses/loop.LICENSE licenses/pi.LICENSE "$exe" | sort > "$expected" || fail "cannot write expected member list for $target"

  local listed="$scratch/listed.txt"
  if [ "$os" = windows ]; then
    unzip -Z1 "$archive" | sort > "$listed" || fail "cannot list archive for $target"
  else
    tar -tzf "$archive" | sort > "$listed" || fail "cannot list archive for $target"
  fi
  if ! diff -u "$expected" "$listed"; then
    fail "archive inventory mismatch for $target"
  fi

  if [ "$os" = windows ]; then
    ( cd "$extract" && unzip -qq "$archive" ) || fail "cannot extract archive for $target"
  else
    ( cd "$extract" && tar -xzf "$archive" ) || fail "cannot extract archive for $target"
  fi

  for name in LICENSE licenses/ac.LICENSE licenses/loop.LICENSE licenses/pi.LICENSE "$exe"; do
    entry="$extract/$name"
    if [ -L "$entry" ] || [ ! -f "$entry" ]; then
      fail "archive member $name is not a regular non-link file for $target"
    fi
  done
  local member_count
  member_count=$(find "$extract" ! -type d | wc -l | tr -d ' ') || fail "cannot count extracted members for $target"
  if [ "$member_count" -ne 5 ]; then
    fail "unexpected extracted member count ($member_count) for $target"
  fi

  if [ "$os" != windows ]; then
    if [ ! -x "$standalone" ] || [ ! -x "$extract/$exe" ]; then
      fail "missing execute permission for $target"
    fi
    for name in LICENSE licenses/ac.LICENSE licenses/loop.LICENSE licenses/pi.LICENSE; do
      if [ -x "$extract/$name" ]; then
        fail "unexpected execute permission on $name for $target"
      fi
    done
  fi

  cmp -s "$extract/$exe" "$standalone" || fail "executable bytes differ for $target"
  cmp -s "$extract/LICENSE" LICENSE || fail "LICENSE bytes differ for $target"
  cmp -s "$extract/licenses/ac.LICENSE" internal/ac/LICENSE || fail "ac license bytes differ for $target"
  cmp -s "$extract/licenses/loop.LICENSE" internal/loop/LICENSE || fail "loop license bytes differ for $target"
  cmp -s "$extract/licenses/pi.LICENSE" cmd/catalog-bake/LICENSE.pi || fail "pi license bytes differ for $target"

  local metadata="$scratch/metadata.txt"
  check_metadata "$target" "$standalone" "$metadata"
  check_metadata "$target" "$extract/$exe" "$scratch/metadata-extracted.txt"

  local cpu_setting commit_time members archive_name
  cpu_setting=$(awk '$1 == "build" && $2 ~ /^GO(AMD64|ARM64)=/ { print $2; exit }' "$metadata") || fail "cannot read CPU stamp for $target"
  commit_time=$(awk '$1 == "build" && $2 ~ /^vcs\.time=/ { sub(/^vcs\.time=/, "", $2); print $2 }' "$metadata") || fail "cannot read time stamp for $target"
  members=$(awk '{ printf "%s%s", sep, $0; sep = " " } END { print "" }' "$expected") || fail "cannot format member list for $target"
  archive_name=${archive##*/}
  printf 'release-proof: verified %s: %s members=%s\n' "$target" "$archive_name" "$members"
  printf 'release-proof:   %s %s vcs.revision=%s vcs.time=%s vcs.modified=false\n' "$GO_VERSION" "${cpu_setting:-cpu-level=unreported}" "$HEAD" "$commit_time"
}

index=0
while [ "$index" -lt "${#TARGETS[@]}" ]; do
  failed=0
  first=${TARGETS[$index]}
  build_target "$first" &
  pid_first=$!
  index=$((index + 1))
  pid_second=""
  if [ "$index" -lt "${#TARGETS[@]}" ]; then
    second=${TARGETS[$index]}
    build_target "$second" &
    pid_second=$!
    index=$((index + 1))
  fi
  wait "$pid_first" || failed=1
  if [ -n "$pid_second" ]; then
    wait "$pid_second" || failed=1
  fi
  [ "$failed" -eq 0 ] || exit 1
done

# Archive commands must use the explicit options below, not caller defaults.
unset TAR_OPTIONS GZIP ZIPOPT UNZIP UNZIPOPT ZIPINFO ZIPINFOOPT
for target in "${TARGETS[@]}"; do
  package_target "$target" production
  package_target "$target" debug
done

# Compare the expected asset names with the staged files.
asset_names="$WORK/asset-names.txt"
for target in "${TARGETS[@]}"; do
  os=${target%%/*}
  arch=${target#*/}
  stem="psi_${VERSION}_${os}_${arch}"
  if [ "$os" = windows ]; then
    printf '%s\n' "$stem.exe" "$stem.zip" "${stem}_debug.zip"
  else
    printf '%s\n' "$stem" "$stem.tar.gz" "${stem}_debug.tar.gz"
  fi
done | sort > "$asset_names" || fail "cannot write expected asset list"

stage_names="$WORK/stage-names.txt"
ls -1A "$RUN/stage" > "$stage_names" || fail "cannot list stage directory"
if ! diff -u "$asset_names" "$stage_names"; then
  fail "stage inventory mismatch"
fi

# Hash the staged files in sorted order and verify the manifest.
SUMS="$RUN/stage/SHA256SUMS"
: > "$SUMS" || fail "cannot create SHA256SUMS"
while IFS= read -r name; do
  line=$(cd "$RUN/stage" && sha256sum "$name") || fail "cannot hash $name"
  printf '%s\n' "$line" >> "$SUMS" || fail "cannot write SHA256SUMS"
done < "$asset_names"

manifest_names="$WORK/manifest-names.txt"
awk '
  NF != 2 || length($1) != 64 || $1 ~ /[^0-9a-f]/ { bad = 1 }
  { print $2 }
  END { if (bad) exit 1 }
' "$SUMS" > "$manifest_names" || fail "malformed SHA256SUMS"
if ! diff -u "$asset_names" "$manifest_names"; then
  fail "SHA256SUMS filename list does not match stage inventory"
fi
( cd "$RUN/stage" && sha256sum -c SHA256SUMS ) || fail "checksum verification failed"

# Recheck state, then publish the result by renaming stage to assets.
if [ -e "$RUN/assets" ] || [ -L "$RUN/assets" ]; then
  fail "run directory already contains assets: $RUN/assets"
fi
if [ "$LINKED" = true ]; then
  require_linked_layout
fi
require_clean_checkout "checkout changed during proof"
FINAL_HEAD=$(git rev-parse HEAD) || fail "git rev-parse HEAD failed"
if [ "$FINAL_HEAD" != "$HEAD" ]; then
  fail "HEAD changed during proof"
fi
mv "$RUN/stage" "$RUN/assets" || fail "cannot rename stage to assets"
if [ ! -d "$RUN/assets" ] || [ -e "$RUN/stage" ] || [ -L "$RUN/stage" ]; then
  fail "unexpected state after rename"
fi
printf 'release-proof: assets ready: %s\n' "$RUN/assets"
