#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
site_dir="$repo_root/website"
dist_dir="$site_dir/dist"

echo "Building docs..."
(cd "$site_dir" && npm ci && npm run build)

touch "$dist_dir/.nojekyll"

tmp_index="$(mktemp)"
trap 'rm -f "$tmp_index"' EXIT

pushd "$dist_dir" >/dev/null
export GIT_INDEX_FILE="$tmp_index"
git --git-dir="$repo_root/.git" --work-tree="$PWD" read-tree --empty
git --git-dir="$repo_root/.git" --work-tree="$PWD" add -A .
tree="$(git --git-dir="$repo_root/.git" --work-tree="$PWD" write-tree)"
popd >/dev/null
unset GIT_INDEX_FILE

if git -C "$repo_root" show-ref --verify --quiet refs/heads/gh-pages; then
	parent="$(git -C "$repo_root" rev-parse refs/heads/gh-pages)"
	commit="$(git -C "$repo_root" commit-tree "$tree" -p "$parent" -m 'Deploy swarm-file-system docs website')"
else
	commit="$(git -C "$repo_root" commit-tree "$tree" -m 'Deploy swarm-file-system docs website')"
fi
git -C "$repo_root" update-ref refs/heads/gh-pages "$commit"
git -C "$repo_root" push --force origin refs/heads/gh-pages:refs/heads/gh-pages

echo "Docs deployed to https://mikeluu99.github.io/swarm-file-system/"
