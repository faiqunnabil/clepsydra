#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Usage: scripts/apidiff.sh <base-ref>. Prints, as Markdown, the exported API
# changes of every released module between base-ref and the working tree.
set -eu

base=$1
root=$(pwd)
tmp=$(mktemp -d)
cleanup() {
	git -C "$root" worktree remove --force "$tmp/base" >/dev/null 2>&1 || true
	rm -rf "$tmp"
}
trap cleanup EXIT
git worktree add --detach "$tmp/base" "$base" >/dev/null 2>&1

export GOWORK=off
echo "## API changes against ${base}"
echo
for m in . redisstore grpcgate prom; do
	path=$(cd "$root/$m" && go list -m)
	if [ ! -f "$tmp/base/$m/go.mod" ]; then
		echo "### ${path}: new module"
		echo
		continue
	fi
	(cd "$tmp/base/$m" && apidiff -m -w "$tmp/old" "$path")
	(cd "$root/$m" && apidiff -m -w "$tmp/new" "$path")
	report=$(apidiff -m "$tmp/old" "$tmp/new")
	echo "### ${path}"
	echo
	if [ -z "$report" ]; then
		echo "No changes."
	else
		echo '```'
		echo "$report"
		echo '```'
	fi
	echo
done
