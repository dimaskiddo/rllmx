package providers

import (
	"context"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/store"
)

type fakeQuotaReader struct {
	reading quota.Reading
	err     error
	calls   int
}

func (f *fakeQuotaReader) Read(context.Context, repository.Connection, bool) (quota.Reading, error) {
	f.calls++
	return f.reading, f.err
}

func newTestRecovery(conns *repository.ConnectionsRepo, q usageReader, now func() time.Time) *lockRecovery {
	return newLockRecovery(context.Background(), conns, q, nil, now)
}

// wait blocks until every background read has ended.
func (r *lockRecovery) wait() { r.wg.Wait() }

func claimed(r *lockRecovery, id string, every time.Duration) bool {
	_, ok := r.reserve(id, every)
	return ok
}

func TestTheRecoveryProbesOnlyKnownProvidersAndKeepsItsClockPerProvider(t *testing.T) {
	if r := lockRecoverer(context.Background(), nil, nil, nil); r != nil {
		t.Fatal("a recoverer without a store or a reader must not exist")
	}
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	rec := newTestRecovery(nil, nil, func() time.Time { return now })
	if rec.Recover(context.Background(), "openai", "m", []repository.Connection{{ID: "c1"}}) {
		t.Fatal("another provider was probed")
	}
	codex, _ := ruleFor("codex")
	claude, _ := ruleFor("claude")
	if codex.every != 3*time.Minute || claude.every != 5*time.Minute || !claude.oauthOnly || codex.oauthOnly {
		t.Fatalf("%+v %+v", codex, claude)
	}
	if claimed(rec, "c1", codex.every) != true || claimed(rec, "c1", codex.every) != false {
		t.Fatal("one connection was probed twice inside the window")
	}
	now = now.Add(codex.every)
	if claimed(rec, "c1", codex.every) != true {
		t.Fatal("the window did not expire")
	}
	if claimed(rec, "c2", claude.every) != true {
		t.Fatal("a second connection shared the first one's window")
	}
}

func claudeReading(plan string, windows map[string]float64) quota.Reading {
	r := quota.Reading{Plan: plan, Quotas: map[string]quota.Quota{}}
	for name, used := range windows {
		r.Quotas[name] = quota.Share(used, time.Time{})
	}
	return r
}

type lockedConn struct {
	conn repository.Connection
	st   *repository.ConnectionsRepo
}

func lockConn(t *testing.T, provider, authType string, status int, until time.Duration) (lockedConn, *repository.ConnectionsRepo) {
	t.Helper()
	st := store.Migrated(t)
	conn, err := st.Connections().Create(context.Background(), repository.ConnInput{Provider: provider, AuthType: authType, Name: "a", Fields: map[string]string{"accessToken": `"t"`}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Connections().LockFromLevel(context.Background(), conn.ID, "m", status, "limit", func(int) (time.Time, int, bool) {
		return time.Now().Add(until), 0, true
	}); err != nil {
		t.Fatal(err)
	}
	conn, _, _ = st.Connections().Get(context.Background(), conn.ID)
	return lockedConn{conn: conn, st: st.Connections()}, st.Connections()
}

func TestAProbeThatFindsRoomClearsTheLockAndOneThatDoesNotKeepsIt(t *testing.T) {
	lc, conns := lockConn(t, "codex", "oauth", 429, time.Hour)
	reader := &fakeQuotaReader{reading: quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 100, Total: 100}}}}
	rec := newTestRecovery(conns, reader, time.Now)
	rule, _ := ruleFor("codex")
	if rec.probe(context.Background(), lc.conn, "m", rule, time.Now()) {
		t.Fatal("a still-limited account was unlocked")
	}
	reader.reading = quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 1, Total: 100}}}
	if !rec.probe(context.Background(), lc.conn, "m", rule, time.Now()) {
		t.Fatal("a released lock was kept")
	}
	if c, _, _ := conns.Get(context.Background(), lc.conn.ID); lockActive(c, "m") {
		t.Fatalf("the lock survived: %s", c.Data)
	}
}

func TestOnlyA429LockOfARightfulAccountIsProbed(t *testing.T) {
	room := quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 1, Total: 100}}}
	for name, tc := range map[string]struct {
		provider, authType string
		status             int
		want               bool
	}{
		"a limit":                   {"codex", "oauth", 429, true},
		"a server error stays":      {"codex", "oauth", 503, false},
		"a refused token stays":     {"codex", "oauth", 401, false},
		"a Claude login is read":    {"claude", "oauth", 429, true},
		"a Claude key is not asked": {"claude", "apikey", 429, false},
	} {
		lc, conns := lockConn(t, tc.provider, tc.authType, tc.status, time.Hour)
		reader := &fakeQuotaReader{reading: room}
		if tc.provider == "claude" {
			reader.reading = claudeReading("Claude Code", map[string]float64{"Session (5h)": 1})
		}
		rec := newTestRecovery(conns, reader, time.Now)
		got := rec.Recover(context.Background(), tc.provider, "m", []repository.Connection{lc.conn})
		if got != tc.want || (reader.calls > 0) != tc.want {
			t.Errorf("%s: cleared %v after %d reads", name, got, reader.calls)
		}
	}
}

