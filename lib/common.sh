# shellcheck shell=bash
# lib/common.sh — helpers do bolha-watch: config, run_on, máquina de estado, canais.
# Sem shebang: é sourced pelo watch.sh.

# ---- diretórios (BASE setado pelo watch.sh) ----
STATE_DIR="${BASE}/state"
LOG_FILE="${BASE}/watch.log"

# ---- defaults de threshold (sobrescrevíveis no watch.env) ----
: "${DISK_PCT:=85}"          # disco: alerta acima de N% de uso
: "${DISK_INODE_PCT:=85}"    # inode: alerta acima de N% de uso
: "${MEM_PCT:=90}"           # memória: alerta acima de N% de uso
: "${MEM_MIN_DURATION:=900}" # ...sustentada por N segundos (15min)
: "${LOAD_FACTOR:=1.0}"      # load15 > nproc*fator
: "${RENOTIFY:=21600}"       # re-lembrar de um alerta ainda ativo a cada N seg (6h)
: "${SSH_TIMEOUT:=10}"

# ---- flags de runtime (setadas pelo watch.sh) ----
: "${DRY_RUN:=0}"
: "${CLAUDE_FMT:=0}"
: "${REPORT_MODE:=0}"   # --no-notify: só imprime tabela, NÃO notifica nem mexe no estado

# ---- estado por-host corrente (setado pelo loop do orquestrador) ----
CUR_HOST=""
CUR_LABEL=""

# ---- coletores de eventos do run ----
EV_NEW=()        # alertas novos (OK->ALERTA)
EV_RENOTIFY=()   # ainda em alerta, re-lembrete
EV_RECOVERY=()   # voltou ao normal (ALERTA->OK)
ROWS=()          # modo --no-notify: linhas da tabela  (host|check|subject|OK/BAD|info)

# ---- registro de checks (plugins chamam register_check) ----
CHECKS=()
register_check() { CHECKS+=("$1"); }

log() {
  local msg="[$(date '+%F %T')] $*"
  echo "$msg" >>"$LOG_FILE"
  [ "$CLAUDE_FMT" = "1" ] || echo "$msg" >&2
}

# run_on <host> <cmd...> : executa local (host=local) ou via ssh BatchMode.
# -n / </dev/null é OBRIGATÓRIO: sem isso o ssh sorve o stdin do laço
# `while read ... done < <(hosts.list)` e o inventário morre no 1º host.
run_on() {
  local host="$1"; shift
  if [ "$host" = "local" ]; then
    bash -c "$*" </dev/null
  else
    ssh -n -o BatchMode=yes -o ConnectTimeout="$SSH_TIMEOUT" \
        -o StrictHostKeyChecking=accept-new "$host" "$*"
  fi
}

now() { date +%s; }

_sanitize() { echo "$1" | tr -c 'A-Za-z0-9._-' '_'; }

# report <check> <subject> <BAD|OK> <msg> <detail> [min_duration]
# Máquina de estado central: dedup + histerese. Usa CUR_HOST/CUR_LABEL.
# Estado em arquivo: "estado|since|last_notify"  (estado ∈ OK|PENDING|ALERTING)
report() {
  local check="$1" subject="$2" raw="$3" msg="$4" detail="$5" mindur="${6:-0}"

  # modo --no-notify: só coleta pra tabela; NÃO mexe no estado nem notifica.
  if [ "$REPORT_MODE" = "1" ]; then
    local info="$msg"; [ -n "$detail" ] && info="${info} — ${detail}"
    ROWS+=("${CUR_LABEL}|${check}|${subject}|${raw}|${info}")
    return 0
  fi

  local key; key="$(_sanitize "$CUR_HOST")__$(_sanitize "$check")__$(_sanitize "$subject")"
  local sf="${STATE_DIR}/${key}"
  local t; t="$(now)"

  local pstate psince plast
  if [ -f "$sf" ]; then
    IFS='|' read -r pstate psince plast <"$sf"
  fi
  : "${pstate:=OK}"; : "${psince:=0}"; : "${plast:=0}"

  local line="${CUR_LABEL} [${check}/${subject}] ${msg}"
  [ -n "$detail" ] && line="${line} — ${detail}"

  if [ "$raw" = "BAD" ]; then
    local nstate="$pstate" nsince="$psince" nlast="$plast"
    if [ "$pstate" = "OK" ]; then nsince="$t"; nstate="PENDING"; nlast=0; fi

    if [ "$nstate" != "ALERTING" ] && [ $(( t - nsince )) -ge "$mindur" ]; then
      nstate="ALERTING"; nlast="$t"; EV_NEW+=("$line")
    elif [ "$nstate" = "ALERTING" ] && [ $(( t - nlast )) -ge "$RENOTIFY" ]; then
      nlast="$t"; EV_RENOTIFY+=("$line")
    fi
    echo "${nstate}|${nsince}|${nlast}" >"$sf"
    [ "$CLAUDE_FMT" = "1" ] && echo "STATE|${CUR_LABEL}|${check}|${subject}|${nstate}|${msg}"
  else
    if [ "$pstate" = "ALERTING" ]; then EV_RECOVERY+=("${CUR_LABEL} [${check}/${subject}] ${msg}"); fi
    echo "OK|0|0" >"$sf"
    [ "$CLAUDE_FMT" = "1" ] && echo "STATE|${CUR_LABEL}|${check}|${subject}|OK|${msg}"
  fi
}

