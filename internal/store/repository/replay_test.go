package repository

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/tests"
)

func TestAReplayEntryRoundTripsAndIsStoredSealed(t *testing.T) {
	s := newMigrated(t)
	r := s.Replay()
	ctx := context.Background()
	if err := r.Put(ctx, "thinking:k1", []byte("secret reasoning"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := r.Get(ctx, "thinking:k1")
	if err != nil || !ok || string(got) != "secret reasoning" {
		t.Fatalf("%q %v %v", got, ok, err)
	}
	for _, p := range s.strings(t, `SELECT "payload" FROM "replayEntries"`) {
		if strings.Contains(p, "secret reasoning") || !strings.HasPrefix(p, "enc:v1:") {
			t.Fatalf("the payload is not sealed: %q", p)
		}
	}
	if _, ok, _ := r.Get(ctx, "thinking:other"); ok {
		t.Fatal("an unknown key was found")
	}
}

func TestAReplayEntryIsReplacedByTheSameKey(t *testing.T) {
	s := newMigrated(t)
	r := s.Replay()
	ctx := context.Background()
	for _, v := range []string{"first", "second"} {
		if err := r.Put(ctx, "k", []byte(v), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if got, _, _ := r.Get(ctx, "k"); string(got) != "second" {
		t.Fatalf("got %q", got)
	}
	if n := s.one(t, `SELECT count(*) FROM "replayEntries"`); n != "1" {
		t.Fatalf("%s rows", n)
	}
}

func TestAnExpiredReplayEntryIsNotReturned(t *testing.T) {
	s := newMigrated(t)
	r := s.Replay()
	ctx := context.Background()
	if err := r.Put(ctx, "k", []byte("v"), time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := r.Get(ctx, "k"); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestAReplayEntryCopiedUnderAnotherKeyDoesNotOpen(t *testing.T) {
	s := newMigrated(t)
	r := s.Replay()
	ctx := context.Background()
	if err := r.Put(ctx, "a", []byte("v"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.stmt(s.SQ.DB, `INSERT INTO "replayEntries"("key","payload","expiresAt","sizeBytes") SELECT 'b',"payload","expiresAt","sizeBytes" FROM "replayEntries" WHERE "key" = 'a'`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := r.Get(ctx, "b"); ok || err != nil {
		t.Fatalf("a moved row opened: %v %v", ok, err)
	}
}

func TestAReplayEntrySealedUnderAnotherSecretReadsAsAMiss(t *testing.T) {
	tests.RequireSQLite(t)
	s := newMigrated(t)
	ctx := context.Background()
	if err := s.Replay().Put(ctx, "k", []byte("v"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	file := s.SQ.File
	s.SQ.Close()
	other := reopen(t, file, tests.OtherDBSecret)
	if _, ok, err := other.Replay().Get(ctx, "k"); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestADeletedReplayEntryIsGone(t *testing.T) {
	s := newMigrated(t)
	r := s.Replay()
	ctx := context.Background()
	if err := r.Put(ctx, "k", []byte("v"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.Get(ctx, "k"); ok {
		t.Fatal("the entry survived its delete")
	}
}

func TestPruneDropsExpiredRowsThenTheOldestOverTheCaps(t *testing.T) {
	for name, tc := range map[string]struct {
		rows, bytes int64
		want        []string
	}{
		"under the caps": {100, 1 << 20, []string{"k0", "k1", "k2", "k3", "k4"}},
		"over the rows":  {3, 1 << 20, []string{"k2", "k3", "k4"}},
		"over the bytes": {100, 25, []string{"k3", "k4"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newMigrated(t)
			r := s.Replay()
			ctx := context.Background()
			now := time.Now()
			if err := r.Put(ctx, "old", bytes.Repeat([]byte("x"), 10), now.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			for i := range 5 {
				if err := r.Put(ctx, fmt.Sprintf("k%d", i), bytes.Repeat([]byte("x"), 10), now.Add(time.Duration(i+1)*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Prune(ctx, tc.rows, tc.bytes); err != nil {
				t.Fatal(err)
			}
			if got := s.strings(t, `SELECT "key" FROM "replayEntries" ORDER BY "expiresAt"`); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("left %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTheReplayWriterDrainsOnCloseAndRefusesAfter(t *testing.T) {
	s := newMigrated(t)
	ctx := context.Background()
	w := s.Replay().NewWriter()
	for i := range 20 {
		if !w.Enqueue(fmt.Sprintf("k%d", i), []byte("v")) {
			t.Fatalf("entry %d was refused", i)
		}
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		if _, ok, _ := w.Get(ctx, fmt.Sprintf("k%d", i)); !ok {
			t.Fatalf("entry %d was lost", i)
		}
	}
	if w.Enqueue("late", []byte("v")) {
		t.Fatal("an entry was accepted after close")
	}
}

func TestExportPlainLeavesNoReplayRows(t *testing.T) {
	tests.RequireSQLite(t)
	s := newMigrated(t)
	s.open = testOpener(t)
	ctx := context.Background()
	if err := s.Replay().Put(ctx, "k", []byte("v"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	out, err := s.ExportPlain(ctx, filepath.Join(filepath.Dir(s.SQ.File), "exports"))
	if err != nil {
		t.Fatal(err)
	}
	ro := tests.OpenSQLiteReadOnly(t, out)
	var n []int64
	if err := ro.DB.Select(&n, `SELECT count(*) FROM "replayEntries"`); err != nil || n[0] != 0 {
		t.Fatalf("the export still holds replay rows: %v %v", n, err)
	}
}

func TestTheReplayTableIsCreatedWithItsIndex(t *testing.T) {
	s := newMigrated(t)
	if !s.hasTable("replayEntries") || !s.hasIndex(t, "replayEntries", "idx_replay_expires") {
		t.Fatal("the replay table or its index is missing")
	}
}
