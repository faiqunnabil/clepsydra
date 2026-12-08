#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu

msg=$(grep -v '^#' "$1" | sed -e '/^[[:space:]]*$/d' -E -e 's/^((fixup|squash|amend)! )+//')
pattern='^(feat|fix|chore|refactor|docs|test|perf|build|ci|style|revert)(\([a-z0-9._-]+\))?!?: [^ ].{0,71}$'

if [ "$(printf '%s\n' "$msg" | wc -l)" -ne 1 ] || ! printf '%s\n' "$msg" | grep -Eq "$pattern"; then
	echo "commit message must be a single Conventional Commits line with a subject of at most 72 characters, e.g. 'feat(memstore): add sharded store'" >&2
	exit 1
fi
