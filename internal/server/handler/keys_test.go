package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/server/middleware"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

// signedSession is an authenticator that accepts any dashboard session, so a
// route behind ClassAlwaysProtected answers as a signed-in operator.
type signedSession struct {
	role string
	uid  string
}

func (signedSession) Session(*http.Request) bool { return true }
func (s signedSession) SessionInfo(*http.Request) (auth.Session, bool) {
	role := s.role
	if role == "" {
		role = auth.RoleAdmin
	}
	return auth.Session{Role: role, UserID: s.uid}, true
}
func (signedSession) APIKey(*http.Request) identity.KeyResult { return identity.KeyResult{} }
func (signedSession) RequireLogin(context.Context) bool       { return true }
func (signedSession) RequireAPIKey(context.Context) bool      { return true }

// keysRig is the five routes wired to a migrated store.
type keysRig struct {
	route    *gin.Engine
	sq       *store.Store
	resolver *auth.Keys
	changed  int
	users    *auth.Users
	keys     *Keys
}

func newKeysRig(t *testing.T, guardAuth server.Authenticator) *keysRig {
	t.Helper()
	sq := store.Migrated(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "machine-id"), []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	rig := &keysRig{sq: sq}
	rig.resolver = auth.NewKeys(func() *repository.Store { return sq.Store },
		cache.New(tests.NewCache(), cache.WithoutShared()), identity.NewKeys(""))
	rig.users = auth.NewUsers(auth.NewUserRepo(func() *repository.Store { return sq.Store }, 0))
	c := &Keys{
		DB:      func() *repository.Store { return sq.Store },
		Quota:   quota.NewLimits(func() *repository.Store { return sq.Store }, nil),
		Rates:   quota.NewRates(func() *repository.Store { return sq.Store }, nil),
		Codec:   identity.NewKeys(""),
		Machine: identity.NewMachine(""),
		Dir:     dir,
		Users:   rig.users,
		Changed: func() { rig.changed++; rig.resolver.Changed() },
	}
	uc := &Users{Users: rig.users, Pass: auth.NewPasswords(bcryptOnly{}, "")}
	r := tests.NewEngine(t)
	g := server.NewGuard(guardAuth, true)
	tests.Use(r,
		middleware.RequestID(), middleware.SecurityHeaders(server.NewTrust(nil), ""),
		middleware.SameOrigin(nil), middleware.Guard(g),
	)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodGet, "/api/keys", c.List)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPost, "/api/keys", c.Create)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodGet, "/api/keys/{id}", c.Show)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPost, "/api/keys/{id}/reveal", c.Reveal)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPut, "/api/keys/{id}", c.Update)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodDelete, "/api/keys/{id}", c.Delete)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodGet, "/api/users", uc.List)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPost, "/api/users", uc.Create)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPut, "/api/users/{id}", uc.Update)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPost, "/api/users/{id}/sso-sync", uc.SyncSSO)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodDelete, "/api/users/{id}", uc.Delete)
	rig.route = r
	rig.keys = c
	return rig
}

func (k *keysRig) call(t *testing.T, method, path, body string, peer string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = peer
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	k.route.ServeHTTP(rec, req)
	return rec
}

const (
	keysLocalPeer  = "127.0.0.1:5000"
	keysRemotePeer = "203.0.113.9:5000"
)

// create makes one key through the route and returns its id and value.
func (k *keysRig) create(t *testing.T, name string) (id, key string) {
	t.Helper()
	rec := k.call(t, http.MethodPost, "/api/keys", `{"name":"`+name+`"}`, keysLocalPeer)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.ID, out.Key
}

// live asks the key resolver whether a key is accepted, which is what a /v1
// request would do. The resolver caches like the server's, so a revocation is
// only seen at once because a mutation purged the group.
func (k *keysRig) live(t *testing.T, key string) bool {
	t.Helper()
	return k.resolver.Lookup(t.Context(), key).Status == identity.KeyValid
}

func TestACreatedKeyIsUsableAndAnsweredOnce(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, key := rig.create(t, "laptop")
	if id == "" || key == "" {
		t.Fatal("no id or key")
	}
	if identity.NewKeys("").Classify(key) != identity.ClassOK {
		t.Fatalf("the key %q does not classify as one this product wrote", key)
	}
	if !rig.live(t, key) {
		t.Fatal("a fresh key is not accepted")
	}
	row, found, _ := rig.sq.APIKeys().GetByID(t.Context(), id)
	if !found || !row.IsActive || row.AccessRestricted || row.Name != "laptop" {
		t.Fatalf("%+v", row)
	}
	if rig.changed == 0 {
		t.Fatal("creating a key did not refresh the key cache")
	}
}

