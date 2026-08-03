# bolha-watch

Vigia proativo **minimalista** da bolhaverse. Um script bash que, a cada 20 min (cron),
varre um inventário de hosts e **só cutuca quando algo cruza um limite** — disco cheio,
memória saturada ou load alto. Sem Grafana, sem Prometheus, sem Alertmanager: o alerta
chega como **DM no Mastodon** (`@gutocarvalho@bolha.us`) e mensagem no **Mattermost**.
Você vê, você resolve.

> Filosofia: objetividade e pragmatismo. Um operador solo não precisa de uma stack de
> observabilidade — precisa de um cutucão confiável quando (e **só** quando) algo merece olhar.

## O que ele checa (hoje)

| Check | Alerta quando | Detalhe |
|-------|---------------|---------|
| `reach` | host não responde ao SSH | roda 1º; se cai, seta `SKIP_HOST` e os demais pulam o host |
| `disk`  | uso ≥ `DISK_PCT` (85%) em qualquer mount real | por mount; ignora tmpfs/overlay/etc |
| `inode` | uso de inode ≥ `DISK_INODE_PCT` (85%) | disco "cheio" às vezes é inode |
| `mem`   | uso ≥ `MEM_PCT` (90%) **sustentado** por `MEM_MIN_DURATION` (15min) | histerese via estado |
| `load`  | `load15` > `nproc` × `LOAD_FACTOR` | usa a média de **15min** do `/proc/loadavg` (o "sustentado" sai de graça) |

Thresholds valem por-host via **profiles** (col3 do inventário → `profiles.d/<nome>.conf`), e alertas
individuais podem ser silenciados por **ack** (ver abaixo).

## Anti-ruído (o que o torna usável)

O `report()` central é uma máquina de estado por `host+check+sujeito`, então:

- **Notifica só na transição** OK→ALERTA (não a cada run — senão seriam 72 toots/dia com disco parado em 87%).
- **Re-lembra** um alerta ainda ativo só a cada `RENOTIFY` (6h).
- **Manda recuperação** (✅) quando volta ao normal — você sabe que pode parar de olhar.
- **Histerese** (`mem`): só alerta se a condição persiste pelo tempo mínimo.

## Modos de execução

```sh
bash watch.sh                 # modo cron: roda a máquina de estado e NOTIFICA nos canais
bash watch.sh --dry-run       # roda tudo mas não envia; imprime o digest que enviaria
bash watch.sh --no-notify     # DASHBOARD: varre e imprime tabela na tela; NÃO notifica nem toca no estado
bash watch.sh --claude-fmt    # saída compacta (STATE|...|  e SUMMARY|...) pra parsing

# silenciar / reconhecer alertas (só cala os canais; o alerta continua no relatório):
bash watch.sh ack   <label> <check> <subject> [mute|daily|weekly|<seg>] [<Nd|Nh|Nm>]
bash watch.sh unack <label> <check> <subject>
bash watch.sh acks            # lista os acks ativos
```

O `--no-notify` é read-only quanto ao estado: dá pra rodar do seu Mac (que já alcança a frota
pelo `~/.ssh/config`) a qualquer hora sem interferir no dedup do cron que roda no host do status.

```
$ bash watch.sh --no-notify
HOST       CHECK  SUBJECT    STATUS  INFO
-------------------------------------------------
bw-tango   disk   /          OK      30% usado
status     disk   /          OK      79% usado
...
20 linhas — 20 OK, 0 ALERTA  (2026-08-02 19:19:19)
```

## ACK / silêncio

Quando você **já sabe** de um alerta (ex: disco no talo esperando servidor novo), silencie sem
apagar nada do radar. **ACK só cala os canais** — o alerta continua no `--no-notify`, em amarelo,
com a tag `ACK:...`. Um ack é um override de renotify por alerta, com expiração opcional:

```sh
watch.sh ack proxmox-tango disk /var/lib/vz mute        # silêncio total
watch.sh ack proxmox-tango disk /var/lib/vz daily       # lembra 1x/dia em vez de a cada 6h
watch.sh ack proxmox-tango disk /var/lib/vz daily 30d   # ...e o ack expira em 30 dias
watch.sh unack proxmox-tango disk /var/lib/vz
watch.sh acks
```

Modos: `mute` (nunca notifica) · `daily`/`weekly`/`hourly` · `<segundos>`. O ack **some sozinho**
quando o alerta recupera (próxima quebra volta a ser notícia) ou quando expira.

## Profiles (thresholds por-host)

A **col3** do inventário nomeia um profile (arquivo em `profiles.d/<nome>.conf` que sobrescreve as
tunables). Precedência: defaults (`lib/common.sh`) < `watch.env` (global) < profile (por-host).

```sh
# hosts.list
tango       proxmox-tango                 # sem col3 = default
ns1-claude  ns1            small-box       # 2 vCPU, load pulsante → LOAD_FACTOR=2.0
```
```sh
# profiles.d/small-box.conf
LOAD_FACTOR=2.0
```

