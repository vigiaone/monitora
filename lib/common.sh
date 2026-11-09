# shellcheck shell=bash
# lib/common.sh — watch helpers: config, run_on, state machine, profiles,
# ack/silence, channels, table. Sourced by watch.sh (no shebang).

# ---- directories (BASE is set by watch.sh) ----
STATE_DIR="${BASE}/state"
ACK_DIR="${BASE}/acks"
PROFILE_DIR="${BASE}/profiles.d"
LOG_FILE="${BASE}/watch.log"

# ---- tunables (defaults; watch.env may override BEFORE this source) ----
: "${DISK_PCT:=85}"           # disk: alert above N% used
: "${DISK_INODE_PCT:=85}"     # inode: alert above N% used
: "${MEM_PCT:=90}"            # memory: alert above N% used
: "${MEM_MIN_DURATION:=900}"  # ...sustained for N seconds (15 min)
: "${LOAD_FACTOR:=1.0}"       # load15 > nproc*factor
: "${REACH_MIN_DURATION:=0}"  # reach: alert after N sec unreachable (0 = right away)
: "${RENOTIFY:=21600}"        # re-remind a still-active alert every N sec (6h)
: "${SSH_TIMEOUT:=10}"
: "${WATCH_LABEL:=watch}"     # name shown in the alert header (🚨 <label> — ...)

# quiet window (e.g. backup): cron does NOT run during it. HH:MM, empty=off.
: "${QUIET_START:=}"          # e.g. 03:00
: "${QUIET_END:=}"            # e.g. 06:00

# tunables affected by a profile (snapshot/reset)
TUNABLES="DISK_PCT DISK_INODE_PCT MEM_PCT MEM_MIN_DURATION LOAD_FACTOR REACH_MIN_DURATION RENOTIFY"

# ---- runtime flags (set by watch.sh) ----
: "${DRY_RUN:=0}"
: "${CLAUDE_FMT:=0}"
: "${REPORT_MODE:=0}"   # --no-notify: only print the table, do NOT notify or touch state

# ---- current per-host state (set by the orchestrator loop) ----
# (read by the sourced checks.d/*, hence the SC2034 disables)
# shellcheck disable=SC2034
CUR_HOST=""
CUR_LABEL=""
# shellcheck disable=SC2034
CUR_PROFILE=""
# shellcheck disable=SC2034
SKIP_HOST=0             # reach sets 1 → resource checks skip the host

# ---- run event collectors ----
EV_NEW=()        # new alerts (OK->ALERT)
EV_RENOTIFY=()   # still alerting, re-reminder
EV_RECOVERY=()   # back to normal (ALERT->OK)
ROWS=()          # --no-notify mode: rows (label|check|subject|OK/BAD|acktag|info)

# ---- check registry (plugins call register_check) ----
CHECKS=()
register_check() { CHECKS+=("$1"); }

log() {
  local msg
  msg="[$(date '+%F %T')] $*"
  echo "$msg" >>"$LOG_FILE"
  [ "$CLAUDE_FMT" = "1" ] || echo "$msg" >&2
}

# --no-notify progress bar (stderr, TTY only — doesn't pollute the table)
progress_tick() {   # $1=i $2=total $3=label
  [ "$REPORT_MODE" = "1" ] && [ -t 2 ] && printf '\r\033[K  scanning [%s/%s] %s …' "$1" "$2" "$3" >&2
  return 0
}
progress_end() { [ "$REPORT_MODE" = "1" ] && [ -t 2 ] && printf '\r\033[K' >&2; return 0; }

now() { date +%s; }
_sanitize() { echo "$1" | tr -c 'A-Za-z0-9._-' '_'; }

