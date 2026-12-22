// Package testdb gives each test its database: a SQLite file in the test's directory or, with
// GOWEB_TEST_BACKEND=postgres (and GOWEB_TEST_POSTGRES), a throwaway PostgreSQL database. The
// same tests run on both; CI runs both. Only tests import it.
package testdb

import (
	"os"
	"path/filepath"
	"testing"

	"gitlab.gutocarvalho.net/open/base/goweb/pgkit/pgtest"
)

// Postgres reports whether the tests run on PostgreSQL.
func Postgres() bool { return os.Getenv(pgtest.BackendEnv) == "postgres" }

// Target returns the database of a test whose files live in dir: <dir>/state.db, or a new
// PostgreSQL database's DSN.
func Target(t testing.TB, dir string) string {
	t.Helper()
	if Postgres() {
		if os.Getenv(pgtest.Env) == "" {
			t.Fatalf("%s=postgres needs %s", pgtest.BackendEnv, pgtest.Env)
		}
		return pgtest.DSN(t)
	}
	return filepath.Join(dir, "state.db")
}

// Use points MONITORA_DB at the test's database (for code that reads the environment) and
// returns it.
func Use(t *testing.T, dir string) string {
	t.Helper()
	target := Target(t, dir)
	t.Setenv("MONITORA_DB", target)
	return target
}
