#!/usr/bin/env bash
# image-version.sh [prefix] prints the version an image build is tagged with,
# as two lines for $GITHUB_OUTPUT: version=<version> and is_release=<bool>.
#
# With a tag prefix, such as cmd/codebox/, only the tags <prefix>v* count:
# the one on HEAD is a release (is_release=true); otherwise git describe of
# the nearest one, or HEAD's short SHA when there is none. The prefix and the
# leading v are stripped, so the version is an image tag (0.12.0), whatever
# other modules' tags (v0.12.0, codesearch/v0.12.0) the commit also carries.
#
# Without a prefix every tag counts: the exact tag on HEAD, else git describe
# --tags, else the short SHA, without a leading v.
set -euo pipefail

prefix="${1:-}"
is_release=false
if [[ -n "$prefix" ]]; then
  if tag="$(git describe --tags --exact-match --match "${prefix}v*" HEAD 2>/dev/null)"; then
    version="${tag#"$prefix"}"
    is_release=true
  elif tag="$(git describe --tags --match "${prefix}v*" 2>/dev/null)"; then
    version="${tag#"$prefix"}"
  else
    version="$(git rev-parse --short HEAD)"
  fi
else
  if version="$(git describe --tags --exact-match HEAD 2>/dev/null)"; then
    is_release=true
  elif ! version="$(git describe --tags 2>/dev/null)"; then
    version="$(git rev-parse --short HEAD)"
  fi
fi
version="${version#v}"
echo "version=${version}"
echo "is_release=${is_release}"