# quiet window: is the current time within [QUIET_START, QUIET_END)? (handles midnight wrap)
_hhmm_min() { local h="${1%%:*}" m="${1##*:}"; echo $(( 10#$h * 60 + 10#$m )); }
in_quiet_window() {
  [ -n "$QUIET_START" ] && [ -n "$QUIET_END" ] || return 1
  local now s e; now=$(( 10#$(date +%H) * 60 + 10#$(date +%M) ))
  s="$(_hhmm_min "$QUIET_START")"; e="$(_hhmm_min "$QUIET_END")"
  if [ "$s" -le "$e" ]; then [ "$now" -ge "$s" ] && [ "$now" -lt "$e" ]
  else [ "$now" -ge "$s" ] || [ "$now" -lt "$e" ]; fi
}
mk_key() { echo "$(_sanitize "$1")__$(_sanitize "$2")__$(_sanitize "$3")"; }

# human-readable date, cross-platform (macOS: date -r; Linux: date -d @)
fmt_date() { date -r "$1" '+%m-%d %H:%M' 2>/dev/null || date -d "@$1" '+%m-%d %H:%M' 2>/dev/null || echo "$1"; }

# ---- profiles ----
snapshot_base() { local v; for v in $TUNABLES; do printf -v "BASE_$v" '%s' "${!v}"; done; }
apply_profile() {                       # $1 = profile name ('' = default)
  local name="$1" v b
  for v in $TUNABLES; do b="BASE_$v"; printf -v "$v" '%s' "${!b}"; done
  # shellcheck source=/dev/null  # profile chosen at runtime
  [ -n "$name" ] && [ "$name" != "default" ] && [ -f "${PROFILE_DIR}/${name}.conf" ] && \
    . "${PROFILE_DIR}/${name}.conf"
  return 0
}

# ---- ack / silence ----
# file ACK_DIR/<key> with "renotify|until|note"  (renotify: seconds or 'mute')
_ACK_RN=""; _ACK_UNTIL=0
ack_active() {                          # $1 = key ; returns 0 if the ack is in effect
  _ACK_RN=""; _ACK_UNTIL=0
  local f="${ACK_DIR}/$1" rn until
  [ -f "$f" ] || return 1
  IFS='|' read -r rn until _ <"$f"
  : "${until:=0}"
  if [ "$until" -gt 0 ] && [ "$(now)" -gt "$until" ]; then
    [ "$REPORT_MODE" = "1" ] || rm -f "$f"   # don't delete an expired ack in read-only mode
    return 1
  fi
  _ACK_RN="$rn"; _ACK_UNTIL="$until"; return 0
}
ack_clear() { rm -f "${ACK_DIR}/$1"; }

# run_on <host> <cmd...> : runs locally (host=local) or over ssh (BatchMode).
# -n / </dev/null is MANDATORY: without it ssh eats the stdin of the
# `while read ... done < <(hosts.list)` loop and the inventory dies at host 1.
run_on() {
  local host="$1"; shift
  case "$host" in
    local)
      bash -c "$*" </dev/null ;;
    lxc:*)
      # lxc:<proxmox-host>:<vmid> → run the command INSIDE the container via
      # `pct exec` on the node (no key/sshd in the container). base64 avoids quoting.
      local t="${host#lxc:}" ph id b64
      ph="${t%%:*}"; id="${t##*:}"
      b64=$(printf '%s' "$*" | base64 | tr -d '\n')
      ssh -n -o BatchMode=yes -o ConnectTimeout="$SSH_TIMEOUT" \
          -o StrictHostKeyChecking=accept-new "$ph" \
          "pct exec $id -- sh -c 'echo $b64 | base64 -d | sh'" ;;
    *)
      ssh -n -o BatchMode=yes -o ConnectTimeout="$SSH_TIMEOUT" \
          -o StrictHostKeyChecking=accept-new "$host" "$*" ;;
  esac
}

# report <check> <subject> <BAD|OK> <msg> <detail> [min_duration]
# Central state machine: dedup + hysteresis + ack. Keyed by CUR_LABEL.
# State: "state|since|last_notify"  (state ∈ OK|PENDING|ALERTING)
report() {
  local check="$1" subject="$2" raw="$3" msg="$4" detail="$5" mindur="${6:-0}"
  local key; key="$(mk_key "$CUR_LABEL" "$check" "$subject")"

  # --no-notify mode: only collect for the table (+ ack tag); read-only.
  if [ "$REPORT_MODE" = "1" ]; then
    local info="$msg" acktag=""
    [ -n "$detail" ] && info="${info} — ${detail}"
    if ack_active "$key"; then
      acktag="ACK:${_ACK_RN}"
      [ "$_ACK_UNTIL" -gt 0 ] && acktag="${acktag}→$(fmt_date "$_ACK_UNTIL")"
    fi
    ROWS+=("${CUR_LABEL}|${check}|${subject}|${raw}|${acktag}|${info}")
    return 0
  fi

  local sf="${STATE_DIR}/${key}" t; t="$(now)"
  local pstate psince plast
  [ -f "$sf" ] && IFS='|' read -r pstate psince plast <"$sf"
  : "${pstate:=OK}"; : "${psince:=0}"; : "${plast:=0}"

  local line="${CUR_LABEL} [${check}/${subject}] ${msg}"
  [ -n "$detail" ] && line="${line} — ${detail}"

  if [ "$raw" = "BAD" ]; then
    local acked=0 eff_rn="$RENOTIFY"
    if ack_active "$key"; then
      acked=1
      case "$_ACK_RN" in mute) eff_rn=2000000000;; *) eff_rn="$_ACK_RN";; esac
    fi
    local nstate="$pstate" nsince="$psince" nlast="$plast"
    [ "$pstate" = "OK" ] && { nsince="$t"; nstate="PENDING"; nlast=0; }

    if [ "$nstate" != "ALERTING" ] && [ $(( t - nsince )) -ge "$mindur" ]; then
      nstate="ALERTING"; nlast="$t"
      [ "$acked" = "0" ] && EV_NEW+=("$line")          # ack suppresses the immediate alert
    elif [ "$nstate" = "ALERTING" ] && [ $(( t - nlast )) -ge "$eff_rn" ]; then
      nlast="$t"; EV_RENOTIFY+=("$line")               # eff_rn huge for mute => never
    fi
    echo "${nstate}|${nsince}|${nlast}" >"$sf"
    [ "$CLAUDE_FMT" = "1" ] && echo "STATE|${CUR_LABEL}|${check}|${subject}|${nstate}$([ "$acked" = 1 ] && echo '|ACK')"
  else
    if [ "$pstate" = "ALERTING" ]; then
      local muted=0
      ack_active "$key" && [ "$_ACK_RN" = "mute" ] && muted=1
      [ "$muted" = "0" ] && EV_RECOVERY+=("${CUR_LABEL} [${check}/${subject}] ${msg}")
      ack_clear "$key"                                 # recovered → ack clears (next break is news)
    fi
    echo "OK|0|0" >"$sf"
    [ "$CLAUDE_FMT" = "1" ] && echo "STATE|${CUR_LABEL}|${check}|${subject}|OK"
  fi
}

