// Package state is the alert state machine (one entry per host+check+subject), the acks, and
// their SQLite storage. The machine is a transcription of report() in the bash version:
// notify on transitions only, hold with a minimum duration, remind every RENOTIFY, recovery
// clears the ack, PENDING that clears is silent.
package state

import "strings"

// States.
const (
	OK       = "OK"
	Pending  = "PENDING"
	Alerting = "ALERTING"
)

// Mute is the ack mode that never reminds and swallows the recovery.
const Mute = "mute"

// muteRenotify is what bash used for "never" (2000000000 s).
const muteRenotify = 2000000000

// Entry is the stored state of one key.
type Entry struct {
	State      string
	Since      int64 // when it went bad (PENDING/ALERTING)
	LastNotify int64 // last alert or reminder
}

// Ack silences a key: Renotify is "mute" or seconds; Until is the expiry (0 = none).
type Ack struct {
	Key      string
	Renotify string
	Until    int64
	Label    string
	Check    string
	Subject  string
	Created  string
}

// ParseMode turns an ack mode (mute, daily, weekly, hourly or seconds) into the stored
// renotify value; ok is false for anything else.
func ParseMode(mode string) (renotify string, ok bool) {
	switch mode {
	case "mute":
		return Mute, true
	case "daily":
		return "86400", true
	case "weekly":
		return "604800", true
	case "hourly":
		return "3600", true
	}
	if mode == "" || len(mode) > 9 {
		return "", false
	}
	for _, c := range mode {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return mode, true
}

// Active reports whether the ack applies at now (an expired ack is not active).
func (a *Ack) Active(now int64) bool {
	return a != nil && !(a.Until > 0 && now > a.Until)
}

// Event kinds.
const (
	EvNone = iota
	EvNew
	EvRenotify
	EvRecovery
)

// Outcome is what one observation did.
type Outcome struct {
	Next     Entry
	Event    int
	Acked    bool // an active ack was found (for --claude-fmt)
	ClearAck bool // recovered from ALERTING: the ack goes (the next break is news)
}

// Step applies one observation. prev is the stored entry (zero value = never seen = OK), ack
// the key's active ack or nil (the caller drops expired ones), renotify the host's RENOTIFY.
func Step(prev Entry, bad bool, minDur int64, now int64, ack *Ack, renotify int64) Outcome {
	p := prev
	if p.State == "" {
		p.State = OK
	}
	if bad {
		o := Outcome{}
		effRN := renotify
		if ack != nil {
			o.Acked = true
			if ack.Renotify == Mute {
				effRN = muteRenotify
			} else {
				effRN = atoi(ack.Renotify)
			}
		}
		n := p
		if p.State == OK {
			n = Entry{State: Pending, Since: now, LastNotify: 0}
		}
		if n.State != Alerting && now-n.Since >= minDur {
			n.State = Alerting
			n.LastNotify = now
			if ack == nil { // an ack swallows the first alert
				o.Event = EvNew
			}
		} else if n.State == Alerting && now-n.LastNotify >= effRN {
			n.LastNotify = now
			o.Event = EvRenotify
		}
		o.Next = n
		return o
	}
	o := Outcome{Next: Entry{State: OK}}
	if p.State == Alerting {
		if !(ack != nil && ack.Renotify == Mute) {
			o.Event = EvRecovery
		}
		o.ClearAck = true
	}
	return o
}

// atoi is bash arithmetic on a validated ack mode (digits only); anything else is 0.
func atoi(s string) int64 {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

// Key is the bash version's file name for label/check/subject: every byte outside
// [A-Za-z0-9._-] becomes "_", and each part ends with an extra "_" (echo's newline went
// through tr too). Kept byte-for-byte so state and acks import as they are.
func Key(label, check, subject string) string {
	return sanitize(label) + "__" + sanitize(check) + "__" + sanitize(subject)
}

func sanitize(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	b.WriteByte('_')
	return b.String()
}
