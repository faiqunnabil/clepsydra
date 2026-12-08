#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Usage: scripts/fuzz.sh <fuzztime>. Runs every Fuzz target in the current module.
set -eu

fuzztime=${1:-30s}
status=0

for pkg in $(go list ./...); do
	dir=$(go list -f '{{.Dir}}' "$pkg")
	for target in $(grep -ho '^func Fuzz[A-Za-z0-9_]*' "$dir"/*_test.go 2>/dev/null | sed 's/^func //'); do
		echo "fuzzing $pkg $target for $fuzztime"
		go test -run '^$' -fuzz="^${target}\$" -fuzztime="$fuzztime" "$pkg" || status=1
	done
done

exit $status