# ---- channels ----
send_mattermost() {
  local text="$1"
  [ -z "${MATTERMOST_WEBHOOK:-}" ] && return 0
  local payload; payload=$(jq -n --arg t "$text" '{text:$t}')
  curl -sk -o /dev/null -w '' -X POST -H 'Content-Type: application/json' \
    -d "$payload" "$MATTERMOST_WEBHOOK" --max-time 15
}

send_mastodon() {
  local text="$1"
  [ -z "${MASTODON_TOKEN:-}" ] && return 0
  local body="@${MASTODON_TARGET} ${text}"; body="${body:0:490}"
  curl -sk -o /dev/null -w '' -X POST \
    -H "Authorization: Bearer ${MASTODON_TOKEN}" \
    --data-urlencode "status=${body}" \
    --data-urlencode "visibility=direct" \
    "${MASTODON_URL%/}/api/v1/statuses" --max-time 15
}

# build the digest and fire both channels (1 msg per run, not 1 per event).
flush_alerts() {
  local n_new="${#EV_NEW[@]}" n_re="${#EV_RENOTIFY[@]}" n_rec="${#EV_RECOVERY[@]}"
  if [ $(( n_new + n_re + n_rec )) -eq 0 ]; then log "no events."; return 0; fi

  local text e
  text="🚨 ${WATCH_LABEL} — $(date '+%F %T')"
  for e in "${EV_NEW[@]}";      do text+=$'\n'"🔴 $e"; done
  for e in "${EV_RENOTIFY[@]}"; do text+=$'\n'"🔁 (still) $e"; done
  for e in "${EV_RECOVERY[@]}"; do text+=$'\n'"✅ (ok) $e"; done

  if [ "$DRY_RUN" = "1" ]; then
    log "DRY-RUN, not sending. Digest:"; printf '%s\n' "$text" >&2; return 0
  fi
  send_mattermost "$text"
  send_mastodon "$text"
  log "sent: ${n_new} new, ${n_re} re-reminders, ${n_rec} recoveries."
}

