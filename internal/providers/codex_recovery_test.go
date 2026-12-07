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

func TestTheRecoveryProbesOnlyCodexAndOnlyTheLockedAccountsAndKeepsItsClock(t *testing.T) {
	if r := codexRecoverer(nil, nil, nil); r != nil {
		t.Fatal("a recoverer without a store or a reader must not exist")
	}
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	rec := &codexRecovery{now: func() time.Time { return now }, probed: map[string]time.Time{}}
	if rec.Recover(context.Background(), "openai", "m", []repository.Connection{{ID: "c1"}}) {
		t.Fatal("another provider was probed")
	}
	if rec.claim("c1") != true || rec.claim("c1") != false {
		t.Fatal("one connection was probed twice inside the window")
	}
	now = now.Add(codexProbeTTL)
	if rec.claim("c1") != true {
		t.Fatal("the window did not expire")
	}
}

func TestNotLimitedIsEveryWindowUnderItsShare(t *testing.T) {
	for name, tc := range map[string]struct {
		reading quota.Reading
		want    bool
	}{
		"room":            {quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 10, Total: 100}}}, true},
		"a full window":   {quota.Reading{Quotas: map[string]quota.Quota{"weekly": {Used: 100, Total: 100}}}, false},
		"one full of two": {quota.Reading{Quotas: map[string]quota.Quota{"a": {Used: 1, Total: 9}, "b": {Used: 9, Total: 9}}}, false},
		"unlimited":       {quota.Reading{Quotas: map[string]quota.Quota{"a": {Unlimited: true}}}, true},
		"no windows":      {quota.Reading{Quotas: map[string]quota.Quota{}}, false},
		"a message":       {quota.Reading{Message: "Codex reported no quota", Quotas: map[string]quota.Quota{"a": {Used: 0, Total: 9}}}, false},
	} {
		if got := notLimited(tc.reading); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestAProbeThatFindsRoomClearsTheLockAndOneThatDoesNotKeepsIt(t *testing.T) {
	st := store.Migrated(t)
	conn, err := st.Connections().Create(context.Background(), repository.ConnInput{Provider: "codex", AuthType: "oauth", Name: "a", Fields: map[string]string{"accessToken": `"t"`}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Connections().LockFromLevel(context.Background(), conn.ID, "m", 429, "limit", func(int) (time.Time, int, bool) {
		return time.Now().Add(time.Hour), 0, true
	}); err != nil {
		t.Fatal(err)
	}
	rec := &codexRecovery{conns: st.Connections(), now: time.Now, probed: map[string]time.Time{}}
	reader := &fakeQuotaReader{reading: quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 100, Total: 100}}}}
	rec.quota = reader
	if rec.probe(context.Background(), conn, "m") {
		t.Fatal("a still-limited account was unlocked")
	}
	reader.reading = quota.Reading{Quotas: map[string]quota.Quota{"session": {Used: 1, Total: 100}}}
	if !rec.probe(context.Background(), conn, "m") {
		t.Fatal("a released lock was kept")
	}
	if c, _, _ := st.Connections().Get(context.Background(), conn.ID); lockActive(c, "m") {
		t.Fatalf("the lock survived: %s", c.Data)
	}
}

func lockActive(c repository.Connection, model string) bool {
	_, ok := c.Doc().GetString("modelLock_" + model)
	return ok
}
