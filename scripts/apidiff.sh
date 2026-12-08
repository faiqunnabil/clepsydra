#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Usage: scripts/apidiff.sh <base-ref>. Prints, as Markdown, the exported API
# changes of every released module between base-ref and the working tree,
# and since the latest release baseline stored in api/.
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
report() {
	echo "#### $1"
	echo
	out=$(apidiff -m "$2" "$3")
	if [ -z "$out" ]; then
		echo "No changes."
	else
		echo '```'
		echo "$out"
		echo '```'
	fi
	echo
}

echo "## API changes"
echo
for m in . redisstore grpcgate prom; do
	path=$(cd "$root/$m" && go list -m)
	echo "### ${path}"
	echo
	(cd "$root/$m" && apidiff -m -w "$tmp/new" "$path")
	if [ -f "$tmp/base/$m/go.mod" ]; then
		(cd "$tmp/base/$m" && apidiff -m -w "$tmp/old" "$(go list -m)")
		report "Against ${base}" "$tmp/old" "$tmp/new"
	else
		echo "New module."
		echo
	fi
	baseline=$(ls "$root/api/${path##*/}".v* 2>/dev/null | sort -V | tail -n 1)
	if [ -n "$baseline" ]; then
		version=${baseline##*/}
		report "Since the ${version#*.} baseline in api/" "$baseline" "$tmp/new"
	fi
done
