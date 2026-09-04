# shellcheck shell=bash
# checks.d/30-load.sh — 15-min load average vs nproc.
# load15 IS already a 15-min average: "sustained" comes for free, no hysteresis.

check_run_load() {
  [ "${SKIP_HOST:-0}" = "1" ] && return   # host unreachable (reach BAD)
  local load15 ncpu
  read -r load15 ncpu < <(run_on "$CUR_HOST" \
    "awk '{print \$3}' /proc/loadavg; nproc" | paste -sd' ' -) \
    || { log "warn: loadavg failed on ${CUR_LABEL}"; return; }
  case "$ncpu" in ''|*[!0-9]*) log "warn: invalid nproc on ${CUR_LABEL}"; return;; esac

  # BAD if load15 > nproc*LOAD_FACTOR
  local bad; bad=$(awk -v l="$load15" -v n="$ncpu" -v f="$LOAD_FACTOR" \
    'BEGIN{print (l > n*f) ? 1 : 0}')
  if [ "$bad" = "1" ]; then
    report "load" "load15" "BAD" "load15 ${load15} > ${ncpu} cpus" "" 0
  else
    report "load" "load15" "OK" "load15 ${load15} (${ncpu} cpus)" "" 0
  fi
}
register_check check_run_load
