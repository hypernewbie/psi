#!/usr/bin/env bash
# Choose a pushed version tag and start the draft release workflow.
set -euo pipefail
export LC_ALL=C

if [ "$#" -ne 0 ]; then
  printf 'usage: select-release.sh\n' >&2
  exit 2
fi

repo=hypernewbie/psi
candidates=$(gh api --hostname github.com --paginate "repos/$repo/tags?per_page=100" --jq '.[].name' |
  awk '/^v[0-9]+\.[0-9]+\.[0-9]+$/')
if [ -z "$candidates" ]; then
  printf 'select-release: no pushed version tags found\n' >&2
  exit 1
fi

tags=()
while IFS= read -r tag; do
  tags+=("$tag")
done <<< "$candidates"

PS3='Choose a tag to start its draft release, or Cancel: '
select tag in "${tags[@]}" Cancel; do
  case "$tag" in
    Cancel) exit 0 ;;
    '') printf 'select-release: choose one of the listed numbers\n' >&2 ;;
    *) exec gh workflow run release.yml --repo "github.com/$repo" --raw-field "tag=$tag" ;;
  esac
done