func TestAKeyNameIsCheckedBeforeAnyRowIsWritten(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	for name, body := range map[string]string{
		"missing":   `{}`,
		"empty":     `{"name":"   "}`,
		"too long":  `{"name":"` + strings.Repeat("a", 65) + `"}`,
		"a control": `{"name":"a\u0007b"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := rig.call(t, http.MethodPost, "/api/keys", body, keysLocalPeer)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
	rows, _ := rig.sq.APIKeys().List(t.Context())
	if len(rows) != 0 {
		t.Fatalf("a refused name left %d rows", len(rows))
	}
	if rec := rig.call(t, http.MethodPost, "/api/keys", `{"name":"`+strings.Repeat("a", 64)+`"}`, keysLocalPeer); rec.Code != http.StatusCreated {
		t.Fatalf("a 64-byte name: %d", rec.Code)
	}
}

func TestTheListNeverCarriesTheWholeKey(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	_, one := rig.create(t, "one")
	_, two := rig.create(t, "two")
	rec := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	body := rec.Body.String()
	for _, key := range []string{one, two} {
		if strings.Contains(body, key) {
			t.Fatal("the list carried a whole key")
		}
	}
	var out struct {
		Keys []struct {
			Key string `json:"key"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Keys) != 2 {
		t.Fatalf("%v %v", err, out)
	}
	for _, k := range out.Keys {
		if !strings.Contains(k.Key, "…") {
			t.Fatalf("a list key %q is not masked", k.Key)
		}
	}
}

func TestOnlyTheRevealAnswersAWholeKey(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, key := rig.create(t, "one")
	rec := rig.call(t, http.MethodGet, "/api/keys/"+id, "", keysLocalPeer)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), key) || !strings.Contains(rec.Body.String(), "…") {
		t.Fatalf("a plain read must be masked: %d %s", rec.Code, rec.Body.String())
	}
	rec = rig.call(t, http.MethodPost, "/api/keys/"+id+"/reveal", "", keysLocalPeer)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), key) {
		t.Fatalf("the reveal: %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("a revealed key must not be cached: %q", got)
	}
	if rec := rig.call(t, http.MethodPost, "/api/keys/does-not-exist/reveal", "", keysLocalPeer); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown id: %d", rec.Code)
	}
	if rec := rig.call(t, http.MethodGet, "/api/keys/"+id+"/reveal", "", keysLocalPeer); rec.Code == http.StatusOK {
		t.Fatalf("the reveal answered a GET: %s", rec.Body.String())
	}
}

func TestNoKeyRouteAnswersWithoutASessionOrFromAStranger(t *testing.T) {
	// No session at all: ClassAlwaysProtected refuses even when requireLogin is off.
	rig := newKeysRig(t, nil)
	for _, rt := range [][2]string{{"GET", "/api/keys"}, {"POST", "/api/keys"}, {"GET", "/api/keys/x"}, {"POST", "/api/keys/x/reveal"}, {"PUT", "/api/keys/x"}, {"DELETE", "/api/keys/x"}} {
		if rec := rig.call(t, rt[0], rt[1], "{}", keysLocalPeer); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: %d", rt[0], rt[1], rec.Code)
		}
	}
	// A dashboard session is the whole requirement: an operator signed in from a
	// public address may manage keys, and a public caller without a session is
	// refused above by the same rule.
	signed := newKeysRig(t, signedSession{})
	if rec := signed.call(t, http.MethodGet, "/api/keys", "", keysRemotePeer); rec.Code != http.StatusOK {
		t.Fatalf("a signed-in remote operator answered %d", rec.Code)
	}
}

func TestRenamingAndTogglingChangeOnlyWhatWasAsked(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, key := rig.create(t, "before")
	rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"name":"after"}`, keysLocalPeer)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), id)
	if row.Name != "after" || !row.IsActive {
		t.Fatalf("%+v", row)
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"name":"`+strings.Repeat("a", 65)+`"}`, keysLocalPeer); rec.Code != http.StatusBadRequest {
		t.Fatalf("an over-long name: %d", rec.Code)
	}
	if !rig.live(t, key) {
		t.Fatal("a rename stopped the key working")
	}
}

func TestADisabledKeyStopsAtOnceAndComesBack(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, key := rig.create(t, "k")
	if !rig.live(t, key) {
		t.Fatal("the key does not work before it is disabled")
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"isActive":false}`, keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	if rig.live(t, key) {
		t.Fatal("a disabled key is still accepted; the cache was not refreshed")
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"isActive":true}`, keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	if !rig.live(t, key) {
		t.Fatal("an enabled key is refused")
	}
}

func TestADeletedKeyStopsAtOnce(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, key := rig.create(t, "k")
	// Look it up first, so the resolver holds the key in its cache: the delete
	// must purge it, or the key would still work for the cache's own lifetime.
	if !rig.live(t, key) {
		t.Fatal("the key does not work before it is deleted")
	}
	rec := rig.call(t, http.MethodDelete, "/api/keys/"+id, "", keysLocalPeer)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Key deleted successfully") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rig.live(t, key) {
		t.Fatal("a deleted key is still accepted")
	}
	if rec := rig.call(t, http.MethodDelete, "/api/keys/"+id, "", keysLocalPeer); rec.Code != http.StatusNotFound {
		t.Fatalf("deleting twice: %d", rec.Code)
	}
}

