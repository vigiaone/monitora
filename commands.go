package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
)

// commands is `monitora commands`: every command a run sends to each SSH alias, for deploy/monitora-gate.
// The checks themselves are asked, over a runner that records and connects nowhere, so a check
// cannot be forgotten here.
func (a *app) commands() int {
	hosts, err := a.hosts()
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	cks, err := a.loadChecks()
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	r, _, err := a.runner()
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	sent := map[string][]string{}
	var order []string
	r.Record = func(alias, cmd string) {
		if _, ok := sent[alias]; !ok {
			order = append(order, alias)
		}
		if !slices.Contains(sent[alias], cmd) {
			sent[alias] = append(sent[alias], cmd)
		}
	}
	// what the runner itself fetches (http, a TLS endpoint) sends no command: canceled, it does nothing
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, inv := range hosts {
		if inv.Alias == "local" {
			continue
		}
		tun, err := a.cfg.Profile(inv.Profile)
		if err != nil {
			fmt.Fprintln(a.stderr, err)
			return 1
		}
		t, err := r.Target(inv.Alias)
		if err != nil {
			fmt.Fprintln(a.stderr, err)
			return 1
		}
		h := &checks.Host{Host: inv, T: t, Tun: tun, Lang: a.lang, SSHTimeout: a.cfg.SSHTimeout}
		for _, c := range cks {
			h.Skip = false // an empty answer means nothing here
			c.Run(ctx, h)
		}
	}
	for _, alias := range order {
		for _, cmd := range sent[alias] {
			first, _, _ := strings.Cut(cmd, "\n")
			fmt.Fprintf(a.stdout, "%s\t%x\t%.120q\n", alias, sha256.Sum256([]byte(cmd)), first)
		}
	}
	return 0
}
