package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// quotaFake is the quota reader as the routes use it.
type quotaFake struct {
	reading    quota.Reading
	readErr    error
	forced     bool
	reset      quota.ResetResult
	resetErr   error
	grant      string
	credits    quota.ResetCredits
	creditsErr error
	consume    quota.ConsumeResult
	consumeErr error
}

func (f *quotaFake) Read(_ context.Context, _ repository.Connection, force bool) (quota.Reading, error) {
	f.forced = force
	return f.reading, f.readErr
}

func (f *quotaFake) ClaudeReset(_ context.Context, _ repository.Connection, grant string) (quota.ResetResult, error) {
	f.grant = grant
	return f.reset, f.resetErr
}

func (f *quotaFake) CodexCredits(context.Context, repository.Connection) (quota.ResetCredits, error) {
	return f.credits, f.creditsErr
}

func (f *quotaFake) CodexConsume(context.Context, repository.Connection) (quota.ConsumeResult, error) {
	return f.consume, f.consumeErr
}

// quotaRig is the usage rig with the quota routes and a fake reader behind them.
func quotaRig(t *testing.T) (*usageRig, *quotaFake) {
	t.Helper()
	r := newUsageRig(t)
	f := &quotaFake{}
	r.c.Quota = func() QuotaReader { return f }
	r.m.guard.Handle(r.m.router, server.ClassProtected, http.MethodGet, "/api/usage/{id}", r.c.Connection)
	r.m.guard.Handle(r.m.router, server.ClassProtected, http.MethodPost, "/api/usage/{id}/claude-reset", r.c.ClaudeReset)
	r.m.guard.Handle(r.m.router, server.ClassProtected, http.MethodGet, "/api/usage/{id}/codex-reset-credits", r.c.CodexCredits)
	r.m.guard.Handle(r.m.router, server.ClassProtected, http.MethodPost, "/api/usage/{id}/codex-reset-credits", r.c.CodexResetCredits)
	return r, f
}