func TestAnAllowListRoundTripsAndIsRefusedWhenWrong(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "k")
	rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"access":{"restricted":true,"allow":["openai/gpt-4o","claude/claude-opus-5"]}}`, keysLocalPeer)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), id)
	if !row.AccessRestricted || len(row.AccessAllow) != 2 {
		t.Fatalf("%+v", row)
	}
	for name, body := range map[string]string{
		"a non-boolean":     `{"access":{"restricted":"yes"}}`,
		"an unknown field":  `{"access":{"restricted":true,"allow":[],"x":1}}`,
		"an overlong entry": `{"access":{"restricted":true,"allow":["` + strings.Repeat("m", 257) + `"]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, body, keysLocalPeer); rec.Code != http.StatusBadRequest {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAKeyBudgetRoundTripsAndIsRemovedWithTheKey(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "k")
	rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"quota":{"requests":{"day":100},"cost":{"total":2.5}}}`, keysLocalPeer)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"day":100`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if raw, ok, _ := rig.sq.KV().Get(t.Context(), repository.ScopeKeyLimits, id); !ok || !strings.Contains(raw, `"total":2.5`) {
		t.Fatalf("stored = %q %v", raw, ok)
	}
	// The listing carries it back.
	rec = rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if !strings.Contains(rec.Body.String(), `"quota":{"requests":{"day":100}`) {
		t.Fatalf("list = %s", rec.Body.String())
	}
	// An empty object clears it.
	rec = rig.call(t, http.MethodPut, "/api/keys/"+id, `{"quota":{}}`, keysLocalPeer)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"quota"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if _, ok, _ := rig.sq.KV().Get(t.Context(), repository.ScopeKeyLimits, id); ok {
		t.Fatal("the cleared budget left a row")
	}
	// A budget set again goes with the key.
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"quota":{"requests":{"day":1}}}`, keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	if rec := rig.call(t, http.MethodDelete, "/api/keys/"+id, "", keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	if _, ok, _ := rig.sq.KV().Get(t.Context(), repository.ScopeKeyLimits, id); ok {
		t.Fatal("the deleted key left its budget")
	}
}

func TestABadBudgetIsRefusedByName(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "k")
	for name, body := range map[string]string{
		"a bad window":   `{"quota":{"requests":{"week":1}}}`,
		"a bad type":     `{"quota":{"images":{"day":1}}}`,
		"a negative day": `{"quota":{"requests":{"day":-1}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := rig.call(t, http.MethodPut, "/api/keys/"+id, body, keysLocalPeer)
			if rec.Code != http.StatusBadRequest || !strings.Contains(strings.ToLower(rec.Body.String()), "quota") {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestTheCacheSwitchIsAKeyFieldAndTakesEffectAtOnce: the response cache is off
// for a key until the dashboard turns it on, and turning it off deletes the row
// rather than storing a false.
func TestTheCacheSwitchIsAKeyFieldAndTakesEffectAtOnce(t *testing.T) {
	k := newKeysRig(t, signedSession{})
	cacheOnGlobally(t, k)
	id, _ := k.create(t, "a")
	off, err := k.sq.Store.KV().ResponseCacheEnabled(context.Background(), id)
	if err != nil || off {
		t.Fatalf("a new key is on: %v %v", off, err)
	}
	rec := k.call(t, http.MethodPut, "/api/keys/"+id, `{"responseCache":true}`, keysLocalPeer)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"responseCache":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if on, _ := k.sq.Store.KV().ResponseCacheEnabled(context.Background(), id); !on {
		t.Fatal("the switch did not reach the store")
	}
	rec = k.call(t, http.MethodPut, "/api/keys/"+id, `{"responseCache":false}`, keysLocalPeer)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"responseCache":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if row, found, _ := k.sq.Store.KV().Get(context.Background(), repository.ScopeResponseCache, id); found {
		t.Fatalf("the row survived: %q", row)
	}
}

func TestABadBudgetLeavesTheRestOfTheUpdateUnapplied(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "before")
	body := `{"name":"after","isActive":false,"access":{"restricted":true,"allow":["openai/gpt-4o"]},"quota":{"requests":{"week":1}}}`
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, body, keysLocalPeer); rec.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), id)
	if row.Name != "before" || !row.IsActive || row.AccessRestricted {
		t.Fatalf("a refused update changed the key: %+v", row)
	}
}