# render_report — --no-notify mode: aligned table, ALERTs on top, color in a TTY.
# ack in yellow (known/silenced alert).
render_report() {
  local n="${#ROWS[@]}"
  if [ "$n" -eq 0 ]; then echo "(no data — empty inventory or unreachable hosts)"; return 0; fi

  local grn="" red="" ylw="" bold="" dim="" rst=""
  if [ -t 1 ]; then
    grn=$'\e[32m'; red=$'\e[31m'; ylw=$'\e[33m'; bold=$'\e[1m'; dim=$'\e[2m'; rst=$'\e[0m'
  fi

  local wh=4 wc=5 ws=7 wa=3 r host check subj st ack info
  for r in "${ROWS[@]}"; do
    IFS='|' read -r host check subj st ack info <<<"$r"
    [ "${#host}"  -gt "$wh" ] && wh="${#host}"
    [ "${#check}" -gt "$wc" ] && wc="${#check}"
    [ "${#subj}"  -gt "$ws" ] && ws="${#subj}"
    [ "${#ack}"   -gt "$wa" ] && wa="${#ack}"
  done

  printf "${bold}%-${wh}s  %-${wc}s  %-${ws}s  %-6s  %-${wa}s  %s${rst}\n" HOST CHECK SUBJECT STATUS ACK INFO
  printf "${dim}%s${rst}\n" "$(printf '%*s' $((wh+wc+ws+wa+8+16)) '' | tr ' ' '-')"

  local nok=0 nbad=0 nack=0 pass color label prev=""
  for pass in BAD OK; do          # ALERTs first
    for r in "${ROWS[@]}"; do
      IFS='|' read -r host check subj st ack info <<<"$r"
      [ "$st" = "$pass" ] || continue
      [ -n "$prev" ] && [ "$host" != "$prev" ] && echo   # blank line between hosts
      if [ "$st" = "BAD" ]; then
        label="ALERT"; nbad=$((nbad+1))
        if [ -n "$ack" ]; then color="$ylw"; nack=$((nack+1)); else color="$red"; fi
      else label="OK"; color="$grn"; nok=$((nok+1)); fi
      printf "%-${wh}s  ${dim}%-${wc}s${rst}  %-${ws}s  ${color}%-6s${rst}  ${ylw}%-${wa}s${rst}  %s\n" \
        "$host" "$check" "$subj" "$label" "$ack" "$info"
      prev="$host"
    done
  done
  printf "\n%d lines — ${grn}%d OK${rst}, ${red}%d ALERT${rst} ${ylw}(%d ACKed)${rst}  ${dim}(%s)${rst}\n" \
    "$n" "$nok" "$nbad" "$nack" "$(date '+%F %T')"
}
