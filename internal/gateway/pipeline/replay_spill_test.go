package pipeline

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
)

type fakeTable struct {
	mu   sync.Mutex
	rows map[string][]byte
	gets int
}

func newFakeTable() *fakeTable { return &fakeTable{rows: map[string][]byte{}} }

func (f *fakeTable) Get(_ context.Context, key string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	v, ok := f.rows[key]
	return v, ok, nil
}

func (f *fakeTable) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, key)
	return nil
}

func (f *fakeTable) Enqueue(key string, val []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[key] = val
	return true
}

func spillOver(c Loader, tbl ReplayTable) Loader {
	return spillLoader{Loader: c, ctx: context.Background(), tbl: tbl}
}

func TestATurnSurvivesARestartThroughTheTable(t *testing.T) {
	tbl := newFakeTable()
	w := newThinking(spillOver(thinkCache(), tbl), "key-1", "claude-opus-5", "conn-1")
	w.Remember(blocks("S1"), []string{"toolu_1"})

	restarted := newThinking(spillOver(thinkCache(), tbl), "key-1", "claude-opus-5", "conn-1")
	segs, ok := restarted.Restore([]string{"toolu_1"}, "conn-1")
	if !ok || len(segs) != 1 || segs[0].Blocks[0].Signature != "S1" {
		t.Fatalf("%+v %v", segs, ok)
	}
	reads := tbl.gets
	if _, ok := restarted.Restore([]string{"toolu_1"}, "conn-1"); !ok || tbl.gets != reads {
		t.Fatalf("a restored turn was read from the table again (%d reads after %d)", tbl.gets, reads)
	}
	if _, ok := newThinking(spillOver(thinkCache(), tbl), "key-2", "claude-opus-5", "conn-1").Restore([]string{"toolu_1"}, "conn-1"); ok {
		t.Fatal("another key restored the turn")
	}
}

func TestAnIssuedSignatureSurvivesARestart(t *testing.T) {
	tbl := newFakeTable()
	newThinking(spillOver(thinkCache(), tbl), "key-1", "claude-opus-5", "conn-1").Issued("SIG-X")
	if !newThinking(spillOver(thinkCache(), tbl), "key-1", "claude-opus-5", "conn-1").Known("SIG-X") {
		t.Fatal("an issued signature was forgotten with the process")
	}
}

func TestOnlyTheReplayGroupsSpillAndTheirTableKeyNamesTheGroup(t *testing.T) {
	tbl := newFakeTable()
	l := spillOver(thinkCache(), tbl)
	l.Set(cache.Response, "r", []byte("v"), 1)
	l.Set(cache.Thinking, "k", []byte("v"), 1)
	l.Set(cache.ToolCalls, "k", []byte("v"), 1)
	if len(tbl.rows) != 2 {
		t.Fatalf("rows = %v", tbl.rows)
	}
	for key := range tbl.rows {
		if !strings.HasPrefix(key, "thinking:") && !strings.HasPrefix(key, "toolcalls:") {
			t.Errorf("table key %q names no group", key)
		}
	}
	l.Delete(cache.Thinking, "k")
	if _, ok := tbl.rows["thinking:k"]; ok {
		t.Error("a delete left the row behind")
	}
	if _, ok := tbl.rows["toolcalls:k"]; !ok {
		t.Error("a delete in one group removed the other's row")
	}
}

func TestWithoutATableTheCacheIsUsedAsItIs(t *testing.T) {
	c := thinkCache()
	p := &call{p: &Pipeline{d: Deps{Signatures: c}}}
	if p.replays(context.Background()) != c {
		t.Fatal("the cache was wrapped without a table")
	}
	none := &call{p: &Pipeline{}}
	if none.replays(context.Background()) != nil {
		t.Fatal("a loader came from nothing")
	}
}