func TestTheListShowsEachKeysCacheSwitch(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	cacheOnGlobally(t, rig)
	on, _ := rig.create(t, "on")
	off, _ := rig.create(t, "off")
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+on, `{"responseCache":true}`, keysLocalPeer); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	rec := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	var got struct {
		Keys []struct {
			ID            string `json:"id"`
			ResponseCache bool   `json:"responseCache"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, k := range got.Keys {
		seen[k.ID] = k.ResponseCache
	}
	if !seen[on] || seen[off] || len(seen) != 2 {
		t.Fatalf("%v", seen)
	}
}

func seedUser(t *testing.T, rig *keysRig, id, name string) {
	t.Helper()
	if err := rig.users.Put(t.Context(), auth.User{ID: id, Username: name, Hash: "hash-" + id}); err != nil {
		t.Fatal(err)
	}
}

func TestAnAdminAssignsAKeyToAUser(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	seedUser(t, rig, "u1", "Dimas")
	id, _ := rig.create(t, "laptop")

	rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"owner":"u1"}`, keysLocalPeer)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"owner":"u1"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if !strings.Contains(list.Body.String(), `"owner":"u1"`) {
		t.Fatalf("the list hides the owner: %s", list.Body.String())
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"owner":"nobody"}`, keysLocalPeer); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown owner answered %d", rec.Code)
	}

	// Deleting the user clears the assignment; the key stays.
	if rec := rig.call(t, http.MethodDelete, "/api/users/u1", "", keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("delete user: %d %s", rec.Code, rec.Body.String())
	}
	if _, found, _ := rig.sq.APIKeys().GetByID(t.Context(), id); !found {
		t.Fatal("deleting a user deleted their key")
	}
	if list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer); strings.Contains(list.Body.String(), `"owner"`) {
		t.Fatalf("the assignment survived its user: %s", list.Body.String())
	}
}

func TestAStandardUserSeesAndPausesOnlyTheirOwnKeys(t *testing.T) {
	rig := newKeysRig(t, signedSession{role: auth.RoleUser, uid: "u1"})
	seedUser(t, rig, "u1", "Dimas")
	mine, err := rig.sq.APIKeys().Create(t.Context(), "mine", "", "sk-live-aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	other, err := rig.sq.APIKeys().Create(t.Context(), "other", "", "sk-live-bbbbbbbbbbbbbbbb")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.users.SetOwner(t.Context(), mine.ID, "u1"); err != nil {
		t.Fatal(err)
	}

	list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if list.Code != http.StatusOK {
		t.Fatalf("%d %s", list.Code, list.Body.String())
	}
	if strings.Contains(list.Body.String(), other.ID) || !strings.Contains(list.Body.String(), mine.ID) {
		t.Fatalf("the list is not scoped to the user's keys: %s", list.Body.String())
	}
	if rec := rig.call(t, http.MethodGet, "/api/keys/"+other.ID, "", keysLocalPeer); rec.Code != http.StatusNotFound {
		t.Fatalf("another user's key answered %d", rec.Code)
	}
	if rec := rig.call(t, http.MethodPost, "/api/keys/"+other.ID+"/reveal", "", keysLocalPeer); rec.Code != http.StatusNotFound {
		t.Fatalf("revealing another user's key answered %d", rec.Code)
	}
	if rec := rig.call(t, http.MethodPost, "/api/keys/"+mine.ID+"/reveal", "", keysLocalPeer); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "sk-live-aaaaaaaaaaaaaaaa") {
		t.Fatalf("revealing their own key: %d %s", rec.Code, rec.Body.String())
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+other.ID, `{"name":"taken"}`, keysLocalPeer); rec.Code != http.StatusNotFound {
		t.Fatalf("renaming another user's key answered %d", rec.Code)
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+mine.ID, `{"name":"renamed"}`, keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("renaming their own key answered %d: %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{`{"isActive":false}`, `{"quota":{"tokens":{"day":10}}}`, `{"access":{"restricted":true,"allow":[]}}`, `{"responseCache":true}`, `{"owner":"u1"}`, `{"name":"again","isActive":false}`} {
		if rec := rig.call(t, http.MethodPut, "/api/keys/"+mine.ID, body, keysLocalPeer); rec.Code != http.StatusForbidden {
			t.Fatalf("a user sent %s and got %d", body, rec.Code)
		}
	}
	if row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), mine.ID); !row.IsActive || row.Name != "renamed" {
		t.Fatalf("a refused field reached the row: %+v", row)
	}
	if rec := rig.call(t, http.MethodPost, "/api/keys", `{"name":"new"}`, keysLocalPeer); rec.Code != http.StatusForbidden {
		t.Fatalf("a user created a key: %d", rec.Code)
	}
	if rec := rig.call(t, http.MethodGet, "/api/users", "", keysLocalPeer); rec.Code != http.StatusForbidden {
		t.Fatalf("a user listed the accounts: %d", rec.Code)
	}
}

func TestAKeyWithABudgetShowsWhatItSpent(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	rig.keys.Budget = &quota.Quota{Usage: func(context.Context, string, time.Time) (analytics.Totals, error) {
		return analytics.Totals{Requests: 2, Tokens: 40, Cost: 0.25}, nil
	}}
	id, _ := rig.create(t, "metered")
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"quota":{"tokens":{"day":100}}}`, keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if list.Code != http.StatusOK {
		t.Fatalf("%d %s", list.Code, list.Body.String())
	}
	want := `"spend":{"day":{"requests":2,"tokens":40,"cost":0.25},"month":{"requests":2,"tokens":40,"cost":0.25},"total":{"requests":2,"tokens":40,"cost":0.25}}`
	if !strings.Contains(list.Body.String(), want) {
		t.Fatalf("the meter is missing: %s", list.Body.String())
	}

	rig.keys.Budget = &quota.Quota{Usage: func(context.Context, string, time.Time) (analytics.Totals, error) {
		return analytics.Totals{}, errors.New("down")
	}}
	list = rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), "spend") {
		t.Fatalf("a failed read broke the list: %d %s", list.Code, list.Body.String())
	}
}

