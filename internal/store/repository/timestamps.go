package repository

import (
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// timeKeys are the connection document fields that hold a stored timestamp.
// Every builder here writes them through dialect, so one form is all a fresh
// row has.
var timeKeys = []string{
	"lastErrorAt",
	"lastTested",
	"lastUsedAt",
	"expiresAt",
	"lastRefreshAt",
	"rateLimitedUntil",
	"lastPingAt",
	"lastPingedResetAt",
}

// timeColumns are the stored timestamps outside a connection document. The
// _meta row is included: only migratedAt parses, and the rest is left alone.
var timeColumns = []struct {
	table string
	id    string
	cols  []string
}{
	{"providerConnections", "id", []string{"createdAt", "updatedAt"}},
	{"providerNodes", "id", []string{"createdAt", "updatedAt"}},
	{"apiKeys", "id", []string{"createdAt"}},
	{"combos", "id", []string{"createdAt", "updatedAt"}},
	{"users", "id", []string{"createdAt"}},
	{"_meta", "key", []string{"value"}},
}

// localizeValue renders a stored timestamp in the server's zone, and reports
// whether it changed. A value that is not a timestamp, including a sealed one,
// comes back as it was, and so does one already at the server's offset: it names
// the same clock reading whatever its precision.
func localizeValue(s string) (string, bool) {
	t, err := dialect.ParseTimestamp(s)
	if err != nil {
		return s, false
	}
	_, have := t.Zone()
	if _, want := t.In(time.Local).Zone(); have == want {
		return s, false
	}
	return dialect.FormatTimestamp(t), true
}

// localizeConnectionDoc converts every stored timestamp in a connection's data
// to the server's zone. A non-string value, encrypted or numeric, is skipped,
// and every other key keeps its bytes and its position.
func localizeConnectionDoc(doc string) (string, bool, error) {
	d, err := document.ParseDoc(doc)
	if err != nil {
		return doc, false, err
	}
	changed := false
	for _, key := range d.Keys() {
		if !isTimeKey(key) {
			continue
		}
		s, ok := d.GetString(key)
		if !ok {
			continue
		}
		out, hit := localizeValue(s)
		if !hit {
			continue
		}
		if err := d.SetString(key, out); err != nil {
			return doc, false, err
		}
		changed = true
	}
	if raw, ok := d.GetRaw("providerSpecificData"); ok {
		psd, err := document.ParseDoc(raw)
		if err != nil {
			// A damaged inner object is the secret scan's to report.
			return d.String(), changed, nil
		}
		if s, ok := psd.GetString("agentKeyExpiresAt"); ok {
			if out, hit := localizeValue(s); hit {
				if err := psd.SetString("agentKeyExpiresAt", out); err != nil {
					return doc, false, err
				}
				if err := d.SetRaw("providerSpecificData", psd.String()); err != nil {
					return doc, false, err
				}
				changed = true
			}
		}
	}
	if !changed {
		return doc, false, nil
	}
	return d.String(), true, nil
}

// isTimeKey reports whether a connection document key holds a stored timestamp.
func isTimeKey(key string) bool {
	if strings.HasPrefix(key, modelLockPrefix) {
		return true
	}
	for _, k := range timeKeys {
		if key == k {
			return true
		}
	}
	return false
}

// localizeTimestamps counts the rows whose stored timestamps are not in the
// server's zone, and with apply rewrites them. It is idempotent: a converted
// value renders to itself, so a second start finds nothing and writes nothing.
// A connection's data is rewritten alone; its updatedAt is the operator's
// record of an edit, not this pass's.
func (s *Store) localizeTimestamps(x sqldb.Conn, apply bool) (int, error) {
	n := 0
	// A connection whose columns and data both change is one row, not two.
	counted := map[string]bool{}
	for _, tc := range timeColumns {
		ok, err := s.hasTable(x, tc.table)
		if err != nil {
			return 0, err
		}
		if !ok {
			continue
		}
		id, table := sqldb.QuoteIdent(tc.id), sqldb.QuoteIdent(tc.table)
		q := `SELECT ` + id + ` AS id, COALESCE(` + sqldb.QuoteIdent(tc.cols[0]) + `, '') AS a`
		if len(tc.cols) > 1 {
			q += `, COALESCE(` + sqldb.QuoteIdent(tc.cols[1]) + `, '') AS b`
		}
		q += ` FROM ` + table
		var rows []timeRow
		if err := s.sel(x, &rows, q); err != nil {
			return 0, err
		}
		for _, row := range rows {
			values := []string{row.A, row.B}
			hit := false
			for i, col := range tc.cols {
				out, changed := localizeValue(values[i])
				if !changed {
					continue
				}
				hit = true
				if apply {
					if err := s.stmt(x, `UPDATE `+table+` SET `+sqldb.QuoteIdent(col)+`=? WHERE `+id+`=?`, out, row.ID); err != nil {
						return 0, err
					}
				}
			}
			if hit {
				n++
				counted[row.ID] = true
			}
		}
	}
	if ok, err := s.hasTable(x, "providerConnections"); err != nil {
		return 0, err
	} else if ok {
		rows, err := s.readPairs(x, "providerConnections", selectConns)
		if err != nil {
			return 0, err
		}
		for _, row := range rows {
			out, changed, err := localizeConnectionDoc(row.V)
			if err != nil || !changed {
				continue
			}
			if !counted[row.ID] {
				n++
			}
			if apply {
				if err := s.stmt(x, `UPDATE "providerConnections" SET "data"=? WHERE "id"=?`, dialect.StripNUL(out), row.ID); err != nil {
					return 0, err
				}
			}
		}
	}
	return n, nil
}

type timeRow struct {
	ID string `db:"id"`
	A  string `db:"a"`
	B  string `db:"b"`
}
