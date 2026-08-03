# shellcheck shell=bash
# checks.d/00-reach.sh — o host responde ao SSH? Roda PRIMEIRO (prefixo 00).
# Se cair, seta SKIP_HOST=1 → os checks de recurso pulam o host (sem enxurrada
# de warning) e o próprio "reach BAD" vira o alerta.

check_run_reach() {
  if [ "$CUR_HOST" = "local" ]; then
    report "reach" "ssh" "OK" "local" "" "$REACH_MIN_DURATION"
    return
  fi
  if run_on "$CUR_HOST" 'true' >/dev/null 2>&1; then
    report "reach" "ssh" "OK" "ssh ok" "" "$REACH_MIN_DURATION"
  else
    report "reach" "ssh" "BAD" "SSH não respondeu (${SSH_TIMEOUT}s)" "" "$REACH_MIN_DURATION"
    SKIP_HOST=1
  fi
}
register_check check_run_reach