func TestAKeyWithoutABudgetHasNoMeter(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	rig.keys.Budget = &quota.Quota{Usage: func(context.Context, string, time.Time) (analytics.Totals, error) {
		t.Fatal("a key with no budget asked the usage store")
		return analytics.Totals{}, nil
	}}
	rig.create(t, "plain")
	list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if strings.Contains(list.Body.String(), "spend") {
		t.Fatalf("a key with no budget carries a meter: %s", list.Body.String())
	}
}

func TestAUserWithNoKeysReadsAnEmptyList(t *testing.T) {
	rig := newKeysRig(t, signedSession{role: auth.RoleUser, uid: "u9"})
	seedUser(t, rig, "u9", "Nobody")
	if _, err := rig.sq.APIKeys().Create(t.Context(), "admin key", "", "sk-live-cccccccccccccccc"); err != nil {
		t.Fatal(err)
	}
	list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), "admin key") {
		t.Fatalf("%d %s", list.Code, list.Body.String())
	}
}

func TestCreatingAUserChecksTheNameAndPassword(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	rec := rig.call(t, http.MethodPost, "/api/users", `{"name":"Dimas","password":"user-pass-1"}`, keysLocalPeer)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec := rig.call(t, http.MethodPost, "/api/users", `{"name":"dimas","password":"user-pass-1"}`, keysLocalPeer); rec.Code != http.StatusConflict {
		t.Fatalf("a duplicate name answered %d", rec.Code)
	}
	if rec := rig.call(t, http.MethodPost, "/api/users", `{"name":"Other"}`, keysLocalPeer); rec.Code != http.StatusBadRequest {
		t.Fatalf("a user without a password answered %d", rec.Code)
	}
	list := rig.call(t, http.MethodGet, "/api/users", "", keysLocalPeer)
	if strings.Contains(list.Body.String(), "hash") {
		t.Fatalf("the user list carries a hash: %s", list.Body.String())
	}
}

// A full name is stored and shown apart from the username, and a provisioned
// account can have the last provider name re-applied.
func TestAFullNameAndTheProviderSyncOnAUser(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	rec := rig.call(t, http.MethodPost, "/api/users", `{"name":"dimas","fullName":"Dimas Restu","password":"user-pass-1"}`, keysLocalPeer)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"fullName":"Dimas Restu"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	list := rig.call(t, http.MethodGet, "/api/users", "", keysLocalPeer)
	if !strings.Contains(list.Body.String(), `"fullName":"Dimas Restu"`) {
		t.Fatalf("the list lost the full name: %s", list.Body.String())
	}
	if strings.Contains(list.Body.String(), "ssoName") {
		t.Fatalf("the list exposes the provider's stored copy: %s", list.Body.String())
	}
	users, err := rig.users.Read(t.Context())
	if err != nil || len(users) != 1 {
		t.Fatalf("%+v %v", users, err)
	}
	id := users[0].ID
	if rec := rig.call(t, http.MethodPut, "/api/users/"+id, `{"fullName":"Dimas R."}`, keysLocalPeer); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"fullName":"Dimas R."`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}

	// A provisioned row with a stored SSO name can restore it.
	if err := rig.users.Put(t.Context(), auth.User{
		ID: "u2", Username: "sso", Hash: "h", Provisioned: true, FullName: "Edited", SSOName: "From Provider",
	}); err != nil {
		t.Fatal(err)
	}
	if rec := rig.call(t, http.MethodPost, "/api/users/u2/sso-sync", "", keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if u, ok := rig.users.Get(t.Context(), "u2"); !ok || u.FullName != "From Provider" {
		t.Fatalf("%+v %v", u, ok)
	}
	if rec := rig.call(t, http.MethodPost, "/api/users/"+id+"/sso-sync", "", keysLocalPeer); rec.Code != http.StatusConflict {
		t.Fatalf("a user with no provider name answered %d", rec.Code)
	}
	if rec := rig.call(t, http.MethodPost, "/api/users/nope/sso-sync", "", keysLocalPeer); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown user answered %d", rec.Code)
	}
}

// An account single sign-on provisioned is marked, so the page can say why no
// password is known.
func TestTheUserListMarksAProvisionedAccount(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	if err := rig.users.Put(t.Context(), auth.User{ID: "u2", Username: "ops", Hash: "h", Provisioned: true}); err != nil {
		t.Fatal(err)
	}
	list := rig.call(t, http.MethodGet, "/api/users", "", keysLocalPeer)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"provisioned":true`) {
		t.Fatalf("%d %s", list.Code, list.Body.String())
	}
}