func TestTheConnectionReadingAnswersWhatTheReaderSays(t *testing.T) {
	r, f := quotaRig(t)
	f.reading = quota.Reading{Plan: "Pro", Quotas: map[string]quota.Quota{
		"Session (5h)": {Used: 10, Total: 100, RemainingPercentage: 90},
	}}
	code, out, raw := r.m.call("GET", "/api/usage/"+r.conn.ID+"?force=1", "", true)
	if code != 200 || out["plan"] != "Pro" || !f.forced {
		t.Fatalf("%d %s forced=%v", code, raw, f.forced)
	}
	if quota := out["quotas"].(map[string]any)["Session (5h)"].(map[string]any); quota["remainingPercentage"] != float64(90) {
		t.Fatalf("row %v", quota)
	}

	code, out, raw = r.m.call("GET", "/api/usage/missing", "", true)
	if code != 404 || out["error"] != "Connection not found" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestAnUnreadableConnectionStillAnswers(t *testing.T) {
	r, f := quotaRig(t)
	f.readErr = quota.ErrUnsupported
	if code, out, raw := r.m.call("GET", "/api/usage/"+r.conn.ID, "", true); code != 200 ||
		out["message"] != "Usage API not implemented for openai" {
		t.Fatalf("%d %s", code, raw)
	}
	f.readErr = quota.ErrNotEligible
	if code, out, raw := r.m.call("GET", "/api/usage/"+r.conn.ID, "", true); code != 200 ||
		out["message"] != "Usage not available for this connection" {
		t.Fatalf("%d %s", code, raw)
	}
	f.readErr = quota.ErrExpired
	code, out, raw := r.m.call("GET", "/api/usage/"+r.conn.ID, "", true)
	if code != 401 || !strings.HasPrefix(out["error"].(string), "Credential refresh failed") {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestAResetRouteChecksTheProviderAndTheGrant(t *testing.T) {
	r, f := quotaRig(t)
	// The seeded connection is an OpenAI one.
	code, out, raw := r.m.call("POST", "/api/usage/"+r.conn.ID+"/claude-reset", `{"grantId":"g1"}`, true)
	if code != 400 || out["error"] != "Limit reset is only available for Claude OAuth connections." {
		t.Fatalf("%d %s", code, raw)
	}
	if f.grant != "" {
		t.Fatal("a reset was attempted for the wrong provider")
	}

	claude := seedConnection(t, r, "claude", "oauth")
	f.resetErr = quota.ErrInvalidGrant
	code, out, raw = r.m.call("POST", "/api/usage/"+claude.ID+"/claude-reset", `{"grantId":"BAD"}`, true)
	if code != 400 || out["error"] != "Invalid reset grant id." {
		t.Fatalf("%d %s", code, raw)
	}

	f.resetErr = nil
	f.reset = quota.ResetResult{OK: true, Status: 200, Result: "reset", ResetsLeft: 1}
	code, out, raw = r.m.call("POST", "/api/usage/"+claude.ID+"/claude-reset", `{"grantId":"grant-1"}`, true)
	if code != 200 || out["ok"] != true || f.grant != "grant-1" {
		t.Fatalf("%d %s grant=%q", code, raw, f.grant)
	}

	f.reset = quota.ResetResult{Status: 200, Result: "already_used"}
	code, out, raw = r.m.call("POST", "/api/usage/"+claude.ID+"/claude-reset", `{"grantId":"grant-1"}`, true)
	if code != 409 || out["message"] != "Reset not applied: already_used" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestACodexCreditIsListedAndSpent(t *testing.T) {
	r, f := quotaRig(t)
	codex := seedConnection(t, r, "codex", "oauth")

	code, out, raw := r.m.call("POST", "/api/usage/"+r.conn.ID+"/codex-reset-credits", "", true)
	if code != 400 || out["error"] != "Codex reset credits are only available for Codex connections." {
		t.Fatalf("%d %s", code, raw)
	}

	f.credits = quota.ResetCredits{AvailableCount: 2, Credits: []quota.Credit{{Status: "available"}}}
	code, out, raw = r.m.call("GET", "/api/usage/"+codex.ID+"/codex-reset-credits", "", true)
	if code != 200 || out["availableCount"] != float64(2) {
		t.Fatalf("%d %s", code, raw)
	}

	f.consume = quota.ConsumeResult{Code: "no_credit", Status: 200, Message: "No Codex reset credits available."}
	code, out, raw = r.m.call("POST", "/api/usage/"+codex.ID+"/codex-reset-credits", "", true)
	if code != 409 || out["code"] != "no_credit" {
		t.Fatalf("%d %s", code, raw)
	}

	// A lock left by the old deadline must go with the spent credit, or the
	// account keeps being turned away although the window is open.
	if _, err := r.m.st.Connections().LockFromLevel(context.Background(), codex.ID, "", 429, "limit", func(int) (time.Time, int, bool) {
		return time.Now().Add(time.Hour), 0, true
	}); err != nil {
		t.Fatal(err)
	}
	f.consume = quota.ConsumeResult{Reset: true, Status: 200, WindowsReset: 1, RedeemRequestID: "r1"}
	code, out, raw = r.m.call("POST", "/api/usage/"+codex.ID+"/codex-reset-credits", "", true)
	if code != 200 || out["reset"] != true || out["windows_reset"] != float64(1) {
		t.Fatalf("%d %s", code, raw)
	}
	if c, _, _ := r.m.st.Connections().Get(context.Background(), codex.ID); account.LockActive(c.Doc(), "", time.Now()) {
		t.Fatalf("a spent credit left the lock in place: %s", c.Data)
	}

	f.consume = quota.ConsumeResult{Status: 400, Message: "bad"}
	code, _, raw = r.m.call("POST", "/api/usage/"+codex.ID+"/codex-reset-credits", "", true)
	if code != 400 {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestTheClientListShowsOnlyReadableConnections(t *testing.T) {
	r, _ := quotaRig(t)
	client := &Providers{DB: func() *repository.Store { return r.m.st.Store }, Registry: r.m.pc.Registry}
	r.m.guard.Handle(r.m.router, server.ClassProtected, http.MethodGet, "/api/providers/client", client.Client)

	for i := range 3 {
		seedConnectionNamed(t, r, "claude", "oauth", "claude-"+string(rune('a'+i)), int64(i+1))
	}
	seedConnectionNamed(t, r, "openai", "apikey", "plain", 9)

	code, out, raw := r.m.call("GET", "/api/providers/client?pageSize=2", "", true)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	pagination := out["pagination"].(map[string]any)
	if pagination["total"] != float64(3) || pagination["pageSize"] != float64(2) || pagination["totalPages"] != float64(2) {
		t.Fatalf("pagination %v", pagination)
	}
	totals := out["totals"].(map[string]any)
	if totals["eligibleConnections"] != float64(3) {
		t.Fatalf("totals %v", totals)
	}
	if strings.Contains(raw, "sk-test") || strings.Contains(raw, "accessToken") || strings.Contains(raw, "apiKey") {
		t.Fatalf("the list carries a credential: %s", raw)
	}

	code, out, raw = r.m.call("GET", "/api/providers/client?provider=openai", "", true)
	if code != 200 || out["pagination"].(map[string]any)["total"] != float64(0) {
		t.Fatalf("an unreadable provider is listed: %d %s", code, raw)
	}
	if got := out["providerOptions"].([]any); len(got) != 1 || got[0] != "claude" {
		t.Fatalf("options %v", got)
	}

	if page, size := clientPaging("0", "900"); page != 1 || size != clientPageSizeMax {
		t.Fatalf("paging %d %d", page, size)
	}
	// A page past anything real cannot wrap the offset into a negative slice index.
	code, _, raw = r.m.call("GET", "/api/providers/client?page=461168601842738792&pageSize=500", "", true)
	if code != 200 {
		t.Fatalf("a huge page answered %d %s", code, raw)
	}
}

func TestAStaticUsageRouteWinsOverTheConnectionOne(t *testing.T) {
	r, _ := quotaRig(t)
	code, out, raw := r.m.call("GET", "/api/usage/stats", "", true)
	if code != 200 || out["totalRequests"] == nil {
		t.Fatalf("stats answered %d %s", code, raw)
	}
	code, out, raw = r.m.call("GET", "/api/usage/"+r.conn.ID, "", true)
	if code != 200 || out["error"] != nil {
		t.Fatalf("the connection route answered %d %s", code, raw)
	}
}

// seedConnection stores one more connection for a provider.
func seedConnection(t *testing.T, r *usageRig, provider, authType string) repository.Connection {
	t.Helper()
	return seedConnectionNamed(t, r, provider, authType, "work", 1)
}

func seedConnectionNamed(t *testing.T, r *usageRig, provider, authType, name string, priority int64) repository.Connection {
	t.Helper()
	fields := map[string]string{"apiKey": `"sk-test"`}
	if authType == "oauth" {
		fields = map[string]string{"accessToken": `"sk-test"`}
	}
	conn, err := r.m.st.Store.Connections().Create(context.Background(), repository.ConnInput{
		Provider: provider, AuthType: authType, Name: name, Fields: fields,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	value := priority
	if _, err := r.m.st.Store.Connections().Update(context.Background(), conn.ID, repository.ConnPatch{Priority: &value}); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestAPageIsASliceOfTheRowsAndAPastTheEndPageIsEmpty(t *testing.T) {
	for _, tt := range []struct{ total, page, size, from, to, pages int }{
		{0, 1, 20, 0, 0, 0},
		{3, 1, 2, 0, 2, 2},
		{3, 2, 2, 2, 3, 2},
		{3, 3, 2, 3, 3, 2},
		{3, 1_000_000, 500, 3, 3, 1},
		{40, 2, 20, 20, 40, 2},
	} {
		from, to, pages := pageSpan(tt.total, tt.page, tt.size)
		if from != tt.from || to != tt.to || pages != tt.pages {
			t.Errorf("%+v: got %d %d %d", tt, from, to, pages)
		}
	}
}

func TestOnlyReadableConnectionsAreListedAndTheirProvidersAreNamedOnceInOrder(t *testing.T) {
	rows, names := eligibleClients([]repository.Connection{
		{Provider: "kimi", AuthType: "apikey"}, {Provider: "claude", AuthType: "oauth"},
		{Provider: "claude", AuthType: "apikey"}, {Provider: "claude", AuthType: "oauth"}, {Provider: "deepseek", AuthType: "oauth"},
	})
	if len(rows) != 3 || strings.Join(names, ",") != "claude,kimi" {
		t.Fatalf("%d rows, providers %v", len(rows), names)
	}
	if _, none := eligibleClients(nil); none == nil {
		t.Fatal("no providers must answer an empty list, not null")
	}
}

// The page sorts by what a person scans for: every account of one provider
// together, then the operator's own rank, then the name. The store renumbers a
// provider's ranks to 1..N on every change, so ranks are only ever distinct
// within a provider and two providers' first accounts both carry rank 1.
func TestTheClientListGroupsByProviderThenPriority(t *testing.T) {
	r, _ := quotaRig(t)
	client := &Providers{DB: func() *repository.Store { return r.m.st.Store }, Registry: r.m.pc.Registry}
	r.m.guard.Handle(r.m.router, server.ClassProtected, http.MethodGet, "/api/providers/client", client.Client)

	// Created interleaved on purpose: by rank alone the two providers' rank-1
	// accounts would sit together and the rest would alternate.
	seedConnectionNamed(t, r, "claude", "oauth", "claude-b", 2)
	seedConnectionNamed(t, r, "codex", "oauth", "codex-a", 1)
	seedConnectionNamed(t, r, "claude", "oauth", "claude-a", 1)
	seedConnectionNamed(t, r, "codex", "oauth", "codex-b", 2)

	code, out, raw := r.m.call("GET", "/api/providers/client?sort=priority&pageSize=50", "", true)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	var got []string
	for _, c := range out["connections"].([]any) {
		got = append(got, c.(map[string]any)["name"].(string))
	}
	want := []string{"claude-a", "claude-b", "codex-a", "codex-b"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestAnUnrankedAccountSortsAfterTheRankedOnesOfItsProvider(t *testing.T) {
	rows := []repository.Connection{
		{ID: "u", Provider: "claude", Name: "unset", Priority: 0},
		{ID: "b", Provider: "claude", Name: "b", Priority: 2},
		{ID: "a", Provider: "claude", Name: "a", Priority: 1},
		{ID: "x", Provider: "codex", Name: "x", Priority: 0},
	}
	sortClients(rows, false)
	var got []string
	for _, c := range rows {
		got = append(got, c.ID)
	}
	if strings.Join(got, ",") != "a,b,u,x" {
		t.Fatalf("order %v", got)
	}
}

// A body that is not JSON is a bad request. It used to be dropped, and a reset
// then ran, or failed, as if no grant had been sent.
func TestAResetWithAMalformedBodyIsRefusedBeforeAnythingIsAsked(t *testing.T) {
	r, f := quotaRig(t)
	claude := seedConnection(t, r, "claude", "oauth")
	code, _, raw := r.m.call("POST", "/api/usage/"+claude.ID+"/claude-reset", `{"grantId":`, true)
	if code != http.StatusBadRequest {
		t.Fatalf("%d %s", code, raw)
	}
	if f.grant != "" {
		t.Fatalf("a reset was attempted with grant %q from a broken body", f.grant)
	}
}

func claudeWindows(plan string, session, week float64) quota.Reading {
	return quota.Reading{Plan: plan, Quotas: map[string]quota.Quota{
		"Session (5h)": quota.Share(session, time.Time{}),
		"Weekly (7d)":  quota.Share(week, time.Time{}),
	}}
}

func lockForTest(t *testing.T, r *usageRig, id, model string, status int) {
	t.Helper()
	if _, err := r.m.st.Connections().LockFromLevel(context.Background(), id, model, status, "limit", func(int) (time.Time, int, bool) {
		return time.Now().Add(time.Hour), 1, true
	}); err != nil {
		t.Fatal(err)
	}
}

func lockedNow(t *testing.T, r *usageRig, id, model string) bool {
	t.Helper()
	c, _, _ := r.m.st.Connections().Get(context.Background(), id)
	return account.LockActive(c.Doc(), model, time.Now())
}

func TestAUsageReadThatShowsRoomReleasesA429Lock(t *testing.T) {
	r, f := quotaRig(t)
	claude := seedConnection(t, r, "claude", "oauth")
	lockForTest(t, r, claude.ID, "", 429)
	f.reading = claudeWindows("Claude Code", 10, 20)
	code, _, raw := r.m.call("GET", "/api/usage/"+claude.ID, "", true)
	if code != 200 || !f.forced {
		t.Fatalf("%d %s forced=%v: a 429 account is read fresh", code, raw, f.forced)
	}
	if lockedNow(t, r, claude.ID, "claude-opus-5-5") {
		t.Fatal("the lock outlived a reading that shows room")
	}
}

func TestAUsageReadThatShowsALimitKeepsTheLock(t *testing.T) {
	r, f := quotaRig(t)
	claude := seedConnection(t, r, "claude", "oauth")
	lockForTest(t, r, claude.ID, "", 429)
	f.reading = claudeWindows("Claude Code", 100, 20)
	if code, _, raw := r.m.call("GET", "/api/usage/"+claude.ID, "", true); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if !lockedNow(t, r, claude.ID, "claude-opus-5-5") {
		t.Fatal("a spent window released the lock")
	}
	f.reading = quota.Reading{Plan: "Claude Code", Message: "Claude reported no quota", Quotas: map[string]quota.Quota{}}
	r.m.call("GET", "/api/usage/"+claude.ID, "", true)
	if !lockedNow(t, r, claude.ID, "claude-opus-5-5") {
		t.Fatal("a reading with no windows released the lock")
	}
}

func TestAUsageReadLeavesARefusedTokenAndAnUnlockedAccountAlone(t *testing.T) {
	r, f := quotaRig(t)
	claude := seedConnection(t, r, "claude", "oauth")
	lockForTest(t, r, claude.ID, "", 401)
	f.reading = claudeWindows("Claude Code", 10, 20)
	r.m.call("GET", "/api/usage/"+claude.ID, "", true)
	if f.forced || !lockedNow(t, r, claude.ID, "claude-opus-5-5") {
		t.Fatalf("a 401 lock was read for or released: forced=%v", f.forced)
	}
}

func TestASpentClaudeResetFreesTheAccountsLocks(t *testing.T) {
	r, f := quotaRig(t)
	claude := seedConnection(t, r, "claude", "oauth")
	lockForTest(t, r, claude.ID, "", 429)
	f.reset = quota.ResetResult{OK: true, Status: 200, Result: "reset", ResetsLeft: 1}
	if code, _, raw := r.m.call("POST", "/api/usage/"+claude.ID+"/claude-reset", `{"grantId":"g"}`, true); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if lockedNow(t, r, claude.ID, "claude-opus-5-5") {
		t.Fatal("a reset left the lock in place")
	}
}
