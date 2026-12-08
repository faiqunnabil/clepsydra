#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Creates a go.work that uses every module in the repository, so satellite
# modules build against the working tree of the core module.
set -eu

cd "$(dirname "$0")/.."
rm -f go.work go.work.sum
go work init
find . -name go.mod -not -path './.git/*' | sed 's|/go.mod$||' | sort | xargs go work use
cat go.work
