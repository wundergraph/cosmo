#!/bin/bash

# Points the `latest` file on the wgc-releases branch at a wgc release, which
# the install script reads to resolve the latest version. A version older than
# or equal to the current one leaves the file as it is, so rerunning an old
# release cannot downgrade it. The branch must already exist.
#
# Required environment variables:
#   VERSION: The released wgc version (e.g., 0.140.0)
#   REPOSITORY: GitHub repository (e.g., owner/repo)
#   GH_TOKEN: Token that can write contents of REPOSITORY, read by `gh`

set -euo pipefail

VERSION="${VERSION:?VERSION environment variable is required}"
REPOSITORY="${REPOSITORY:?REPOSITORY environment variable is required}"
BRANCH=wgc-releases
RELEASE_VERSION_PATTERN='^[0-9]+\.[0-9]+\.[0-9]+$'

if [[ ! "$VERSION" =~ $RELEASE_VERSION_PATTERN ]]; then
  echo "VERSION must look like 1.2.3, got '$VERSION'" >&2
  exit 1
fi

# Empty when the branch has no `latest` file yet. Fails when the branch does not exist.
latest_file_sha=$(gh api "repos/$REPOSITORY/git/trees/$BRANCH" --jq '.tree[] | select(.path == "latest") | .sha')

# Writes VERSION to the `latest` file. Creates the file when called without
# arguments. Replaces it when called with `-f sha=<sha of the current file>`.
publish() {
  local content
  content=$(printf '%s\n' "$VERSION" | base64) # GitHub API requires base64 for API updates
  gh api --method PUT "repos/$REPOSITORY/contents/latest" \
    -f branch="$BRANCH" \
    -f message="wgc $VERSION" \
    -f content="$content" \
    "$@" \
    --silent
  echo "latest now points at $VERSION"
}

# Runs when `latest` file has not been created
if [ -z "$latest_file_sha" ]; then
  publish
  exit 0
fi

latest_file_version=$(gh api -H 'Accept: application/vnd.github.raw+json' "repos/$REPOSITORY/git/blobs/$latest_file_sha")
if [[ ! "$latest_file_version" =~ $RELEASE_VERSION_PATTERN ]]; then
  echo "The latest file on $BRANCH must hold a version like 1.2.3, got '$latest_file_version'" >&2
  exit 1
fi

# Picks the higher of the two versions. `sort -V` compares them as versions,
# so 0.141.10 is higher than 0.141.9, unlike a plain string comparison.
newest_version=$(printf '%s\n%s\n' "$latest_file_version" "$VERSION" | sort -V | tail -n 1)
if [ "$latest_file_version" = "$VERSION" ] || [ "$newest_version" = "$latest_file_version" ]; then
  echo "latest already points at $latest_file_version, leaving it for $VERSION"
  exit 0
fi

# GitHub rejects the update when the file changed since it was read.
publish -f sha="$latest_file_sha"
