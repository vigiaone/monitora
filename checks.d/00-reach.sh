# shellcheck shell=bash
# checks.d/00-reach.sh — does the host answer SSH? Runs FIRST (prefix 00).
# If it's down, sets SKIP_HOST=1 → resource checks skip the host (no flood of
# warnings) and the "reach BAD" itself becomes the alert.

check_run_reach() {
  if [ "$CUR_HOST" = "local" ]; then
    report "reach" "ssh" "OK" "local" "" "$REACH_MIN_DURATION"
    return
  fi
  if run_on "$CUR_HOST" 'true' >/dev/null 2>&1; then
    report "reach" "ssh" "OK" "ssh ok" "" "$REACH_MIN_DURATION"
  else
    report "reach" "ssh" "BAD" "SSH did not respond (${SSH_TIMEOUT}s)" "" "$REACH_MIN_DURATION"
    # shellcheck disable=SC2034  # read by the other checks
    SKIP_HOST=1
  fi
}
register_check check_run_reach
