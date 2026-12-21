package sweep

import (
	"fmt"
	"io"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
)

func pad(s string, w int) string {
	if n := len([]rune(s)); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

// Render prints the report table: alerts first, a blank line between hosts, colours only
// when color is set (a terminal).
func Render(w io.Writer, lang i18n.Lang, rows []Row, at time.Time, color bool) {
	if len(rows) == 0 {
		fmt.Fprintln(w, lang.T("report.empty"))
		return
	}
	var grn, red, ylw, bold, dim, rst string
	if color {
		grn, red, ylw, bold, dim, rst = "\033[32m", "\033[31m", "\033[33m", "\033[1m", "\033[2m", "\033[0m"
	}
	wh, wc, ws, wa := 4, 5, 7, 3
	for _, r := range rows {
		wh = max(wh, len([]rune(r.Host)))
		wc = max(wc, len([]rune(r.Check)))
		ws = max(ws, len([]rune(r.Subject)))
		wa = max(wa, len([]rune(r.Ack)))
	}
	fmt.Fprintf(w, "%s%s  %s  %s  %s  %s  %s%s\n", bold, pad("HOST", wh), pad("CHECK", wc), pad("SUBJECT", ws), pad("STATUS", 6), pad("ACK", wa), "INFO", rst)
	fmt.Fprintf(w, "%s%s%s\n", dim, strings.Repeat("-", wh+wc+ws+wa+8+16), rst)
	nok, nbad, nack := 0, 0, 0
	prev := ""
	for _, bad := range []bool{true, false} {
		for _, r := range rows {
			if r.Bad != bad {
				continue
			}
			if prev != "" && r.Host != prev {
				fmt.Fprintln(w)
			}
			label, c := "OK", grn
			if r.Bad {
				label, c = lang.T("report.alert"), red
				nbad++
				if r.Ack != "" {
					c = ylw
					nack++
				}
			} else {
				nok++
			}
			fmt.Fprintf(w, "%s  %s%s%s  %s  %s%s%s  %s%s%s  %s\n", pad(r.Host, wh), dim, pad(r.Check, wc), rst, pad(r.Subject, ws),
				c, pad(label, 6), rst, ylw, pad(r.Ack, wa), rst, r.Info)
			prev = r.Host
		}
	}
	fmt.Fprintf(w, "\n"+lang.Raw("report.footer")+"\n", len(rows), grn, nok, rst, red, nbad, rst, ylw, nack, rst, dim, at.Format("2006-01-02 15:04:05"), rst)
}
