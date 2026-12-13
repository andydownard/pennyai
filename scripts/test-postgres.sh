#!/bin/bash
# Runs the whole Go suite (PostgreSQL is the only test database) in parallel chunks
# so one panicking test cannot hide the rest.
#
#   scripts/test-postgres.sh [parentdir]
#
# Needs a local server where the current user may CREATE DATABASE. Override the
# admin URL with TEST_DATABASE_URL. Results land in a new folder
# <parentdir>/test-postgres.XXXXXX (all.log, fails.txt; the summary line names it); exit
# status is non-zero if any test failed, any chunk panicked, or any chunk did not exit 0
# (chunk_xx.rc holds each chunk's status).
set -u
REPO="$(cd "$(dirname "$0")/.." && pwd)"
# Results go in a fresh child folder of the one given (or of $TMPDIR). Nothing already in
# the given folder is touched: the script never deletes a folder it did not make.
PARENT="${1:-${TMPDIR:-/tmp}}"
mkdir -p "$PARENT" || exit 2
# Absolute, so a relative folder stays the caller's after the script changes into the repo.
PARENT="$(cd "$PARENT" && pwd)" || exit 2
OUT="$(mktemp -d "$PARENT/test-postgres.XXXXXX")" || exit 2
export TEST_DATABASE_URL="${TEST_DATABASE_URL:-postgres://localhost:5432/postgres?sslmode=disable}"
cd "$REPO" && go test -c -o "$OUT/suite.test" . || exit 2
"$OUT/suite.test" -test.list '.*' | grep '^Test' > "$OUT/all.txt"
split -l 60 "$OUT/all.txt" "$OUT/chunk_"
run_chunk() {
  f=$1; re="^($(paste -sd'|' "$f"))\$"
  "$OUT/suite.test" -test.count=1 -test.timeout 10m -test.run "$re" > "$f.log" 2>&1
  echo $? > "$f.rc"
}
export -f run_chunk; export OUT REPO
ls "$OUT"/chunk_?? | xargs -P 6 -I{} bash -c 'cd "$REPO" && run_chunk {}'
cat "$OUT"/chunk_??.log > "$OUT/all.log"
grep -h '^--- FAIL' "$OUT/all.log" | sed -E 's/ \([0-9.]+s\)//; s/--- FAIL: //' | sort > "$OUT/fails.txt"
FAILS=$(wc -l < "$OUT/fails.txt" | tr -d ' ')
PANICS=$(grep -l '^panic' "$OUT"/chunk_??.log 2>/dev/null | wc -l | tr -d ' ')
# A chunk that exited non-zero, or never recorded a status (it was killed), is bad even when its
# log has no "--- FAIL" or "panic" line to show for it.
BAD=0
for chunk in "$OUT"/chunk_??; do
  [ "$(cat "$chunk.rc" 2>/dev/null)" = "0" ] || BAD=$((BAD + 1))
done
echo "tests: $(wc -l < "$OUT/all.txt" | tr -d ' ')  failing: $FAILS  panicked chunks: $PANICS  bad chunks: $BAD  (logs: $OUT)"
[ "$FAILS" = "0" ] && [ "$PANICS" = "0" ] && [ "$BAD" = "0" ]
