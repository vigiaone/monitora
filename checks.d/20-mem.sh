# shellcheck shell=bash
# checks.d/20-mem.sh — used memory (MemTotal-MemAvailable)/MemTotal.
# Only alerts if sustained for MEM_MIN_DURATION (central hysteresis via report).

check_run_mem() {
  [ "${SKIP_HOST:-0}" = "1" ] && return   # host unreachable (reach BAD)
  local mt ma
  read -r mt ma < <(run_on "$CUR_HOST" \
    "awk '/^MemTotal:/{t=\$2} /^MemAvailable:/{a=\$2} END{print t, a}' /proc/meminfo") \
    || { log "warn: meminfo failed on ${CUR_LABEL}"; return; }
  case "$mt" in ''|*[!0-9]*) log "warn: invalid MemTotal on ${CUR_LABEL}"; return;; esac
  [ "$mt" -eq 0 ] && return

  local pct=$(( (mt - ma) * 100 / mt ))
  if [ "$pct" -ge "$MEM_PCT" ]; then
    report "mem" "ram" "BAD" "${pct}% used (limit ${MEM_PCT}% for ${MEM_MIN_DURATION}s)" \
      "$(awk -v a="$ma" 'BEGIN{printf "%.1fGiB free", a/1024/1024}')" "$MEM_MIN_DURATION"
  else
    report "mem" "ram" "OK" "${pct}% used" "" "$MEM_MIN_DURATION"
  fi
}
register_check check_run_mem
