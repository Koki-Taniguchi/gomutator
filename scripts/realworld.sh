#!/usr/bin/env bash
# realworld.sh runs gomutator on public modules and on itself, and prints a
# Markdown table: the share of mutants that did not compile, the time of the
# tests alone and of the dry run (the instrumentation's overhead), the time of
# a whole run, and how much the score moves between runs without a cache.
#
#   scripts/realworld.sh [runs]          # runs: per module, default 3
#   MODULES="url ..." scripts/realworld.sh   # MODULES=none: gomutator only
#
# The modules are cloned (depth 1) into a temporary directory, their go line
# is raised to the Go in use, and their tests are run: pick ones you trust.
set -euo pipefail

runs=${1:-3}
modules=${MODULES:-"https://github.com/hashicorp/go-version https://github.com/google/uuid https://github.com/Masterminds/semver"}
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
go build -o "$work/gomutator" "$root/cmd/gomutator"

now() { perl -MTime::HiRes=time -e 'printf "%.3f", time'; }
seconds() { # seconds since $1
	echo "scale=2; ($(now) - $1) / 1" | bc
}

echo "| module | mutants | compile errors | go test | dry run | run | score (min-max) | mutants/s |"
echo "|---|---|---|---|---|---|---|---|"
measure() { # name dir patterns...
	local name=$1 dir=$2
	shift 2
	(cd "$dir" && go test -count=1 "$@" >/dev/null 2>&1) || true # warm the build cache
	local start
	start=$(now)
	(cd "$dir" && go test -count=1 "$@" >/dev/null 2>&1) || true
	local gotest
	gotest=$(seconds "$start")
	local scores=() mutants=0 errors=0 dry=0 total=0 ran=0
	for i in $(seq "$runs"); do
		local out
		out=$("$work/gomutator" -C "$dir" -q --no-cache --cache-dir "$work/cache-$name-$i" "$@")
		mutants=$(sed -n 's/^gomutator [^:]*: \([0-9]*\) mutants.*/\1/p' <<<"$out")
		errors=$(sed -n 's/.*compile error \([0-9]*\).*/\1/p' <<<"$out")
		scores+=("$(sed -n 's/^  score \([0-9.]*\)%.*/\1/p' <<<"$out")")
		ran=$(sed -n 's/^  ran \([0-9]*\),.*/\1/p' <<<"$out")
		total=$(sed -n 's/.*; \([0-9.]*\)s (list.*/\1/p' <<<"$out")
		dry=$(sed -n 's/.*dry run \([0-9.]*\)s.*/\1/p' <<<"$out")
	done
	local min max
	min=$(printf '%s\n' "${scores[@]}" | sort -n | head -1)
	max=$(printf '%s\n' "${scores[@]}" | sort -n | tail -1)
	printf '| %s | %s | %s (%s%%) | %ss | %ss | %ss | %s-%s%% | %s |\n' "$name" "$mutants" "$errors" \
		"$(echo "scale=1; 100 * $errors / $mutants" | bc)" "$gotest" "$dry" "$total" "$min" "$max" \
		"$(echo "scale=1; $ran / $total" | bc)"
}

for url in $modules; do
	[ "$url" = none ] && continue
	dir=$work/$(basename "$url")
	git clone -q --depth 1 "$url" "$dir"
	# gomutator takes the go line of the module to be at least its own.
	(cd "$dir" && go mod edit -go="$(go env GOVERSION | sed 's/^go//')" && go mod tidy)
	measure "$(basename "$url")@$(git -C "$dir" rev-parse --short HEAD)" "$dir" ./...
done
measure "gomutator (gitdiff, report)" "$root" ./internal/gitdiff/... ./internal/report/...
