package state

import "gitlab.gutocarvalho.net/open/base/goweb/report"

// The queue for the central platform (vigia; the main package's report.go sends it), after the
// store's own tables. It plugs in through init; removing reporting deletes this file with the
// other report.go files.
func init() {
	schema = append(schema, report.Schema)
	pgMigrations = append(pgMigrations, report.PostgresMigrations[0])
}