func TestAFailedOwnerReadNeverUnassignsAKeyOnRename(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	seedUser(t, rig, "u1", "Dimas")
	id, _ := rig.create(t, "laptop")
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"owner":"u1"}`, keysLocalPeer); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if err := rig.sq.SQ.DB.Statement(`DROP TABLE "userKeys"`); err != nil {
		t.Fatal(err)
	}
	rec := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer)
	if rec.Code != http.StatusInternalServerError && rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a list with unreadable owners answered %d: it would show every key as unassigned", rec.Code)
	}
}

func TestAnUnknownOwnerOnUpdateChangesNothingElse(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "laptop")
	rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"name":"renamed","owner":"nobody"}`, keysLocalPeer)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), id)
	if row.Name != "laptop" {
		t.Fatalf("the rename was stored (%q) though the owner was refused", row.Name)
	}
}

func TestAKeyWhoseOwnerCannotBeSetIsNotLeftBehind(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	if err := rig.sq.SQ.DB.Statement(`DROP TABLE "userKeys"`); err != nil {
		t.Fatal(err)
	}
	seedUser(t, rig, "u1", "Dimas")
	rec := rig.call(t, http.MethodPost, "/api/keys", `{"name":"orphan","owner":"u1"}`, keysLocalPeer)
	if rec.Code == http.StatusCreated {
		t.Fatalf("a key was created with an owner that could not be stored: %s", rec.Body.String())
	}
	rows, _ := rig.sq.APIKeys().List(t.Context())
	if len(rows) != 0 {
		t.Fatalf("%d key(s) left behind", len(rows))
	}
}

func TestTheUserListFailsWhenTheAssignmentsCannotBeRead(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	seedUser(t, rig, "u1", "Dimas")
	if err := rig.sq.SQ.DB.Statement(`DROP TABLE "users"`); err != nil {
		t.Fatal(err)
	}
	rig.users.Changed()
	rec := rig.call(t, http.MethodGet, "/api/users", "", keysLocalPeer)
	if rec.Code == http.StatusOK {
		t.Fatalf("an unreadable user table answered 200: %s", rec.Body.String())
	}
}

// asUser stands in for the guard: it records a standard user's session and lets
// the handler run, so the handler's own ownership check is what answers.
type asUser struct{ uid string }

func (m asUser) Handle(c *gin.Context) {
	server.WithSession(c, auth.Session{Role: auth.RoleUser, UserID: m.uid})
	c.Next()
}

func TestOnlyTheAdminDeletesAKeyEvenWithoutTheGuard(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	seedUser(t, rig, "u1", "Dimas")
	mine, err := rig.sq.APIKeys().Create(t.Context(), "mine", "", "sk-live-aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	other, err := rig.sq.APIKeys().Create(t.Context(), "other", "", "sk-live-bbbbbbbbbbbbbbbb")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.users.SetOwner(t.Context(), mine.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	r := tests.NewEngine(t)
	tests.Use(r, asUser{uid: "u1"})
	r.DELETE("/api/keys/:id", rig.keys.Delete)

	for _, id := range []string{other.ID, mine.ID} {
		req := httptest.NewRequest(http.MethodDelete, "/api/keys/"+id, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("a standard user's delete of %s answered %d", id, rec.Code)
		}
		if _, found, _ := rig.sq.APIKeys().GetByID(t.Context(), id); !found {
			t.Fatalf("a standard user deleted key %s", id)
		}
	}
}

func cacheOnGlobally(t *testing.T, k *keysRig) {
	t.Helper()
	if err := k.sq.Store.Settings().Patch(context.Background(), map[string]string{"responseCache": `{"enabled":true}`}); err != nil {
		t.Fatal(err)
	}
}

func TestAKeyCannotTurnItsCacheOnWhileTheCacheIsOff(t *testing.T) {
	k := newKeysRig(t, signedSession{})
	id, _ := k.create(t, "a")
	rec := k.call(t, http.MethodPut, "/api/keys/"+id, `{"responseCache":true}`, keysLocalPeer)
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if on, _ := k.sq.Store.KV().ResponseCacheEnabled(context.Background(), id); on {
		t.Fatal("a refused switch reached the store")
	}
	cacheOnGlobally(t, k)
	if rec := k.call(t, http.MethodPut, "/api/keys/"+id, `{"responseCache":true}`, keysLocalPeer); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if err := k.sq.Store.Settings().Patch(context.Background(), map[string]string{"responseCache": `{"enabled":false}`}); err != nil {
		t.Fatal(err)
	}
	if rec := k.call(t, http.MethodPut, "/api/keys/"+id, `{"responseCache":false}`, keysLocalPeer); rec.Code != 200 {
		t.Fatalf("turning a key's cache off was refused: %d %s", rec.Code, rec.Body.String())
	}
}

// The rules read a copy of the body with its raw JSON fields cleared: the
// framework would turn every byte of a raw field into a boxed value.
func TestAKeyUpdateWithABigRawFieldDoesNotMultiplyItsMemory(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "big")
	pad := strings.Repeat("a", 900<<10)
	body := `{"access":{"restricted":true,"allow":["` + pad + `"]}}`
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	rec := rig.call(t, http.MethodPut, "/api/keys/"+id, body, keysLocalPeer)
	runtime.ReadMemStats(&after)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Access.allow") {
		t.Fatalf("the rules should pass and the handler refuse the entry: %d %.120s", rec.Code, rec.Body.String())
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > uint64(len(body))*64 {
		t.Fatalf("a %d-byte body allocated %d bytes", len(body), used)
	}
}

