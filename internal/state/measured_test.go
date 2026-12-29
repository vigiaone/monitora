package state_test

import (
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/testdb"
)

func TestMessages(t *testing.T) {
	st, err := state.Open(testdb.Target(t, t.TempDir()), false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for run, key := range []string{"gone", "kept"} {
		if err := st.Put(key, "web", key, "x", state.Entry{State: state.OK}, int64(run*10)); err != nil {
			t.Fatal(err)
		}
		if err := st.PutMessage(key, "first"); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutMessage("kept", strings.Repeat("ã", 600)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GC(10, 5); err != nil {
		t.Fatal(err)
	}
	m, err := st.Messages()
	if err != nil || len(m) != 1 || len([]rune(m["kept"])) != 500 || !strings.HasSuffix(m["kept"], "…") {
		t.Fatalf("the last message, cut, and none for a forgotten key: %d %v", len(m), err)
	}
}

// The panel may be deployed before a run of this version made the table.
func TestMessagesBeforeTheTable(t *testing.T) {
	dsn := testdb.Target(t, t.TempDir())
	st, err := state.Open(dsn, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`DROP TABLE measured`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	ro, err := state.Open(dsn, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if m, err := ro.Messages(); err != nil || len(m) != 0 {
		t.Fatalf("%v %v", m, err)
	}
}
