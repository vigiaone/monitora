#!/usr/bin/env bash
# watch — minimalist proactive fleet watcher (disk/mem/load/reach) that nudges you
# on Mastodon (DM) + Mattermost only when something crosses a threshold. Modular via
# checks.d/, per-host thresholds via profiles.d/, silence via ack. ALWAYS run with bash.
set -uo pipefail

BASE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# secrets + global threshold overrides (not versioned)
# shellcheck source=/dev/null
[ -f "${BASE}/watch.env" ] && . "${BASE}/watch.env"

# shellcheck source=/dev/null
. "${BASE}/lib/common.sh"
mkdir -p "$STATE_DIR" "$ACK_DIR"

# duration "30d/24h/90m/3600s" or plain seconds → seconds
parse_duration() {
  local s="$1"
  case "$s" in
    *d) echo $(( ${s%d} * 86400 ));;
    *h) echo $(( ${s%h} * 3600 ));;
    *m) echo $(( ${s%m} * 60 ));;
    *s) echo $(( ${s%s} ));;
    *)  echo $(( s ));;
  esac
}

# ---- ack subcommands (first of all; they only need common.sh) ----
case "${1:-}" in
  ack)   # ack <label> <check> <subject> [mute|daily|weekly|hourly|<sec>] [<Nd|Nh|Nm>]
    shift
    [ $# -lt 3 ] && { echo "usage: watch.sh ack <label> <check> <subject> [mute|daily|weekly|<sec>] [<Nd|Nh|Nm>]"; exit 2; }
    label="$1"; check="$2"; subject="$3"; mode="${4:-mute}"; forr="${5:-}"
    case "$mode" in
      mute)   rn=mute;;
      daily)  rn=86400;;
      weekly) rn=604800;;
      hourly) rn=3600;;
      *[!0-9]*) echo "invalid mode: $mode (use mute|daily|weekly|hourly|<seconds>)"; exit 2;;
      *)      rn="$mode";;
    esac
    until=0; [ -n "$forr" ] && until=$(( $(now) + $(parse_duration "$forr") ))
    key="$(mk_key "$label" "$check" "$subject")"
    printf '%s|%s|%s|%s|%s|%s\n' "$rn" "$until" "$label" "$check" "$subject" "$(date '+%F %T')" >"${ACK_DIR}/${key}"
    echo "ack: ${label} ${check} ${subject}  mode=${mode}$([ "$until" -gt 0 ] && echo "  until $(fmt_date "$until")")"
    exit 0 ;;
  unack)
    shift
    [ $# -lt 3 ] && { echo "usage: watch.sh unack <label> <check> <subject>"; exit 2; }
    key="$(mk_key "$1" "$2" "$3")"
    if [ -f "${ACK_DIR}/${key}" ]; then rm -f "${ACK_DIR}/${key}"; echo "ack removed: $1 $2 $3"
    else echo "no ack for: $1 $2 $3"; fi
    exit 0 ;;
  acks)
    any=0
    shopt -s nullglob
    for f in "${ACK_DIR}"/*; do
      any=1; IFS='|' read -r rn until label check subject _ <"$f"
      printf '%-16s %-6s %-18s mode=%-8s %s\n' "$label" "$check" "$subject" "$rn" \
        "$([ "${until:-0}" -gt 0 ] && echo "until $(fmt_date "$until")" || echo "no expiry")"
    done
    shopt -u nullglob
    [ "$any" = 0 ] && echo "(no active ack)"
    exit 0 ;;
esac

# ---- run flags ----
DRY_RUN=0; CLAUDE_FMT=0; REPORT_MODE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run)            DRY_RUN=1 ;;
    --claude-fmt)         CLAUDE_FMT=1 ;;
    --no-notify|--report) REPORT_MODE=1 ;;
    -h|--help)
      cat <<'H'
usage: watch.sh [--no-notify|--report] [--dry-run] [--claude-fmt]
       watch.sh ack   <label> <check> <subject> [mute|daily|weekly|<sec>] [<Nd|Nh|Nm>]
       watch.sh unack <label> <check> <subject>
       watch.sh acks

  --no-notify  sweep and print a table (ACK column); does NOT notify or touch state
  --dry-run    run the state machine but send nothing (prints the digest)
  inventory: hosts.list (col3 = profile)  |  plugins: checks.d/  |  profiles: profiles.d/
H
      exit 0 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
  shift
done
export DRY_RUN CLAUDE_FMT REPORT_MODE

# lock: a 20-min cron must not stack with a slow ssh-fanout run.
# --no-notify is read-only → no lock. flock is Linux-only (macOS runs without).
if [ "$REPORT_MODE" != "1" ] && command -v flock >/dev/null 2>&1; then
  exec 9>"${BASE}/.lock"
  flock -n 9 || { log "another run in progress, exiting."; exit 0; }
fi

# quiet window (backup): skip the notification run. Dashboard/dry-run still go.
if [ "$REPORT_MODE" != "1" ] && [ "$DRY_RUN" != "1" ] && in_quiet_window; then
  log "quiet window ${QUIET_START}-${QUIET_END} — skipping (no checks, no alerts)."
  exit 0
fi

# load plugins (each one calls register_check)
shopt -s nullglob
for p in "${BASE}"/checks.d/*.sh; do
  # shellcheck source=/dev/null
  . "$p"
done
shopt -u nullglob
[ "${#CHECKS[@]}" -eq 0 ] && { log "no checks loaded from checks.d/"; exit 1; }

snapshot_base   # save the base thresholds (defaults+watch.env) so profiles can reset

INV="${WATCH_HOSTS:-${BASE}/hosts.list}"
n_total=$(grep -cvE '^[[:space:]]*(#|$)' "$INV")

# inventory: "alias [label] [profile]"; '#' comments; 'local' = this host
n_hosts=0
while read -r alias label profile _rest; do
  [ -z "${alias:-}" ] && continue
  case "$alias" in \#*) continue;; esac
  [ -z "${label:-}" ] && label="$alias"
  [ "$alias" = "local" ] && [ "$label" = "local" ] && label="$(hostname -s)"

  # shellcheck disable=SC2034  # CUR_*/SKIP_HOST are read by the sourced checks.d/*
  CUR_HOST="$alias"; CUR_LABEL="$label"; CUR_PROFILE="${profile:-default}"
  apply_profile "$CUR_PROFILE"
  # shellcheck disable=SC2034  # read by checks.d/*
  SKIP_HOST=0
  n_hosts=$((n_hosts+1))
  progress_tick "$n_hosts" "$n_total" "$CUR_LABEL"
  for fn in "${CHECKS[@]}"; do "$fn"; done
done < <(grep -v '^[[:space:]]*$' "$INV")
progress_end

if [ "$REPORT_MODE" = "1" ]; then
  render_report
else
  flush_alerts
  [ "$CLAUDE_FMT" = "1" ] && \
    echo "SUMMARY|hosts=${n_hosts}|checks=${#CHECKS[@]}|new=${#EV_NEW[@]}|renotify=${#EV_RENOTIFY[@]}|recovery=${#EV_RECOVERY[@]}|dry=${DRY_RUN}"
fi