func rateOfKey(t *testing.T, rig *keysRig, id string) map[string]int64 {
	t.Helper()
	rec := rig.call(t, http.MethodGet, "/api/keys/"+id, "", keysLocalPeer)
	var got struct {
		Key struct {
			Rate map[string]int64 `json:"rate"`
		} `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.Key.Rate
}

func TestAnAdminSetsReadsAndClearsAKeysRateLimits(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "laptop")
	if got := rateOfKey(t, rig, id); got != nil {
		t.Fatalf("a new key has limits: %v", got)
	}
	body := `{"rate":{"rpmLimit":60,"tpmLimit":90000,"concurrencyLimit":2,"queueTimeoutMs":5000}}`
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, body, keysLocalPeer); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	got := rateOfKey(t, rig, id)
	if got["rpmLimit"] != 60 || got["tpmLimit"] != 90000 || got["concurrencyLimit"] != 2 || got["queueTimeoutMs"] != 5000 {
		t.Fatalf("%v", got)
	}
	if rec := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer); !strings.Contains(rec.Body.String(), `"rpmLimit":60`) {
		t.Fatalf("the list lacks the limits: %s", rec.Body.String())
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, `{"rate":{}}`, keysLocalPeer); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	if got := rateOfKey(t, rig, id); got != nil {
		t.Fatalf("an empty rate did not clear: %v", got)
	}
}

func TestABadRateIsRefusedWholeAndLeavesTheKeyAlone(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "laptop")
	for _, body := range []string{
		`{"rate":{"rpmLimit":-1}}`, `{"rate":{"rpmLimit":1.5}}`, `{"rate":{"rpmLimit":"60"}}`,
		`{"rate":{"queueTimeoutMs":300001}}`, `{"rate":{"concurrencyLimit":10001}}`,
		`{"rate":{"burst":5}}`, `{"rate":[1]}`, `{"name":"renamed","rate":{"tpmLimit":-5}}`,
	} {
		if rec := rig.call(t, http.MethodPut, "/api/keys/"+id, body, keysLocalPeer); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	if got := rateOfKey(t, rig, id); got != nil {
		t.Fatalf("a refused rate was stored: %v", got)
	}
	if rec := rig.call(t, http.MethodGet, "/api/keys/"+id, "", keysLocalPeer); strings.Contains(rec.Body.String(), "renamed") {
		t.Fatal("a refused update renamed the key")
	}
}

func TestADeletedKeyTakesItsRateLimitsWithIt(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "laptop")
	rig.call(t, http.MethodPut, "/api/keys/"+id, `{"rate":{"rpmLimit":5}}`, keysLocalPeer)
	if rec := rig.call(t, http.MethodDelete, "/api/keys/"+id, "", keysLocalPeer); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	all, err := rig.keys.Rates.All(t.Context())
	if err != nil || len(all) != 0 {
		t.Fatalf("%v %v", all, err)
	}
}

func TestAStandardUserCannotSetRateLimits(t *testing.T) {
	rig := newKeysRig(t, signedSession{role: auth.RoleUser, uid: "u1"})
	seedUser(t, rig, "u1", "Dimas")
	mine, err := rig.sq.APIKeys().Create(t.Context(), "mine", "", "sk-live-aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.users.SetOwner(t.Context(), mine.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"rate":{"rpmLimit":1}}`, `{"name":"x","rate":{"rpmLimit":1}}`} {
		if rec := rig.call(t, http.MethodPut, "/api/keys/"+mine.ID, body, keysLocalPeer); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if all, _ := rig.keys.Rates.All(t.Context()); len(all) != 0 {
		t.Fatalf("a standard user stored limits: %v", all)
	}
}

func TestAnUnreadableRateTableIsAStorageFaultNotAnEmptyOne(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "laptop")
	rig.call(t, http.MethodPut, "/api/keys/"+id, `{"rate":{"rpmLimit":5}}`, keysLocalPeer)
	rig.keys.Rates = quota.NewRates(func() *repository.Store { return nil }, nil)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/keys", ""},
		{http.MethodGet, "/api/keys/" + id, ""},
		{http.MethodPut, "/api/keys/" + id, `{"name":"renamed"}`},
	} {
		if rec := rig.call(t, c.method, c.path, c.body, keysLocalPeer); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: %d %s, want a storage fault so the page never shows the limits as empty", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
}

