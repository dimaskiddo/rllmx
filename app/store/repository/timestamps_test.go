package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	contractsdb "github.com/goravel/framework/contracts/database/db"
)

func inZone(t *testing.T, offsetSeconds int) {
	t.Helper()
	prev := time.Local
	time.Local = time.FixedZone("test", offsetSeconds)
	t.Cleanup(func() { time.Local = prev })
}

func TestLocalizeValueMovesAStoredTimeToTheServerZone(t *testing.T) {
	inZone(t, 7*3600)
	tests := []struct {
		name string
		in   string
		want string
		hit  bool
	}{
		{"utc is moved", "2026-10-29T07:19:30.200Z", "2026-10-29T14:19:30.200+07:00", true},
		{"already local is unchanged", "2026-10-29T14:19:30.200+07:00", "2026-10-29T14:19:30.200+07:00", false},
		{"no milliseconds is filled", "2026-11-24T08:48:09Z", "2026-11-24T15:48:09.000+07:00", true},
		{"a number is not a time", "1", "1", false},
		{"a sealed value is left alone", "enc:v1:abc.def", "enc:v1:abc.def", false},
		{"empty", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, hit := localizeValue(tt.in)
			if got != tt.want || hit != tt.hit {
				t.Fatalf("localizeValue(%q) = %q, %v; want %q, %v", tt.in, got, hit, tt.want, tt.hit)
			}
		})
	}
}

func TestLocalizeConnectionDocConvertsEveryStoredTime(t *testing.T) {
	inZone(t, 7*3600)
	doc := `{"id":"c1","name":"keep me","expiresAt":1,"modelLock_gpt":null,` +
		`"modelLock_x":"2026-10-29T07:19:30.200Z","lastErrorAt":"2026-10-29T08:00:00.000Z",` +
		`"lastTested":"2026-10-29T09:00:00.000Z","lastUsedAt":"2026-10-29T10:00:00.000Z",` +
		`"lastRefreshAt":"2026-10-29T11:00:00.000Z","rateLimitedUntil":"2026-10-29T12:00:00.000Z",` +
		`"lastPingAt":"2026-10-29T13:00:00.000Z","lastPingedResetAt":"2026-10-29T14:00:00.000Z",` +
		`"token":"enc:v1:key.wrap","providerSpecificData":{"agentKeyExpiresAt":"2026-10-29T15:00:00.000Z","tree":"keep"}}`
	out, changed, err := localizeConnectionDoc(doc)
	if err != nil || !changed {
		t.Fatalf("localizeConnectionDoc: %v, changed=%v", err, changed)
	}
	for _, want := range []string{
		`"modelLock_x":"2026-10-29T14:19:30.200+07:00"`,
		`"lastErrorAt":"2026-10-29T15:00:00.000+07:00"`,
		`"lastUsedAt":"2026-10-29T17:00:00.000+07:00"`,
		`"lastPingedResetAt":"2026-10-29T21:00:00.000+07:00"`,
		`"agentKeyExpiresAt":"2026-10-29T22:00:00.000+07:00"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	for _, keep := range []string{`"expiresAt":1`, `"token":"enc:v1:key.wrap"`, `"tree":"keep"`, `"modelLock_gpt":null`, `"name":"keep me"`} {
		if !strings.Contains(out, keep) {
			t.Fatalf("%s was not kept in %s", keep, out)
		}
	}
	if _, again, err := localizeConnectionDoc(out); err != nil || again {
		t.Fatal("a converted document was reported as changed again")
	}
}

func TestLocalizeTimestampsIsIdempotentAndLeavesUpdatedAt(t *testing.T) {
	inZone(t, 7*3600)
	s := newMigrated(t)
	ctx := context.Background()
	created, updated := "2026-10-29T07:00:00.000Z", "2026-10-29T08:00:00.000Z"
	data := `{"lastUsedAt":"2026-10-29T09:00:00.000Z","expiresAt":1}`
	s.exec(t, `INSERT INTO "providerConnections"("id","provider","authType","data","createdAt","updatedAt") VALUES (?,?,?,?,?,?)`,
		"c1", "codex", "oauth", data, created, updated)
	s.exec(t, `INSERT INTO "apiKeys"("id","key","createdAt") VALUES (?,?,?)`, "k1", "sk-1", created)

	n, err := s.localizeTimestamps(s.on(ctx), false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("counted %d rows, want 2", n)
	}
	// The count made no write.
	if got := s.column(t, `SELECT "createdAt" FROM "providerConnections" WHERE "id"='c1'`); got != created {
		t.Fatalf("a dry run changed createdAt to %q", got)
	}
	if err := s.Tx(ctx, func(tx contractsdb.Tx) error {
		_, err := s.localizeTimestamps(tx, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := s.column(t, `SELECT "createdAt" FROM "providerConnections" WHERE "id"='c1'`), "2026-10-29T14:00:00.000+07:00"; got != want {
		t.Fatalf("createdAt = %q, want %q", got, want)
	}
	if got := s.column(t, `SELECT "updatedAt" FROM "providerConnections" WHERE "id"='c1'`); got != "2026-10-29T15:00:00.000+07:00" {
		t.Fatalf("updatedAt = %q", got)
	}
	// The data is rewritten by itself; the columns above moved because they too
	// were stored in UTC.
	if got := s.column(t, `SELECT "data" FROM "providerConnections" WHERE "id"='c1'`); !strings.Contains(got, `"lastUsedAt":"2026-10-29T16:00:00.000+07:00"`) || !strings.Contains(got, `"expiresAt":1`) {
		t.Fatalf("data = %q", got)
	}
	if n, err := s.localizeTimestamps(s.on(ctx), false); err != nil || n != 0 {
		t.Fatalf("second scan: %d rows, %v", n, err)
	}
}

// column reads one string from the first row.
func (s *testStore) column(t testing.TB, query string) string {
	t.Helper()
	var out []string
	if err := s.Store.sel(s.on(context.Background()), &out, query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if len(out) == 0 {
		return ""
	}
	return out[0]
}

// A value already in the server's offset is the same instant in the same zone,
// whatever its precision, so it is left byte for byte: an older row written
// without milliseconds is not rewritten, or backed up for, on a UTC host.
func TestAValueAlreadyInTheServerOffsetIsLeftAsItIs(t *testing.T) {
	for name, tc := range map[string]struct {
		zone int
		in   string
	}{
		"utc without milliseconds":    {0, "2026-11-24T08:48:09Z"},
		"utc with nanoseconds":        {0, "2026-11-24T08:48:09.123456789Z"},
		"local without milliseconds":  {7 * 3600, "2026-11-24T15:48:09+07:00"},
		"negative offset, local form": {-5 * 3600, "2026-11-24T03:48:09.000-05:00"},
	} {
		t.Run(name, func(t *testing.T) {
			inZone(t, tc.zone)
			if got, hit := localizeValue(tc.in); hit || got != tc.in {
				t.Fatalf("localizeValue(%q) = %q, %v; want it untouched", tc.in, got, hit)
			}
		})
	}
}
