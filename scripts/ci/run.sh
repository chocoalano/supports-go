#!/usr/bin/env bash
# Run a command and, when it fails, repeat the lines that explain why as a GitHub error
# annotation, which is visible on the run's summary page.
#
#   ./scripts/ci/run.sh <title> <command...>
title="$1"
shift
log="$(mktemp)"
"$@" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
if [ "$status" -ne 0 ]; then
  # Failed tests and compiler errors first, then the end of the log.
  report="$( { grep -E '(^ *--- FAIL|^FAIL|_test\.go:[0-9]+:|: error:|^# |undefined|panic:)' "$log" | head -n 60; echo '... end of log:'; tail -n 25 "$log"; } | tr -d '\r' | sed 's/%/%25/g' | awk '{printf "%s%%0A", $0}')"
  echo "::error title=$title failed::$report"
fi
exit "$status"