func inDays(n int) string {
	return time.Now().Add(time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
}

func TestAKeyCreatedWithAnExpiryStoresAndShowsIt(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	rec := rig.call(t, http.MethodPost, "/api/keys", `{"name":"temp","expiresAt":"`+inDays(7)+`"}`, keysLocalPeer)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var made struct{ ID, Key string }
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), made.ID)
	if row.ExpiresAt == "" || row.Expired(time.Now()) {
		t.Fatalf("stored expiry %q", row.ExpiresAt)
	}
	if !rig.live(t, made.Key) {
		t.Fatal("a key before its expiry is not accepted")
	}
	if list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer); !strings.Contains(list.Body.String(), `"expiresAt":"`) || strings.Contains(list.Body.String(), `"expired"`) {
		t.Fatalf("list: %s", list.Body.String())
	}
}

func TestAKeyCreatedWithoutAnExpiryNeverExpires(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, _ := rig.create(t, "forever")
	if row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), id); row.ExpiresAt != "" {
		t.Fatalf("expiry %q", row.ExpiresAt)
	}
}

func TestABadExpiryIsRefusedAndNoKeyIsCreated(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	for _, at := range []string{"yesterday", inDays(-1), inDays(400)} {
		if rec := rig.call(t, http.MethodPost, "/api/keys", `{"name":"x","expiresAt":"`+at+`"}`, keysLocalPeer); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", at, rec.Code, rec.Body.String())
		}
	}
	if rows, _ := rig.sq.APIKeys().List(t.Context()); len(rows) != 0 {
		t.Fatalf("a refused create left %d keys", len(rows))
	}
}

func TestAnAdminSetsChangesAndClearsAKeysExpiry(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, key := rig.create(t, "laptop")
	put := func(body string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPut, "/api/keys/"+id, body, keysLocalPeer)
	}
	if rec := put(`{"expiresAt":"` + inDays(30) + `"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"expiresAt":"`) {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	if rec := put(`{"name":"renamed"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"expiresAt":"`) {
		t.Fatalf("a rename dropped the expiry: %d %s", rec.Code, rec.Body.String())
	}
	if rec := put(`{"expiresAt":null}`); rec.Code != 200 || strings.Contains(rec.Body.String(), `"expiresAt"`) {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	if !rig.live(t, key) {
		t.Fatal("a key with no expiry is refused")
	}
	for _, body := range []string{`{"expiresAt":"soon"}`, `{"expiresAt":5}`, `{"expiresAt":"` + inDays(-2) + `"}`} {
		if rec := put(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
}

func TestAKeyPastItsExpiryIsRefusedAndListedAsExpired(t *testing.T) {
	rig := newKeysRig(t, signedSession{})
	id, key := rig.create(t, "old")
	past := dialect.FormatTimestamp(time.Now().Add(-time.Hour))
	if _, err := rig.sq.APIKeys().Update(t.Context(), id, repository.APIKeyPatch{ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	rig.resolver.Changed()
	if rig.live(t, key) {
		t.Fatal("an expired key is accepted")
	}
	if list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer); !strings.Contains(list.Body.String(), `"expired":true`) {
		t.Fatalf("list: %s", list.Body.String())
	}
}

func TestAStandardUserSeesAnExpiryButCannotChangeIt(t *testing.T) {
	rig := newKeysRig(t, signedSession{role: auth.RoleUser, uid: "u1"})
	seedUser(t, rig, "u1", "Dimas")
	mine, _ := rig.sq.APIKeys().Create(t.Context(), "mine", "", "[REDACTED:OPENAI_KEY]")
	_ = rig.users.SetOwner(t.Context(), mine.ID, "u1")
	at := dialect.FormatTimestamp(time.Now().Add(72 * time.Hour))
	if _, err := rig.sq.APIKeys().Update(t.Context(), mine.ID, repository.APIKeyPatch{ExpiresAt: &at}); err != nil {
		t.Fatal(err)
	}
	if list := rig.call(t, http.MethodGet, "/api/keys", "", keysLocalPeer); !strings.Contains(list.Body.String(), `"expiresAt":"`+at+`"`) {
		t.Fatalf("the user cannot see the expiry: %s", list.Body.String())
	}
	for _, body := range []string{`{"expiresAt":null}`, `{"expiresAt":""}`, `{"name":"x","expiresAt":"` + inDays(3) + `"}`} {
		if rec := rig.call(t, http.MethodPut, "/api/keys/"+mine.ID, body, keysLocalPeer); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	if row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), mine.ID); row.ExpiresAt != at || row.Name != "mine" {
		t.Fatalf("a refused update changed the key: %+v", row)
	}
	if rec := rig.call(t, http.MethodPut, "/api/keys/"+mine.ID, `{"name":"renamed"}`, keysLocalPeer); rec.Code != 200 {
		t.Fatalf("a rename: %d", rec.Code)
	}
	if row, _, _ := rig.sq.APIKeys().GetByID(t.Context(), mine.ID); row.ExpiresAt != at {
		t.Fatalf("a rename changed the expiry: %q", row.ExpiresAt)
	}
}
