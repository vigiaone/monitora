#!/usr/bin/env bash
# bolha-watch — vigia proativo minimalista (disco/mem/load) que cutuca no
# Mastodon (DM) + Mattermost só quando algo cruza o limite. Modular via checks.d/.
# Roda no host do status (kuma.gcn.sh) via cron. Rodar SEMPRE com bash.
set -uo pipefail

BASE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

DRY_RUN=0; CLAUDE_FMT=0; REPORT_MODE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run)               DRY_RUN=1 ;;
    --claude-fmt)            CLAUDE_FMT=1 ;;
    --no-notify|--report)    REPORT_MODE=1 ;;   # só imprime tabela, não notifica
    -h|--help)
      echo "uso: watch.sh [--no-notify|--report] [--dry-run] [--claude-fmt]"
      echo "  --no-notify  varre o inventário e imprime tabela; NÃO notifica nem mexe no estado"
      echo "  --dry-run    roda a máquina de estado mas não envia (mostra o digest)"
      echo "  inventário: hosts.list  |  plugins: checks.d/*.sh  |  segredos: watch.env"
      exit 0 ;;
    *) echo "arg desconhecido: $1" >&2; exit 2 ;;
  esac
  shift
done
export DRY_RUN CLAUDE_FMT REPORT_MODE

# segredos + overrides de threshold (não versionar)
# shellcheck source=/dev/null
[ -f "${BASE}/watch.env" ] && . "${BASE}/watch.env"
: "${MASTODON_TARGET:=gutocarvalho}"

# shellcheck source=/dev/null
. "${BASE}/lib/common.sh"
mkdir -p "$STATE_DIR"

# trava: cron de 20min não pode empilhar com um run lento de ssh-fanout.
# modo --no-notify é read-only → não trava (dashboard manual nunca é bloqueado).
# flock só existe no Linux; no macOS (runs manuais do Mac) seguimos sem trava.
if [ "$REPORT_MODE" != "1" ] && command -v flock >/dev/null 2>&1; then
  exec 9>"${BASE}/.lock"
  if ! flock -n 9; then
    log "outro run em andamento, saindo."
    exit 0
  fi
fi

# carrega plugins (cada um chama register_check)
shopt -s nullglob
for p in "${BASE}"/checks.d/*.sh; do
  # shellcheck source=/dev/null
  . "$p"
done
shopt -u nullglob
[ "${#CHECKS[@]}" -eq 0 ] && { log "nenhum check carregado em checks.d/"; exit 1; }

# inventário: "alias [label]"; '#' comenta; alias 'local' = este host
n_hosts=0
while read -r alias label _rest; do
  [ -z "${alias:-}" ] && continue
  case "$alias" in \#*) continue;; esac
  [ -z "${label:-}" ] && label="$alias"
  [ "$alias" = "local" ] && [ "$label" = "local" ] && label="$(hostname -s)"

  CUR_HOST="$alias"; CUR_LABEL="$label"
  n_hosts=$((n_hosts+1))
  for fn in "${CHECKS[@]}"; do "$fn"; done
done < <(grep -v '^[[:space:]]*$' "${WATCH_HOSTS:-${BASE}/hosts.list}")

if [ "$REPORT_MODE" = "1" ]; then
  render_report
else
  flush_alerts
  if [ "$CLAUDE_FMT" = "1" ]; then
    echo "SUMMARY|hosts=${n_hosts}|checks=${#CHECKS[@]}|new=${#EV_NEW[@]}|renotify=${#EV_RENOTIFY[@]}|recovery=${#EV_RECOVERY[@]}|dry=${DRY_RUN}"
  fi
fi
