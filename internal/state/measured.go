package state

import "gitlab.gutocarvalho.net/open/base/goweb/pgkit"

// What each key measured last, in words (the message people would receive): the panel and the
// API show it, the state machine never reads it. A table of its own, so the one the bash
// version's import fills stays as it is.
const measuredTable = `CREATE TABLE IF NOT EXISTS measured (key TEXT PRIMARY KEY, message TEXT NOT NULL)`

func init() {
	schema = append(schema, measuredTable)
	pgMigrations = append(pgMigrations, pgkit.Migration{Name: "monitora-2", SQL: measuredTable})
}

const maxMessage = 500

// PutMessage stores what key measured.
func (s *Store) PutMessage(key, message string) error {
	if r := []rune(message); len(r) > maxMessage {
		message = string(r[:maxMessage-1]) + "…"
	}
	_, err := s.DB.Exec(s.q(`INSERT INTO measured(key, message) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET message=excluded.message`), key, message)
	return err
}

// Messages is every key's last message. A read-only store finds no table until a run of this
// version makes it: then there is none.
func (s *Store) Messages() (map[string]string, error) {
	out := map[string]string{}
	rows, err := s.DB.Query(`SELECT key, message FROM measured`)
	if s.empty(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, m string
		if err := rows.Scan(&k, &m); err != nil {
			return nil, err
		}
		out[k] = m
	}
	return out, rows.Err()
}
