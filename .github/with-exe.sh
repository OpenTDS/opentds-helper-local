#!/usr/bin/env bash
# Starts the executable, waits until it answers, runs a command against it, then stops it.
#   .github/with-exe.sh EXE [exe flags...] -- COMMAND [args...]
# The executable gets -port $PORT and -base-url $OPENTDS_BASE_URL; it runs in this same step,
# because GitHub's Windows runners end a step's processes when the step ends.
set -uo pipefail
exe=$1; shift
flags=()
while [ $# -gt 0 ] && [ "$1" != "--" ]; do flags+=("$1"); shift; done
shift
"$exe" -port "$PORT" -base-url "$OPENTDS_BASE_URL" "${flags[@]}" > helperapi.log 2>&1 &
pid=$!
for _ in $(seq 60); do
  curl -sf -o /dev/null "$OPENTDS_BASE_URL/health/get" && break
  sleep 0.5
done
if ! curl -sf -o /dev/null "$OPENTDS_BASE_URL/health/get"; then
  echo "::error::the executable did not answer at $OPENTDS_BASE_URL"
  cat helperapi.log
  exit 1
fi
echo "up: $OPENTDS_BASE_URL (pid $pid)"
"$@"
status=$?
kill "$pid" 2>/dev/null
exit $status
