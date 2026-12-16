package inventory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hosts.list")
	_ = os.WriteFile(p, []byte(`# comment
local                 status

web-1
lxc:node1:127   search   lxc-host-load
#old-host  old
vm:node1:608    bw  
db-1  db  small-box  extra words
local
`), 0o600)
	hs, err := Parse(p, "runner")
	if err != nil {
		t.Fatal(err)
	}
	want := []Host{
		{Alias: "local", Label: "status", Line: 2},
		{Alias: "web-1", Label: "web-1", Line: 4},
		{Alias: "lxc:node1:127", Label: "search", Profile: "lxc-host-load", Line: 5},
		{Alias: "vm:node1:608", Label: "bw", Line: 7},
		{Alias: "db-1", Label: "db", Profile: "small-box", Line: 8},
		{Alias: "local", Label: "runner", Line: 9},
	}
	if len(hs) != len(want) {
		t.Fatalf("got %+v", hs)
	}
	for i := range want {
		if hs[i] != want[i] {
			t.Errorf("%d: got %+v want %+v", i, hs[i], want[i])
		}
	}
}
