# shellcheck shell=bash
# checks.d/30-load.sh — load média de 15min vs nproc.
# load15 já É uma média de 15min: "sustentado" sai de graça, sem histerese.

check_run_load() {
  [ "${SKIP_HOST:-0}" = "1" ] && return   # host inacessível (reach BAD)
  local load15 ncpu
  read -r load15 ncpu < <(run_on "$CUR_HOST" \
    "awk '{print \$3}' /proc/loadavg; nproc" | paste -sd' ' -) \
    || { log "warn: loadavg falhou em ${CUR_LABEL}"; return; }
  case "$ncpu" in ''|*[!0-9]*) log "warn: nproc inválido em ${CUR_LABEL}"; return;; esac

  # BAD se load15 > nproc*LOAD_FACTOR
  local bad; bad=$(awk -v l="$load15" -v n="$ncpu" -v f="$LOAD_FACTOR" \
    'BEGIN{print (l > n*f) ? 1 : 0}')
  if [ "$bad" = "1" ]; then
    report "load" "load15" "BAD" "load15 ${load15} > ${ncpu} cpus" "" 0
  else
    report "load" "load15" "OK" "load15 ${load15} (${ncpu} cpus)" "" 0
  fi
}
register_check check_run_load
