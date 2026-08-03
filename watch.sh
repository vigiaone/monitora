#!/usr/bin/env bash
# bolha-watch — vigia proativo minimalista (disco/mem/load/reach) que cutuca no
# Mastodon (DM) + Mattermost só quando algo cruza o limite. Modular via checks.d/,
# thresholds por-host via profiles.d/, silêncio via ack. Rodar SEMPRE com bash.
set -uo pipefail

BASE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# segredos + overrides globais de threshold (não versionar)
# shellcheck source=/dev/null
[ -f "${BASE}/watch.env" ] && . "${BASE}/watch.env"
: "${MASTODON_TARGET:=gutocarvalho}"

# shellcheck source=/dev/null
. "${BASE}/lib/common.sh"
mkdir -p "$STATE_DIR" "$ACK_DIR"

# duração "30d/24h/90m/3600s" ou segundos puros → segundos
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

# ---- subcomandos de ack (antes de tudo; precisam só de common.sh) ----
case "${1:-}" in
  ack)   # ack <label> <check> <subject> [mute|daily|weekly|hourly|<seg>] [<Nd|Nh|Nm>]
    shift
    [ $# -lt 3 ] && { echo "uso: watch.sh ack <label> <check> <subject> [mute|daily|weekly|<seg>] [<Nd|Nh|Nm>]"; exit 2; }
    label="$1"; check="$2"; subject="$3"; mode="${4:-mute}"; forr="${5:-}"
    case "$mode" in
      mute)   rn=mute;;
      daily)  rn=86400;;
      weekly) rn=604800;;
      hourly) rn=3600;;
      *[!0-9]*) echo "modo inválido: $mode (use mute|daily|weekly|hourly|<segundos>)"; exit 2;;
      *)      rn="$mode";;
    esac
    until=0; [ -n "$forr" ] && until=$(( $(now) + $(parse_duration "$forr") ))
    key="$(mk_key "$label" "$check" "$subject")"
    printf '%s|%s|%s|%s|%s|%s\n' "$rn" "$until" "$label" "$check" "$subject" "$(date '+%F %T')" >"${ACK_DIR}/${key}"
    echo "ack: ${label} ${check} ${subject}  modo=${mode}$([ "$until" -gt 0 ] && echo "  até $(fmt_date "$until")")"
    exit 0 ;;
  unack)
    shift
    [ $# -lt 3 ] && { echo "uso: watch.sh unack <label> <check> <subject>"; exit 2; }
    key="$(mk_key "$1" "$2" "$3")"
    if [ -f "${ACK_DIR}/${key}" ]; then rm -f "${ACK_DIR}/${key}"; echo "ack removido: $1 $2 $3"
    else echo "sem ack pra: $1 $2 $3"; fi
    exit 0 ;;
  acks)
    any=0
    shopt -s nullglob
    for f in "${ACK_DIR}"/*; do
      any=1; IFS='|' read -r rn until label check subject created <"$f"
      printf '%-16s %-6s %-18s modo=%-8s %s\n' "$label" "$check" "$subject" "$rn" \
        "$([ "${until:-0}" -gt 0 ] && echo "até $(fmt_date "$until")" || echo "sem expiração")"
    done
    shopt -u nullglob
    [ "$any" = 0 ] && echo "(nenhum ack ativo)"
    exit 0 ;;
esac

# ---- flags de run ----
DRY_RUN=0; CLAUDE_FMT=0; REPORT_MODE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run)            DRY_RUN=1 ;;
    --claude-fmt)         CLAUDE_FMT=1 ;;
    --no-notify|--report) REPORT_MODE=1 ;;
    -h|--help)
      cat <<'H'
uso: watch.sh [--no-notify|--report] [--dry-run] [--claude-fmt]
     watch.sh ack   <label> <check> <subject> [mute|daily|weekly|<seg>] [<Nd|Nh|Nm>]
     watch.sh unack <label> <check> <subject>
     watch.sh acks

  --no-notify  varre e imprime tabela (col ACK); NÃO notifica nem mexe no estado
  --dry-run    roda a máquina de estado mas não envia (mostra o digest)
  inventário: hosts.list (col3 = profile)  |  plugins: checks.d/  |  profiles: profiles.d/
H
      exit 0 ;;
    *) echo "arg desconhecido: $1" >&2; exit 2 ;;
  esac
  shift
done
export DRY_RUN CLAUDE_FMT REPORT_MODE

# trava: cron de 20min não pode empilhar com um run lento de ssh-fanout.
# --no-notify é read-only → não trava. flock só no Linux (macOS segue sem).
if [ "$REPORT_MODE" != "1" ] && command -v flock >/dev/null 2>&1; then
  exec 9>"${BASE}/.lock"
  flock -n 9 || { log "outro run em andamento, saindo."; exit 0; }
fi

# janela de silêncio (backup): pula o run de notificação. Dashboard/dry-run seguem.
if [ "$REPORT_MODE" != "1" ] && [ "$DRY_RUN" != "1" ] && in_quiet_window; then
  log "janela de silêncio ${QUIET_START}-${QUIET_END} — pulando (sem checks nem alertas)."
  exit 0
fi

# carrega plugins (cada um chama register_check)
shopt -s nullglob
for p in "${BASE}"/checks.d/*.sh; do
  # shellcheck source=/dev/null
  . "$p"
done
shopt -u nullglob
[ "${#CHECKS[@]}" -eq 0 ] && { log "nenhum check carregado em checks.d/"; exit 1; }

snapshot_base   # guarda os thresholds-base (defaults+watch.env) p/ os profiles resetarem

INV="${WATCH_HOSTS:-${BASE}/hosts.list}"
n_total=$(grep -cvE '^[[:space:]]*(#|$)' "$INV")

# inventário: "alias [label] [profile]"; '#' comenta; 'local' = este host
n_hosts=0
while read -r alias label profile _rest; do
  [ -z "${alias:-}" ] && continue
  case "$alias" in \#*) continue;; esac
  [ -z "${label:-}" ] && label="$alias"
  [ "$alias" = "local" ] && [ "$label" = "local" ] && label="$(hostname -s)"

  CUR_HOST="$alias"; CUR_LABEL="$label"; CUR_PROFILE="${profile:-default}"
  apply_profile "$CUR_PROFILE"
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
