#!/usr/bin/env bash
set -euo pipefail

fail() {
  printf '%s\n' "$*" >&2
  exit 1
}

dry_run=false
case "${1:-}" in
  --dry-run) dry_run=true ;;
  -h|--help)
    printf '%s\n' 'Usage: scripts/release.sh [--dry-run]' \
      'Publish the version committed in wails.json by pushing main and its release tag to origin.'
    exit 0
    ;;
  "") ;;
  *) fail "Usage: scripts/release.sh [--dry-run]" ;;
esac
[[ $# -le 1 ]] || fail "Usage: scripts/release.sh [--dry-run]"

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
[[ "$(git symbolic-ref --quiet --short HEAD)" == main ]] || fail "Switch to main before publishing."
[[ -z "$(git status --porcelain --untracked-files=all)" ]] ||
  fail "Commit the intended release changes before publishing."

commit="$(git rev-parse HEAD)"
version="$(git show "$commit:wails.json" | jq -er '.info.productVersion | strings')"
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] ||
  fail "Expected info.productVersion in wails.json to have the form X.Y.Z."
tag="v$version"

if ! git show "$commit:CHANGELOG.md" | awk -v heading="## [$tag]" '
  index($0, heading " - ") == 1 { found = 1; next }
  /^## / && found { exit }
  found && /[^[:space:]]/ { has_notes = 1 }
  END { exit !has_notes }
'; then
  fail "Add a non-empty $tag section to CHANGELOG.md before publishing."
fi

tag_ref="refs/tags/$tag"
if git show-ref --verify --quiet "$tag_ref"; then
  fail "Local tag $tag already exists."
fi
push_remote="$(git remote get-url --push origin)"
remote_tag="$(git ls-remote --refs "$push_remote" "$tag_ref")"
[[ -z "$remote_tag" ]] || fail "Tag $tag already exists on origin."

# Publish the exact commit checked above. A rejected branch or tag blocks both updates.
printf 'Release %s · %s\n' "$tag" "$commit"
set -- --atomic
if "$dry_run"; then
  set -- "$@" --dry-run
fi
git -c push.followTags=false push "$@" origin "$commit:refs/heads/main" "$commit:$tag_ref"

if ! "$dry_run"; then
  printf 'Release tag pushed. Follow the build in GitHub Actions under Release TermFerry.\n'
fi