## Tipos de alvo (coluna 1 do inventário)

- `local` — o próprio host do runner, sem ssh
- `<alias-ssh>` — resolve no `~/.ssh/config` do runner; pode ser conexão direta (endpoint
  público) **ou via `ProxyJump`** pra um IP interno (o runner central alcança guests internos
  saltando pelo Proxmox público deles). Colisão de IP interno (ex: 2 nginx no mesmo `.124`)
  se resolve com `HostKeyAlias` por bloco.
- `lxc:<nó>:<vmid>` — container LXC inspecionado por **`pct exec`** no nó Proxmox (o host já é
  root e enxerga o container). **Sem sshd/chave no container**; o `lxcfs` virtualiza `/proc`,
  então disk/mem/load são por-container. `run_on` embrulha o comando em base64.

## Arquitetura

```
watch.sh            orquestrador: inventário → por host (profile) → cada check → dedup/estado → envio
lib/common.sh       run_on (ssh|local), máquina de estado report()+ack, profiles, canais, tabela
watch.env           segredos + overrides globais (chmod 600, NÃO versionado)  ← de watch.env.example
hosts.list          inventário: alias label [profile] (NÃO versionado)        ← de hosts.list.example
checks.d/*.sh       plugins drop-in (00-reach roda 1º)
profiles.d/*.conf   thresholds por-host (versionado)
acks/               1 arquivo por alerta silenciado (NÃO versionado)
state/              1 arquivo por host+check+sujeito (estado do dedup)
```

**Runner central**: roda em `status.gutocarvalho.net` (host do UptimeKuma, IP Vultr — externo à
infra Proxmox, não cai junto). Um cron, uma credencial, um inventário. Alcança a frota por SSH.

## Escrevendo um check novo (o ponto do `checks.d/`)

Um plugin é burro: ele só descobre o valor atual e chama `report` dizendo `BAD` ou `OK`.
Todo o dedup/histerese/notificação é do orquestrador. Contrato:

```sh
# checks.d/40-foo.sh
check_run_foo() {
  # CUR_HOST = alias ssh (ou 'local');  CUR_LABEL = rótulo do host
  local valor
  valor=$(run_on "$CUR_HOST" 'comando-remoto') || { log "warn: foo falhou em $CUR_LABEL"; return; }

  # report <check> <sujeito> <BAD|OK> <msg> <detalhe> [min_duration_seg]
  if [ condição-ruim ]; then
    report "foo" "algum-sujeito" "BAD" "descrição do problema" "detalhe opcional" 0
  else
    report "foo" "algum-sujeito" "OK"  "estado atual" "" 0
  fi
}
register_check check_run_foo    # <- registra o plugin
```

Ideias pra `checks.d/` futuro: `dns` (resolução/serial das zonas), `ntp` (offset), `ssh`
(porta viva), `http` (status de vhost), `cert` (dias pra expirar), `reach` (host respondeu ao SSH?).

## Deploy

```sh
# no host do status (ou onde for rodar)
git clone git@gitlab.gutocarvalho.net:bolhaverse/bolha-watch.git ~/bolha-watch
cd ~/bolha-watch
cp watch.env.example watch.env && chmod 600 watch.env   # preencher token do Mastodon + webhook
cp hosts.list.example hosts.list                        # preencher inventário
bash watch.sh --dry-run                                 # conferir
crontab -e   # */20 * * * * /usr/bin/bash /home/USER/bolha-watch/watch.sh >/dev/null 2>&1
```

## Configuração (`watch.env`)

| Var | Default | Descrição |
|-----|---------|-----------|
| `MASTODON_URL` | `https://bolha.us` | instância |
| `MASTODON_TARGET` | `gutocarvalho` | handle local que recebe o DM |
| `MASTODON_TOKEN` | — | access token do bot remetente |
| `MATTERMOST_WEBHOOK` | — | URL do incoming webhook |
| `DISK_PCT` / `DISK_INODE_PCT` | `85` | limite de disco / inode |
| `MEM_PCT` / `MEM_MIN_DURATION` | `90` / `900` | limite de mem / duração mínima (seg) |
| `LOAD_FACTOR` | `1.0` | fator sobre `nproc` |
| `RENOTIFY` | `21600` | intervalo de re-lembrete (seg) |

## Limitações conhecidas

- **Canal único de fato**: o alerta depende de Mastodon/Mattermost estarem de pé e da rede.
  Se o host do Mastodon encher o disco, o alerta que avisaria isso pode não sair — por isso
  há **dois canais** (idealmente em infra separada). Um dead-man's-switch (heartbeat) é um TODO.
- **Rodar sob `bash`** (o ambiente do dono é zsh; bashismos quebram em zsh). Checks `local`
  assumem Linux (`/proc`, `df -T`, `nproc`).
