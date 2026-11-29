// Package dialect holds the SQL details that differ between the two engines and
// the stored-value formats: placeholder rebinding, NUL handling, booleans,
// timestamps and row ids. Nothing here touches a connection.
package dialect

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Dialect selects the SQL details that differ between the two engines.
type Dialect int

// Supported engines.
const (
	SQLite Dialect = iota
	Postgres
)

// BusyWait is the DSN pragma that makes a locked SQLite file wait instead of
// failing. It is the same value in config/database.go and in every one-off open
// of a foreign file, so a command and the server queue behind the same writer.
const BusyWait = "_pragma=busy_timeout(5000)"

// timestampLayout is the stored form: local time with its offset. Go writes Z
// for a zero offset, so a host in UTC stores exactly the bytes it always did.
const timestampLayout = "2006-01-02T15:04:05.000Z07:00"

// Of maps a Goravel connection name to its engine: "sqlite", "postgres" and the
// variants config/database.go declares (sqlite_ro, sqlite_analytics,
// postgres_analytics).
func Of(connection string) (Dialect, error) {
	switch {
	case connection == "sqlite" || strings.HasPrefix(connection, "sqlite_"):
		return SQLite, nil
	case connection == "postgres" || strings.HasPrefix(connection, "postgres_"):
		return Postgres, nil
	}
	return SQLite, fmt.Errorf("dialect: unsupported database connection %q", connection)
}

// Rebind rewrites ? placeholders to $1, $2... for PostgreSQL, whose Goravel
// driver passes SQL through and understands only the numbered form. Question
// marks inside string literals and quoted identifiers stay as they are; a
// doubled quote closes and reopens the quote, which has the same effect as an
// escape.
func Rebind(q string, d Dialect) string {
	if d != Postgres || !strings.Contains(q, "?") {
		return q
	}
	var b strings.Builder
	b.Grow(len(q) + 8)
	n := 0
	var quote byte
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case quote != 0:
			b.WriteByte(c)
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
			b.WriteByte(c)
		case c == '?':
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// StripNUL removes NUL bytes, which PostgreSQL cannot store in text.
func StripNUL(s string) string {
	if !strings.ContainsRune(s, 0) {
		return s
	}
	return strings.ReplaceAll(s, "\x00", "")
}

// NullText binds an empty string, after NUL removal, as SQL NULL.
func NullText(s string) any {
	if s = StripNUL(s); s == "" {
		return nil
	}
	return s
}

// BoolInt is the 0 or 1 a boolean column holds.
func BoolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// FormatTimestamp renders t the way the shared schema stores it: the server's
// local time, milliseconds, then the offset of that zone.
func FormatTimestamp(t time.Time) string { return t.In(time.Local).Format(timestampLayout) }

// ParseTimestamp reads a timestamp in any stored form: this program's offset
// form, the UTC Z form every earlier build wrote, and the millisecond-free
// RFC 3339 a few rows were created with.
func ParseTimestamp(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

// CompareTimestamps orders two stored timestamps by the instant they name, so
// the order holds when the offsets differ. A pair that does not parse falls back
// to its bytes, which keeps a damaged row in a stable place.
func CompareTimestamps(a, b string) int {
	ta, ea := ParseTimestamp(a)
	tb, eb := ParseTimestamp(b)
	if ea != nil || eb != nil {
		return strings.Compare(a, b)
	}
	return ta.Compare(tb)
}

// Now is the current time in the stored form.
func Now() string { return FormatTimestamp(time.Now()) }

// NewID returns a lowercase version 4 UUID.
func NewID() string { return uuid.NewString() }

// HashKey names a cache entry by the parts that make it unique: the hex SHA-256
// of the parts joined by a NUL, which no part can contain. The digest keeps a
// credential out of the key itself.
func HashKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}
