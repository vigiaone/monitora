// Package i18n holds every text monitora prints or sends, in English and Portuguese. The
// Portuguese texts are byte-for-byte the ones the bash version (bolha-watch) sent, so a
// switch with MONITORA_LANG=pt changes nothing for the people reading the alerts.
package i18n

import (
	"fmt"
	"strings"
)

// Lang is "en" or "pt".
type Lang string

var texts = map[string][2]string{ // key: {en, pt}
	// checks
	"reach.local":   {"local", "local"},
	"reach.ok":      {"ssh ok", "ssh ok"},
	"reach.bad":     {"SSH did not respond (%ss)", "SSH não respondeu (%ss)"},
	"reach.stuck":   {"/etc/pve of the node is stuck (pmxcfs) — guest not tested", "/etc/pve do nó travado (pmxcfs) — guest não testado"},
	"disk.bad":      {"%d%% used (limit %s%%)", "%d%% usado (limite %s%%)"},
	"disk.free":     {"free %sGiB", "livre %sGiB"},
	"disk.ok":       {"%d%% used", "%d%% usado"},
	"inode.bad":     {"inode %d%% used (limit %s%%)", "inode %d%% usado (limite %s%%)"},
	"inode.free":    {"free %s", "livre %s"},
	"inode.ok":      {"inode %d%% used", "inode %d%% usado"},
	"mem.bad":       {"%d%% used (limit %s%% for %ss)", "%d%% usada (limite %s%% por %ss)"},
	"mem.free":      {"%sGiB free", "%sGiB livre"},
	"mem.ok":        {"%d%% used", "%d%% usada"},
	"load.bad":      {"load15 %s > %s cpus", "load15 %s > %s cpus"},
	"load.ok":       {"load15 %s (%s cpus)", "load15 %s (%s cpus)"},
	"unit.ok":       {"{unit}.service active", "{unit}.service ativo"},
	"unit.bad":      {"{unit}.service {state}", "{unit}.service {state}"},
	"unit.unknown":  {"unknown", "desconhecido"},
	"port.ok":       {"{name} ({port}) listening", "{name} ({port}) escutando"},
	"port.bad":      {"{name} ({port}) NOT listening", "{name} ({port}) NAO escuta"},
	"http.ok":       {"{url} answers (HTTP {code})", "{url} responde (HTTP {code})"},
	"http.bad":      {"{url} failed: {body}", "{url} falhou: {body}"},
	"dig.ok":        {"{name} resolves with DNSSEC ({server}:{port})", "{name} resolvendo com DNSSEC ({server}:{port})"},
	"dig.bad":       {"{name} does NOT resolve/validate ({server}:{port}): {out}", "{name} NAO resolve/valida ({server}:{port}): {out}"},
	"dig.noanswer":  {"no answer", "sem resposta"},
	"cert.ok":       {"cert expires in {days} days", "cert vence em {days} dias"},
	"cert.bad":      {"cert expires in {days} days", "cert vence em {days} dias"},
	"warn.df":       {"warn: df failed on %s", "warn: df falhou em %s"},
	"warn.meminfo":  {"warn: meminfo failed on %s", "warn: meminfo falhou em %s"},
	"warn.memtotal": {"warn: invalid MemTotal on %s", "warn: MemTotal inválido em %s"},
	"warn.loadavg":  {"warn: loadavg failed on %s", "warn: loadavg falhou em %s"},
	"warn.nproc":    {"warn: invalid nproc on %s", "warn: nproc inválido em %s"},
	"warn.cmd":      {"warn: %s failed on %s", "warn: %s falhou em %s"},
	// digest
	"digest.header":       {"🚨 %s — %s", "🚨 %s — %s"},
	"digest.new":          {"🔴 %s", "🔴 %s"},
	"digest.still":        {"🔁 (still) %s", "🔁 (ainda) %s"},
	"digest.ok":           {"✅ (ok) %s", "✅ (ok) %s"},
	"ntfy.still":          {"(still) ", "(ainda) "},
	"log.noevents":        {"no events.", "sem eventos."},
	"store.down":          {"state database unreachable — %d problems measured now could not be judged", "banco de estado inacessível — %d problemas medidos agora não puderam ser avaliados"},
	"store.up":            {"state database back after %s", "banco de estado de volta depois de %s"},
	"config.refused":      {"monitora.yaml refused — running on the last good copy (the reason is in the log)", "monitora.yaml recusado — rodando com a última cópia boa (o motivo está no log)"},
	"config.ok":           {"monitora.yaml accepted again after %s", "monitora.yaml aceito de novo depois de %s"},
	"log.requested":       {"run requested by %s", "rodada pedida por %s"},
	"config.refused.none": {"monitora.yaml refused and no good copy to run on — this run did not happen (the reason is in the log)", "monitora.yaml recusado e sem cópia boa para rodar — esta rodada não aconteceu (o motivo está no log)"},
	"log.dry":             {"DRY-RUN, not sending. Digest:", "DRY-RUN, não enviando. Digest:"},
	"log.sent":            {"sent: %d new, %d reminders, %d recoveries.", "enviado: %d novos, %d re-lembretes, %d recuperações."},
	"log.locked":          {"another run in progress, leaving.", "outro run em andamento, saindo."},
	"log.quiet":           {"quiet window %s-%s — skipping (no checks, no alerts).", "janela de silêncio %s-%s — pulando (sem checks nem alertas)."},
	// report table
	"report.alert":  {"ALERT", "ALERTA"},
	"report.empty":  {"(no data — empty inventory or unreachable hosts)", "(sem dados — inventário vazio ou hosts inacessíveis)"},
	"report.footer": {"%d lines — %s%d OK%s, %s%d ALERT%s %s(%d in ACK)%s  %s(%s)%s", "%d linhas — %s%d OK%s, %s%d ALERTA%s %s(%d em ACK)%s  %s(%s)%s"},
	"report.sweep":  {"  sweeping [%d/%d] %s …", "  varrendo [%d/%d] %s …"},
	// acks
	"ack.usage":    {"usage: monitora ack <label> <check> <subject> [mute|daily|weekly|hourly|<sec>] [<Nd|Nh|Nm>]", "uso: monitora ack <label> <check> <subject> [mute|daily|weekly|hourly|<seg>] [<Nd|Nh|Nm>]"},
	"ack.badmode":  {"invalid mode: %s (use mute|daily|weekly|hourly|<seconds>)", "modo inválido: %s (use mute|daily|weekly|hourly|<segundos>)"},
	"ack.done":     {"ack: %s %s %s  mode=%s", "ack: %s %s %s  modo=%s"},
	"ack.until":    {"  until %s", "  até %s"},
	"unack.usage":  {"usage: monitora unack <label> <check> <subject>", "uso: monitora unack <label> <check> <subject>"},
	"unack.done":   {"ack removed: %s %s %s", "ack removido: %s %s %s"},
	"ack.fromfile": {"%s %s %s is acked in monitora.yaml: change it there", "%s %s %s tem ack no monitora.yaml: mude lá"},
	"unack.none":   {"no ack for: %s %s %s", "sem ack pra: %s %s %s"},
	"acks.line":    {"%-16s %-6s %-18s mode=%-8s %s", "%-16s %-6s %-18s modo=%-8s %s"},
	"acks.until":   {"until %s", "até %s"},
	"acks.forever": {"no expiry", "sem expiração"},
	"acks.none":    {"(no active ack)", "(nenhum ack ativo)"},
}

