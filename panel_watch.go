package main

import (
	"strconv"
	"strings"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
)

// The overview's "what monitora watches" box (decision 0011): built from the checks'
// registry and the configuration in use, so a new check or a changed threshold shows up here
// without touching the page.

type viewBuiltin struct {
	Names, What, Alert string
}

type viewDeclared struct {
	Type, Count, Text string
}

type viewWatch struct {
	Builtins []viewBuiltin
	Declared []viewDeclared
}

// declaredTypes are the types monitora.yaml's checks can have, in the order the box lists them.
var declaredTypes = []string{"unit", "port", "http", "dig", "cert"}

func (s *server) watchView(lang string, t map[string]string) viewWatch {
	var v viewWatch
	li := 0
	if lang == "pt" {
		li = 1
	}
	base := s.app.cfg.Base.Raw
	for _, i := range checks.Registered() {
		alert := i.Alert[li]
		for _, name := range i.Thresholds {
			alert = strings.ReplaceAll(alert, "{"+name+"}", base[name])
		}
		v.Builtins = append(v.Builtins, viewBuiltin{Names: strings.Join(i.Reports, " · "), What: i.What[li], Alert: alert})
	}
	count := map[string]int{}
	if cks, err := s.app.loadChecks(); err == nil {
		for _, c := range cks {
			if sp, ok := c.(*checks.Spec); ok {
				count[sp.Type]++
			}
		}
	} else {
		s.app.log("panel watch: %v", err)
	}
	for _, ty := range declaredTypes {
		v.Declared = append(v.Declared, viewDeclared{Type: ty, Count: strconv.Itoa(count[ty]), Text: t["decl_"+ty]})
	}
	return v
}

// builtinWhat is what a built-in check measures, for the checks page.
func builtinWhat(name, lang string) string {
	for _, i := range checks.Registered() {
		if i.Check.Name() == name {
			if lang == "pt" {
				return i.What[1]
			}
			return i.What[0]
		}
	}
	return ""
}