// gatedReader holds its read until released, and can record a fresh failure
// while it is held, as a request that fails mid-probe would.
type gatedReader struct {
	reading quota.Reading
	enter   chan struct{}
	release chan struct{}
	during  func()
}

func (g *gatedReader) Read(context.Context, repository.Connection, bool) (quota.Reading, error) {
	g.enter <- struct{}{}
	<-g.release
	if g.during != nil {
		g.during()
	}
	return g.reading, nil
}

func TestAFailureRecordedDuringTheProbeKeepsTheLock(t *testing.T) {
	lc, conns := lockConn(t, "codex", "oauth", 429, time.Hour)
	g := &gatedReader{reading: quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 1, Total: 100}}}, enter: make(chan struct{}, 1), release: make(chan struct{}, 1)}
	g.release <- struct{}{}
	g.during = func() {
		time.Sleep(5 * time.Millisecond)
		_, _ = conns.LockFromLevel(context.Background(), lc.conn.ID, "m", 429, "again", func(int) (time.Time, int, bool) { return time.Now().Add(time.Hour), 0, true })
	}
	rec := newTestRecovery(conns, g, time.Now)
	if rec.Recover(context.Background(), "codex", "m", []repository.Connection{lc.conn}) {
		t.Fatal("a limit that arrived during the read was cleared")
	}
	if c, _, _ := conns.Get(context.Background(), lc.conn.ID); !lockActive(c, "m") {
		t.Fatal("the fresh lock was dropped")
	}
}

func TestAHintProbesInTheBackgroundAndNeverWaitsForTheRead(t *testing.T) {
	lc, conns := lockConn(t, "codex", "oauth", 429, time.Hour)
	g := &gatedReader{reading: quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 1, Total: 100}}}, enter: make(chan struct{}, 1), release: make(chan struct{})}
	rec := newTestRecovery(conns, g, time.Now)
	done := make(chan struct{})
	go func() {
		rec.Hint(context.Background(), "codex", "m", []repository.Connection{lc.conn})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the hint waited for the read")
	}
	<-g.enter
	close(g.release)
	rec.wait()
	if c, _, _ := conns.Get(context.Background(), lc.conn.ID); lockActive(c, "m") {
		t.Fatal("the background probe did not clear the lock")
	}
	// A second hint inside the window asks nothing.
	rec.Hint(context.Background(), "codex", "m", []repository.Connection{lc.conn})
	rec.wait()
	select {
	case <-g.enter:
		t.Fatal("a hint inside the window read the usage again")
	default:
	}
}

// blockedReader holds a read until its context ends, as a hung usage endpoint does.
type blockedReader struct{ entered chan struct{} }

func (b *blockedReader) Read(ctx context.Context, _ repository.Connection, _ bool) (quota.Reading, error) {
	b.entered <- struct{}{}
	<-ctx.Done()
	return quota.Reading{}, ctx.Err()
}

func TestAHintedProbeEndsWhenTheRecoverysLifetimeEnds(t *testing.T) {
	lc, conns := lockConn(t, "codex", "oauth", 429, time.Hour)
	life, stop := context.WithCancel(context.Background())
	b := &blockedReader{entered: make(chan struct{}, 1)}
	rec := newLockRecovery(life, conns, b, nil, time.Now)
	// The request that hinted is long gone; only the lifetime context is left.
	reqCtx, reqDone := context.WithCancel(context.Background())
	rec.Hint(reqCtx, "codex", "m", []repository.Connection{lc.conn})
	reqDone()
	<-b.entered
	stop()
	ended := make(chan struct{})
	go func() { rec.wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("the probe outlived the recovery's lifetime")
	}
}

func lockActive(c repository.Connection, model string) bool {
	_, ok := c.Doc().GetString("modelLock_" + model)
	return ok
}

func TestTheCatalogGuardIsBuiltOnceAndSharedByEveryReader(t *testing.T) {
	app := newApp(nil)
	h, err := NewHTTP(app)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := CatalogGuard(h, app), CatalogGuard(h, app); a == nil || a != b {
		t.Fatalf("each caller built its own guard: %p %p", a, b)
	}
}
