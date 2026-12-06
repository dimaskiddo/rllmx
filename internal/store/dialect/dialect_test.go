package dialect

import (
	"strings"
	"testing"
	"time"
)

func TestRebind(t *testing.T) {
	tests := []struct {
		name string
		in   string
		d    Dialect
		want string
	}{
		{"sqlite is untouched", `SELECT * FROM "t" WHERE a = ? AND b = ?`, SQLite, `SELECT * FROM "t" WHERE a = ? AND b = ?`},
		{"none", `SELECT 1`, Postgres, `SELECT 1`},
		{"one", `SELECT * FROM "t" WHERE a = ?`, Postgres, `SELECT * FROM "t" WHERE a = $1`},
		{"many", `INSERT INTO "t"(a,b,c) VALUES (?,?,?)`, Postgres, `INSERT INTO "t"(a,b,c) VALUES ($1,$2,$3)`},
		{"question mark in a string literal", `SELECT '?' , ?`, Postgres, `SELECT '?' , $1`},
		{"escaped quote in a literal", `SELECT 'it''s ?', ?`, Postgres, `SELECT 'it''s ?', $1`},
		{"question mark in a quoted identifier", `SELECT "a?b" FROM t WHERE x = ?`, Postgres, `SELECT "a?b" FROM t WHERE x = $1`},
		{"escaped quote in an identifier", `SELECT "a""?b", ?`, Postgres, `SELECT "a""?b", $1`},
		{"question mark right after a literal", `SELECT 'x'?`, Postgres, `SELECT 'x'$1`},
		{"ten placeholders", `?,?,?,?,?,?,?,?,?,?`, Postgres, `$1,$2,$3,$4,$5,$6,$7,$8,$9,$10`},
		{"unterminated literal keeps the rest", `SELECT 'abc ?`, Postgres, `SELECT 'abc ?`},
		{"empty", ``, Postgres, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Rebind(tt.in, tt.d); got != tt.want {
				t.Fatalf("Rebind(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStripNUL(t *testing.T) {
	if got := StripNUL("a\x00b\x00"); got != "ab" {
		t.Fatalf("got %q", got)
	}
	if got := StripNUL("plain"); got != "plain" {
		t.Fatalf("got %q", got)
	}
}

// withLocal runs a test with the process in loc, which FormatTimestamp reads.
func withLocal(t *testing.T, loc *time.Location) {
	t.Helper()
	prev := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = prev })
}

func TestFormatTimestampWritesTheLocalOffset(t *testing.T) {
	withLocal(t, time.FixedZone("WIB", 7*3600))
	at := time.Date(2026, 10, 29, 7, 19, 30, 200_000_000, time.UTC)
	if got := FormatTimestamp(at); got != "2026-10-29T14:19:30.200+07:00" {
		t.Fatalf("got %q", got)
	}
	// A value already in the local zone is not shifted again.
	if got := FormatTimestamp(at.In(time.Local)); got != "2026-10-29T14:19:30.200+07:00" {
		t.Fatalf("got %q", got)
	}
}

func TestFormatTimestampKeepsMillisecondsAndUsesZInUTC(t *testing.T) {
	withLocal(t, time.UTC)
	at := time.Date(2026, 10, 29, 7, 19, 30, 200_000_000, time.UTC)
	if got := FormatTimestamp(at); got != "2026-10-29T07:19:30.200Z" {
		t.Fatalf("trailing zeros lost: %q", got)
	}
	at = at.Truncate(time.Second)
	if got := FormatTimestamp(at); got != "2026-10-29T07:19:30.000Z" {
		t.Fatalf("zero milliseconds lost or offset written: %q", got)
	}
}

func TestParseTimestampReadsEveryStoredForm(t *testing.T) {
	withLocal(t, time.FixedZone("WIB", 7*3600))
	for loc, in := range map[*time.Location]string{
		time.UTC:                      "2026-10-29T07:19:30.200Z",      // every build before local time
		time.FixedZone("WIB", 7*3600): "2026-10-29T14:19:30.200+07:00", // this build on a host in WIB
	} {
		withLocal(t, loc)
		tm, err := ParseTimestamp(in)
		if err != nil {
			t.Fatalf("ParseTimestamp(%q): %v", in, err)
		}
		if got := FormatTimestamp(tm); got != in {
			t.Fatalf("round trip of %q gave %q", in, got)
		}
	}
	// users.createdAt carries no milliseconds.
	noMillis, err := ParseTimestamp("2026-11-24T08:48:09Z")
	if err != nil || !noMillis.Equal(time.Date(2026, 11, 24, 8, 48, 9, 0, time.UTC)) {
		t.Fatalf("ParseTimestamp without milliseconds: %v, %v", noMillis, err)
	}
	// Old and new forms of one instant compare equal.
	a, _ := ParseTimestamp("2026-10-29T07:19:30.200Z")
	b, _ := ParseTimestamp("2026-10-29T14:19:30.200+07:00")
	if !a.Equal(b) {
		t.Fatal("the two stored forms name different instants")
	}
	if _, err := ParseTimestamp("2026-10-29"); err == nil {
		t.Fatal("a date without a time was accepted")
	}
}

func TestNewIDIsLowercaseV4(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := NewID()
		if len(id) != 36 || id[14] != '4' || id != strings.ToLower(id) {
			t.Fatalf("not a lowercase v4 uuid: %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate %q", id)
		}
		seen[id] = true
	}
}

func TestNullTextBindsEmptyAndNULOnlyAsNull(t *testing.T) {
	for in, want := range map[string]any{"": nil, "\x00\x00": nil, "a\x00b": "ab", "x": "x"} {
		if got := NullText(in); got != want {
			t.Errorf("NullText(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestBoolInt(t *testing.T) {
	if BoolInt(true) != 1 || BoolInt(false) != 0 {
		t.Fatal("BoolInt must be 1 for true and 0 for false")
	}
}

func TestHashKeyNamesAnEntryByItsPartsAndTheirOrder(t *testing.T) {
	// The digest of "a", a NUL and "b", computed outside this program: a cache key
	// that silently changed would orphan every entry written under the old one.
	const want = "59b271ae1bbcb1d31d41929817f4b16fb439eb4f31520b5ad1d5ce98920a7138"
	if got := HashKey("a", "b"); got != want {
		t.Fatalf("got %s", got)
	}
	if HashKey("a", "b") == HashKey("b", "a") {
		t.Fatal("order is ignored")
	}
	// The separator keeps "ab"+"c" apart from "a"+"bc".
	if HashKey("ab", "c") == HashKey("a", "bc") {
		t.Fatal("parts run together")
	}
}

func TestValidIdentAcceptsOnlyAPlainName(t *testing.T) {
	for name, want := range map[string]bool{
		"public":                true,
		"rllmx_analytics":       true,
		"_x":                    true,
		"A1":                    true,
		"":                      false,
		"1public":               false,
		"public; DROP TABLE":    false,
		`pub"lic`:               false,
		"public schema":         false,
		strings.Repeat("a", 64): false,
	} {
		if got := ValidIdent(name); got != want {
			t.Errorf("ValidIdent(%q) = %v, want %v", name, got, want)
		}
	}
}