# ---- canais ----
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
  # DM pro dono: menção + visibility=direct. Limite ~500 chars.
  local body="@${MASTODON_TARGET} ${text}"
  body="${body:0:490}"
  curl -sk -o /dev/null -w '' -X POST \
    -H "Authorization: Bearer ${MASTODON_TOKEN}" \
    --data-urlencode "status=${body}" \
    --data-urlencode "visibility=direct" \
    "${MASTODON_URL%/}/api/v1/statuses" --max-time 15
}

# monta o digest e dispara nos dois canais (1 msg por run, não 1 por evento).
flush_alerts() {
  local n_new="${#EV_NEW[@]}" n_re="${#EV_RENOTIFY[@]}" n_rec="${#EV_RECOVERY[@]}"
  if [ $(( n_new + n_re + n_rec )) -eq 0 ]; then
    log "sem eventos."
    return 0
  fi

  local text="🚨 bolha-watch — $(date '+%F %T')"
  local e
  for e in "${EV_NEW[@]}";      do text+=$'\n'"🔴 $e"; done
  for e in "${EV_RENOTIFY[@]}"; do text+=$'\n'"🔁 (ainda) $e"; done
  for e in "${EV_RECOVERY[@]}"; do text+=$'\n'"✅ (ok) $e"; done

  if [ "$DRY_RUN" = "1" ]; then
    log "DRY-RUN, não enviando. Digest:"
    printf '%s\n' "$text" >&2
    return 0
  fi
  send_mattermost "$text"
  send_mastodon "$text"
  log "enviado: ${n_new} novos, ${n_re} re-lembretes, ${n_rec} recuperações."
}

# render_report — modo --no-notify: tabela alinhada, ALERTAs no topo, cor em TTY.
render_report() {
  local n="${#ROWS[@]}"
  if [ "$n" -eq 0 ]; then echo "(sem dados — inventário vazio ou hosts inacessíveis)"; return 0; fi

  local grn="" red="" bold="" dim="" rst=""
  if [ -t 1 ]; then
    grn=$'\e[32m'; red=$'\e[31m'; bold=$'\e[1m'; dim=$'\e[2m'; rst=$'\e[0m'
  fi

  local wh=4 wc=5 ws=7 r host check subj st info
  for r in "${ROWS[@]}"; do
    IFS='|' read -r host check subj st info <<<"$r"
    [ "${#host}"  -gt "$wh" ] && wh="${#host}"
    [ "${#check}" -gt "$wc" ] && wc="${#check}"
    [ "${#subj}"  -gt "$ws" ] && ws="${#subj}"
  done

  printf "${bold}%-${wh}s  %-${wc}s  %-${ws}s  %-6s  %s${rst}\n" HOST CHECK SUBJECT STATUS INFO
  printf "${dim}%s${rst}\n" "$(printf '%*s' $((wh+wc+ws+6+20)) '' | tr ' ' '-')"

  local nok=0 nbad=0 pass color label
  for pass in BAD OK; do          # ALERTAs primeiro
    for r in "${ROWS[@]}"; do
      IFS='|' read -r host check subj st info <<<"$r"
      [ "$st" = "$pass" ] || continue
      if [ "$st" = "BAD" ]; then label="ALERTA"; color="$red"; nbad=$((nbad+1))
      else label="OK"; color="$grn"; nok=$((nok+1)); fi
      printf "%-${wh}s  ${dim}%-${wc}s${rst}  %-${ws}s  ${color}%-6s${rst}  %s\n" \
        "$host" "$check" "$subj" "$label" "$info"
    done
  done
  printf "\n%d linhas — ${grn}%d OK${rst}, ${red}%d ALERTA${rst}  ${dim}(%s)${rst}\n" \
    "$n" "$nok" "$nbad" "$(date '+%F %T')"
}