// T formats the text for key (fmt verbs).
func (l Lang) T(key string, a ...any) string {
	return fmt.Sprintf(l.raw(key), a...)
}

// Raw is the text without formatting.
func (l Lang) raw(key string) string {
	t, ok := texts[key]
	if !ok {
		return key
	}
	if l == "pt" {
		return t[1]
	}
	return t[0]
}

// Raw returns the unformatted text (templates with {placeholders}).
func (l Lang) Raw(key string) string { return l.raw(key) }

// Fill replaces {name} placeholders in a template.
func Fill(tmpl string, vars map[string]string) string {
	pairs := make([]string, 0, len(vars)*2)
	for k, v := range vars {
		pairs = append(pairs, "{"+k+"}", v)
	}
	return strings.NewReplacer(pairs...).Replace(tmpl)
}

// Keys lists every key (for the both-languages test).
func Keys() []string {
	out := make([]string, 0, len(texts))
	for k := range texts {
		out = append(out, k)
	}
	return out
}

// Add puts a check's own texts next to the built-in ones (decision 0011). It runs from the
// check's init (checks.Register); a key already taken or a missing language panics at start.
// The keys then go through TestTextsInBothLanguages like every other text.
func Add(m map[string][2]string) {
	for k, v := range m {
		if _, ok := texts[k]; ok {
			panic("i18n: text " + k + " added twice")
		}
		if v[0] == "" || v[1] == "" {
			panic("i18n: text " + k + " needs en and pt")
		}
		texts[k] = v
	}
}

// Pair returns both texts of a key.
func Pair(key string) (en, pt string) { t := texts[key]; return t[0], t[1] }
