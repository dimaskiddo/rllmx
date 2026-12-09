package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/server/middleware"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

// authRig is the stack the server installs, over a real store and the real
// auth routes.
type authRig struct {
	route *gin.Engine
	guard *server.Guard
	sq    *store.Store
	auth  *auth.Authenticator
	ctl   *Auth
}

var rigSecret = []byte("0123456789abcdef0123456789abcdef")

func newAuthRig(t *testing.T) *authRig {
	t.Helper()
	sq := store.Migrated(t)
	db := func() *repository.Store { return sq.Store }
	codec := auth.NewKeys(db, nil, identity.NewKeys(""))
	a := auth.NewAuthenticator(auth.NewStore(db), codec, bcryptOnly{}, "", func() []byte { return rigSecret }, true, false)
	a.Users = auth.NewUsers(auth.NewUserRepo(db, 0))
	trust := server.NewTrust(nil)

	r := tests.NewEngine(t)
	g := server.NewGuard(a, true)
	tests.Use(r,
		middleware.RequestID(), middleware.SecurityHeaders(trust, ""),
		middleware.SameOrigin(nil), middleware.Guard(g),
	)
	c, err := NewAuth(a, trust)
	if err != nil {
		t.Fatal(err)
	}
	g.Handle(r, server.ClassPublic, http.MethodPost, "/api/auth/login", c.Login)
	g.Handle(r, server.ClassPublic, http.MethodPost, "/api/auth/logout", c.Logout)
	g.Handle(r, server.ClassPublic, http.MethodGet, "/api/auth/status", c.Status)
	g.Handle(r, server.ClassPublic, http.MethodGet, "/api/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.Handle(r, server.ClassPublic, http.MethodGet, "/api/settings/require-login", c.RequireLogin)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPost, "/api/auth/change-password", c.ChangePassword)
	return &authRig{route: r, guard: g, sq: sq, auth: a, ctl: c}
}

// bcryptOnly is the password hasher shape without an application, so the route
// tests never spend a real bcrypt round.
type bcryptOnly struct{}

func (bcryptOnly) Make(v string) (string, error) { return "hashed:" + v, nil }
func (bcryptOnly) Check(v, h string) bool        { return h == "hashed:"+v }
func (bcryptOnly) NeedsRehash(string) bool       { return false }

// countingHash counts password checks, so a test sees a guess cost the same
// work whether or not the name exists.
type countingHash struct {
	bcryptOnly
	checks *atomic.Int32
}

func (c countingHash) Check(v, h string) bool {
	c.checks.Add(1)
	return c.bcryptOnly.Check(v, h)
}

const (
	localPeer  = "127.0.0.1:5000"
	localHost  = "localhost:20128"
	remotePeer = "203.0.113.9:5000"
	remoteHost = "gw.example.com"
)

func (r *authRig) call(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	return r.callAs(method, path, body, hdr, localPeer, localHost)
}

func (r *authRig) callAs(method, path, body string, hdr map[string]string, peer, host string) *httptest.ResponseRecorder {
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	var req *http.Request
	if rdr != nil {
		req = httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.RemoteAddr, req.Host = peer, host
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.route.ServeHTTP(rec, req)
	return rec
}

func cookieHeader(rec *httptest.ResponseRecorder) map[string]string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			return map[string]string{"Cookie": auth.CookieName + "=" + c.Value}
		}
	}
	return nil
}

func TestTheAuthRoutesAreClassified(t *testing.T) {
	r := newAuthRig(t)
	for _, tc := range []struct {
		method, path string
		want         server.Class
	}{
		{"POST", "/api/auth/login", server.ClassPublic},
		{"POST", "/api/auth/logout", server.ClassPublic},
		{"GET", "/api/auth/status", server.ClassPublic},
		{"GET", "/api/settings/require-login", server.ClassPublic},
		{"POST", "/api/auth/change-password", server.ClassAlwaysProtected},
	} {
		class, ok := r.guard.RouteClass(tc.method, tc.path)
		if !ok {
			t.Errorf("%s %s is not in the guard table", tc.method, tc.path)
			continue
		}
		if class != tc.want {
			t.Errorf("%s %s is class %d, want %d", tc.method, tc.path, class, tc.want)
		}
	}
}

func TestLoginAcceptsTheInitialPasswordLocally(t *testing.T) {
	r := newAuthRig(t)
	rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.CookieName || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != "/" {
		t.Fatalf("cookies %+v", cookies)
	}
}

func TestTheAdminNameIsRequiredAndAnswersEitherCase(t *testing.T) {
	r := newAuthRig(t)
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"password":"123456"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("no username answered %d, want 400", rec.Code)
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":" Admin ","password":"123456"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("the admin name in another case answered %d", rec.Code)
	}
}

func TestTheConfiguredAdminNameIsTheOneThatSignsIn(t *testing.T) {
	r := newAuthRig(t)
	r.auth.AdminName = "Operator"
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the built-in name still signed in: %d", rec.Code)
	}
	rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"Operator","password":"123456"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("the configured name answered %d", rec.Code)
	}
	status := r.call(http.MethodGet, "/api/auth/status", "", cookieHeader(rec))
	if !strings.Contains(status.Body.String(), `"user":"Operator"`) {
		t.Fatalf("status %q does not name the admin", status.Body.String())
	}
}

func TestARemoteLoginOnAPublicDefaultGetsNoSession(t *testing.T) {
	r := newAuthRig(t)
	rec := r.callAs(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil, remotePeer, remoteHost)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"mustChangePassword":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if hdr := cookieHeader(rec); hdr != nil {
		t.Fatal("a session cookie was issued for a remote default-password login")
	}
}

func TestFiveWrongPasswordsLockTheAddressAndACorrectOneWaitsToo(t *testing.T) {
	r := newAuthRig(t)
	for i := 1; i < auth.FreeAttempts; i++ {
		if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, rec.Code)
		}
	}
	rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("the fifth wrong password: %d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a correct password got through a lock: %d", rec.Code)
	}
}

func TestASuccessClearsTheFailureCount(t *testing.T) {
	r := newAuthRig(t)
	for range auth.FreeAttempts - 1 {
		r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil)
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("a correct password before the lock: %d", rec.Code)
	}
	for i := 1; i < auth.FreeAttempts; i++ {
		if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d after a success = %d: the history was not cleared", i, rec.Code)
		}
	}
}

func TestTheSessionWorksAndLogoutEverywhereEndsIt(t *testing.T) {
	r := newAuthRig(t)
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	if hdr == nil {
		t.Fatal("no session cookie")
	}

	if rec := r.call(http.MethodGet, "/api/auth/status", "", hdr); !strings.Contains(rec.Body.String(), `"authenticated":true`) {
		t.Fatalf("status %q", rec.Body.String())
	}
	if rec := r.call(http.MethodPost, "/api/auth/logout", `{"everywhere":true}`, hdr); rec.Code != http.StatusOK {
		t.Fatalf("logout %d", rec.Code)
	}
	if rec := r.call(http.MethodGet, "/api/auth/status", "", hdr); !strings.Contains(rec.Body.String(), `"authenticated":false`) {
		t.Fatalf("the session survived logout everywhere: %q", rec.Body.String())
	}
}

func TestLogoutWithoutAFlagLeavesOtherSessionsAlone(t *testing.T) {
	r := newAuthRig(t)
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	other := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	r.call(http.MethodPost, "/api/auth/logout", `{}`, hdr)
	if rec := r.call(http.MethodGet, "/api/auth/status", "", other); !strings.Contains(rec.Body.String(), `"authenticated":true`) {
		t.Fatal("a plain logout ended another session")
	}
}

func TestChangingThePasswordEndsEverySession(t *testing.T) {
	r := newAuthRig(t)
	old := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	if rec := r.call(http.MethodPost, "/api/auth/change-password",
		`{"currentPassword":"123456","newPassword":"a-much-better-passphrase"}`, old); rec.Code != http.StatusOK {
		t.Fatalf("change %d %s", rec.Code, rec.Body.String())
	}
	if rec := r.call(http.MethodGet, "/api/auth/status", "", old); !strings.Contains(rec.Body.String(), `"authenticated":false`) {
		t.Fatalf("the old session survives a password change: %q", rec.Body.String())
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"a-much-better-passphrase"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("the new password was refused: %d", rec.Code)
	}
}

func TestChangingThePasswordJudgesTheNewOne(t *testing.T) {
	r := newAuthRig(t)
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	for _, bad := range []string{"123456", "change-me", "short"} {
		rec := r.call(http.MethodPost, "/api/auth/change-password",
			`{"currentPassword":"123456","newPassword":"`+bad+`"}`, hdr)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q accepted: %d", bad, rec.Code)
		}
	}
}

func TestChangingThePasswordNeedsTheCurrentOne(t *testing.T) {
	r := newAuthRig(t)
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	rec := r.call(http.MethodPost, "/api/auth/change-password",
		`{"currentPassword":"wrong","newPassword":"a-much-better-passphrase"}`, hdr)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("%d", rec.Code)
	}
}

func TestStatusHidesThePasswordFactsFromAnAnonymousRemoteCaller(t *testing.T) {
	r := newAuthRig(t)
	remote := r.callAs(http.MethodGet, "/api/auth/status", "", nil, remotePeer, remoteHost)
	for _, leak := range []string{"hasPassword", "defaultPassword"} {
		if strings.Contains(remote.Body.String(), leak) {
			t.Errorf("%s is visible remotely: %q", leak, remote.Body.String())
		}
	}
	if local := r.call(http.MethodGet, "/api/auth/status", "", nil); !strings.Contains(local.Body.String(), "hasPassword") {
		t.Fatalf("a local caller cannot see the password facts: %q", local.Body.String())
	}
}

// The sign-in page draws its buttons before it has a session, so the status
// answer carries which single sign-on types are usable and their labels.
func TestStatusNamesTheSignInButtonsForAnAnonymousCaller(t *testing.T) {
	r := newAuthRig(t)
	rec := r.callAs(http.MethodGet, "/api/auth/status", "", nil, remotePeer, remoteHost)
	body := rec.Body.String()
	for _, want := range []string{
		`"password":true`, `"oidc":false`, `"saml":false`,
		`"oidcLoginLabel":"Sign in with OIDC"`, `"samlLoginLabel":"Sign in with SAML SSO"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%s is missing from %s", want, body)
		}
	}
}

func TestRequireLoginAnswersTheFlagAlone(t *testing.T) {
	r := newAuthRig(t)
	rec := r.call(http.MethodGet, "/api/settings/require-login", "", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"requireLogin":true}` {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestACrossSitePasswordChangeIsRefusedBeforeTheRoute(t *testing.T) {
	r := newAuthRig(t)
	rec := r.call(http.MethodPost, "/api/auth/change-password",
		`{"currentPassword":"123456","newPassword":"a-much-better-passphrase"}`,
		map[string]string{"Sec-Fetch-Site": "cross-site"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("%d: the cross-site guard did not run before the route", rec.Code)
	}
}

func TestTheLoginRouteNeedsNoKeyAndLeaksNoPassword(t *testing.T) {
	r := newAuthRig(t)
	rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil)
	if strings.Contains(rec.Body.String(), "wrong") || strings.Contains(rec.Body.String(), "123456") {
		t.Fatalf("the answer repeats a password: %q", rec.Body.String())
	}
}

func addRigUser(t *testing.T, r *authRig, id, name string) {
	t.Helper()
	hash, err := r.auth.Pass.Hash("user-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.auth.Users.Put(context.Background(), auth.User{ID: id, Username: name, Hash: hash}); err != nil {
		t.Fatal(err)
	}
}

func TestAStandardUserSignsInWithTheirOwnPassword(t *testing.T) {
	r := newAuthRig(t)
	addRigUser(t, r, "u1", "Dimas")

	rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"user-pass-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	hdr := cookieHeader(rec)
	if hdr == nil {
		t.Fatal("no session cookie")
	}
	status := r.call(http.MethodGet, "/api/auth/status", "", hdr)
	for _, want := range []string{`"authenticated":true`, `"role":"user"`, `"user":"Dimas"`} {
		if !strings.Contains(status.Body.String(), want) {
			t.Errorf("status %q lacks %s", status.Body.String(), want)
		}
	}

	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"wrong"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong user password answered %d", rec.Code)
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"nobody","password":"user-pass-1"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unknown name answered %d", rec.Code)
	}
}

func TestAUserChangesTheirOwnPasswordAndOnlyTheirSessionsEnd(t *testing.T) {
	r := newAuthRig(t)
	addRigUser(t, r, "u1", "Dimas")
	old := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"user-pass-1"}`, nil))
	if old == nil {
		t.Fatal("no session cookie")
	}

	rec := r.call(http.MethodPost, "/api/auth/change-password",
		`{"currentPassword":"user-pass-1","newPassword":"user-pass-2"}`, old)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	fresh := cookieHeader(rec)
	if fresh == nil {
		t.Fatal("no replacement cookie")
	}
	if status := r.call(http.MethodGet, "/api/auth/status", "", old); strings.Contains(status.Body.String(), `"authenticated":true`) {
		t.Fatal("the old session survived the password change")
	}
	if status := r.call(http.MethodGet, "/api/auth/status", "", fresh); !strings.Contains(status.Body.String(), `"authenticated":true`) {
		t.Fatalf("the new session does not work: %s", status.Body.String())
	}
	// The admin password is untouched.
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("the admin login broke: %d", rec.Code)
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"user-pass-1"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the old user password still works: %d", rec.Code)
	}
}

func TestTheAdminStatusNamesTheAdminRole(t *testing.T) {
	r := newAuthRig(t)
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	status := r.call(http.MethodGet, "/api/auth/status", "", hdr)
	if !strings.Contains(status.Body.String(), `"role":"admin"`) {
		t.Fatalf("status %q", status.Body.String())
	}
}

func addProvisionedUser(t *testing.T, r *authRig) auth.User {
	t.Helper()
	hash, err := r.auth.Pass.Hash("a-random-secret-nobody-knows")
	if err != nil {
		t.Fatal(err)
	}
	u := auth.User{ID: "u1", Username: "ops@example.com", Email: "ops@example.com", Hash: hash, Provisioned: true}
	if err := r.auth.Users.Put(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestAProvisionedUserSetsTheFirstPasswordWithoutTheCurrentOne(t *testing.T) {
	r := newAuthRig(t)
	u := addProvisionedUser(t, r)
	cookie, ok := r.auth.IssueUser(context.Background(), u, auth.MethodPassword, false)
	if !ok {
		t.Fatal("no session")
	}
	hdr := map[string]string{"Cookie": auth.CookieName + "=" + cookie.Value}

	status := r.call(http.MethodGet, "/api/auth/status", "", hdr)
	if !strings.Contains(status.Body.String(), `"needsPassword":true`) {
		t.Fatalf("status %q", status.Body.String())
	}

	rec := r.call(http.MethodPost, "/api/auth/change-password", `{"newPassword":"a-new-password"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	fresh := cookieHeader(rec)
	if fresh == nil {
		t.Fatal("no replacement cookie")
	}
	if status := r.call(http.MethodGet, "/api/auth/status", "", fresh); strings.Contains(status.Body.String(), "needsPassword") {
		t.Fatalf("the flag survived the first password: %s", status.Body.String())
	}

	// A second change needs the password that was just set.
	if rec := r.call(http.MethodPost, "/api/auth/change-password", `{"newPassword":"another-password"}`, fresh); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a change without the current password answered %d", rec.Code)
	}
	if rec := r.call(http.MethodPost, "/api/auth/change-password",
		`{"currentPassword":"a-new-password","newPassword":"another-password"}`, fresh); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"ops@example.com","password":"another-password"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("the user cannot sign in with the password they set: %d", rec.Code)
	}
}

func TestAStandardUsersLogoutEverywhereLeavesTheAdminSignedIn(t *testing.T) {
	r := newAuthRig(t)
	admin := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	if admin == nil {
		t.Fatal("no admin cookie")
	}
	user := auth.User{ID: "u1", Username: "dimas", Hash: "hashed:secret"}
	if err := r.auth.Users.Put(t.Context(), user); err != nil {
		t.Fatal(err)
	}
	cookie, ok := r.auth.IssueUser(t.Context(), user, auth.MethodPassword, false)
	if !ok {
		t.Fatal("no user cookie")
	}
	theirs := map[string]string{"Cookie": auth.CookieName + "=" + cookie.Value}

	if rec := r.call(http.MethodPost, "/api/auth/logout", `{"everywhere":true}`, theirs); rec.Code != http.StatusOK {
		t.Fatalf("logout %d", rec.Code)
	}
	if rec := r.call(http.MethodGet, "/api/auth/status", "", admin); !strings.Contains(rec.Body.String(), `"authenticated":true`) {
		t.Fatalf("a standard user ended the admin's session: %q", rec.Body.String())
	}
}

func TestAnUnknownNameCostsTheSameWorkAsAWrongPassword(t *testing.T) {
	r := newAuthRig(t)
	var n atomic.Int32
	r.auth.Pass = auth.NewPasswords(countingHash{checks: &n}, "")
	addRigUser(t, r, "u1", "Dimas")

	r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"wrong"}`, nil)
	known := n.Load()
	n.Store(0)
	r.call(http.MethodPost, "/api/auth/login", `{"username":"nobody","password":"wrong"}`, nil)
	if n.Load() != known || known == 0 {
		t.Fatalf("an unknown name ran %d checks, a known one %d: response time tells which names exist", n.Load(), known)
	}
}

func TestAStandardUserSeesNoPasswordFacts(t *testing.T) {
	r := newAuthRig(t)
	addRigUser(t, r, "u1", "Dimas")
	rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"user-pass-1"}`, nil)
	body := r.call(http.MethodGet, "/api/auth/status", "", cookieHeader(rec)).Body.String()
	for _, leak := range []string{"hasPassword", "defaultPassword"} {
		if strings.Contains(body, leak) {
			t.Errorf("a standard user's status carries %s", leak)
		}
	}
}

// matchAny passes every check, the worst case for the decoy: whatever it is
// compared with, the answer is "match".
type matchAny struct{ bcryptOnly }

func (matchAny) Check(string, string) bool { return true }

func TestAnUnknownNameNeverSignsInEvenWhenTheCheckPasses(t *testing.T) {
	r := newAuthRig(t)
	r.auth.Pass = auth.NewPasswords(matchAny{}, "")
	rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"nobody","password":"anything"}`, nil)
	if rec.Code != http.StatusUnauthorized || cookieHeader(rec) != nil {
		t.Fatalf("%d, cookie %v", rec.Code, cookieHeader(rec))
	}
}

func TestASignedInUserStillReachesThePublicRoutes(t *testing.T) {
	r := newAuthRig(t)
	addRigUser(t, r, "u1", "Dimas")
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"user-pass-1"}`, nil))
	if rec := r.call(http.MethodGet, "/api/health", "", hdr); rec.Code != http.StatusOK {
		t.Fatalf("a signed-in standard user got %d from a public route", rec.Code)
	}
}

func TestSettingAPasswordKeepsTheSignInMethod(t *testing.T) {
	r := newAuthRig(t)
	r.auth.OIDCUsable = func(string, string, string) bool { return true }
	if err := r.sq.Settings().Patch(context.Background(), map[string]string{
		"authMode": `"both"`, "oidcIssuerUrl": `"https://idp.example"`, "oidcClientId": `"c"`, "oidcClientSecret": `"s"`,
	}); err != nil {
		t.Fatal(err)
	}
	r.auth.Store.Changed()
	u := addProvisionedUser(t, r)
	cookie, ok := r.auth.IssueUser(context.Background(), u, auth.MethodOIDC, false)
	if !ok {
		t.Fatal("no session")
	}
	hdr := map[string]string{"Cookie": auth.CookieName + "=" + cookie.Value}
	rec := r.call(http.MethodPost, "/api/auth/change-password", `{"newPassword":"a-new-password"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	claims, ok := auth.Verify(rigSecret, strings.TrimPrefix(cookieHeader(rec)["Cookie"], auth.CookieName+"="), time.Now())
	if !ok || claims.Method != auth.MethodOIDC {
		t.Fatalf("the re-issued session is %q, not the OIDC one it replaced", claims.Method)
	}
}

// Sign-in takes JSON and nothing else: a form body would let a query parameter
// supply a field, and would put the framework's other decoders on an
// unauthenticated route.
func TestLoginReadsJSONOnly(t *testing.T) {
	r := newAuthRig(t)
	for name, tc := range map[string]struct{ path, contentType, body string }{
		"form body":    {"/api/auth/login", "application/x-www-form-urlencoded", "username=admin&password=123456"},
		"query fields": {"/api/auth/login?username=admin&password=123456", "application/x-www-form-urlencoded", ""},
		"yaml body":    {"/api/auth/login", "application/x-yaml", "username: admin\npassword: \"123456\""},
		"xml body":     {"/api/auth/login", "application/xml", "<r><username>admin</username><password>123456</password></r>"},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		req.RemoteAddr, req.Host = localPeer, localHost
		rec := httptest.NewRecorder()
		r.route.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

// The reason reaches the person typing, without the package prefix.
func TestAPasswordRefusalReadsAsAnAnswerNotAnErrorChain(t *testing.T) {
	r := newAuthRig(t)
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	rec := r.call(http.MethodPost, "/api/auth/change-password",
		`{"currentPassword":"123456","newPassword":"short"}`, hdr)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "auth:") ||
		!strings.Contains(rec.Body.String(), "at least 8 bytes") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

type failingHash struct{ bcryptOnly }

func (failingHash) Make(string) (string, error) { return "", errors.New("no entropy") }

// The decoy is what makes an unknown name cost a hash. Starting without one
// would let the answer's timing tell a real user from a stranger.
func TestAHandlerWithoutADecoyHashDoesNotStart(t *testing.T) {
	a := auth.NewAuthenticator(nil, nil, failingHash{}, "", func() []byte { return nil }, true, false)
	if h, err := NewAuth(a, server.NewTrust(nil)); err == nil || h != nil {
		t.Fatalf("NewAuth = %v, %v", h, err)
	}
}

// storeAdminPassword gives the admin a stored hash, so a check runs through the
// hasher rather than against the install's initial password.
func storeAdminPassword(t *testing.T, r *authRig, password string) {
	t.Helper()
	hash, err := r.auth.Pass.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.auth.Store.DB().Settings().SetPasswordHash(context.Background(), hash); err != nil {
		t.Fatal(err)
	}
}

// A burst of wrong guesses is counted before any is compared, so only the free
// attempts reach the hash however many arrive at once.
func TestParallelWrongPasswordsReachTheHashOnlyAsOftenAsTheBudgetAllows(t *testing.T) {
	r := newAuthRig(t)
	var n atomic.Int32
	r.auth.Pass = auth.NewPasswords(countingHash{checks: &n}, "")
	storeAdminPassword(t, r, "a-real-admin-passphrase")

	const tries = 30
	var wg sync.WaitGroup
	var locked atomic.Int32
	for range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil)
			if rec.Code == http.StatusTooManyRequests {
				locked.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := n.Load(); got != auth.FreeAttempts {
		t.Fatalf("%d of %d parallel guesses were compared, want %d", got, tries, auth.FreeAttempts)
	}
	if got := locked.Load(); got < tries-auth.FreeAttempts+1 {
		t.Fatalf("%d of %d guesses were refused with 429", got, tries)
	}
}

func TestParallelPasswordChangesReachTheHashOnlyAsOftenAsTheBudgetAllows(t *testing.T) {
	r := newAuthRig(t)
	storeAdminPassword(t, r, "a-real-admin-passphrase")
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"a-real-admin-passphrase"}`, nil))
	if hdr == nil {
		t.Fatal("no session cookie")
	}
	var n atomic.Int32
	r.auth.Pass = auth.NewPasswords(countingHash{checks: &n}, "")

	var wg sync.WaitGroup
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.call(http.MethodPost, "/api/auth/change-password",
				`{"currentPassword":"wrong","newPassword":"a-much-better-passphrase"}`, hdr)
		}()
	}
	wg.Wait()
	if got := n.Load(); got != auth.FreeAttempts {
		t.Fatalf("%d of 30 parallel changes were compared, want %d", got, auth.FreeAttempts)
	}
}

// remoteFrom is a caller at the n-th address of a documentation range.
func remoteFrom(n int) string { return "203.0.113." + strconv.Itoa(n) + ":5000" }

func TestGuessesSpreadOverManyAddressesStillLockTheAccount(t *testing.T) {
	r := newAuthRig(t)
	addRigUser(t, r, "u1", "Dimas")
	try := func(peer, name string) int {
		rec := r.callAs(http.MethodPost, "/api/auth/login", `{"username":"`+name+`","password":"wrong"}`, nil, peer, remoteHost)
		return rec.Code
	}

	for i := range auth.AccountAttempts - 1 {
		name := "dimas"
		if i%2 == 1 {
			name = " DIMAS "
		}
		if code := try(remoteFrom(10+i/4), name); code != http.StatusUnauthorized {
			t.Fatalf("guess %d answered %d, want 401", i+1, code)
		}
	}
	if code := try(remoteFrom(40), "dimas"); code != http.StatusTooManyRequests {
		t.Fatalf("the guess that spent the budget answered %d, want 429", code)
	}
	if code := try(remoteFrom(41), "Dimas"); code != http.StatusTooManyRequests {
		t.Fatalf("a fresh address reached the locked account: %d", code)
	}
	right := r.callAs(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"user-pass-1"}`, nil, remoteFrom(42), remoteHost)
	if right.Code != http.StatusTooManyRequests {
		t.Fatalf("the right password got through the account lock: %d", right.Code)
	}
	if rec := r.call(http.MethodPost, "/api/auth/login", `{"username":"dimas","password":"user-pass-1"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("a caller on this machine was held by the account lock: %d", rec.Code)
	}
}

func TestAnUnknownNameIsLockedLikeAKnownOne(t *testing.T) {
	r := newAuthRig(t)
	for i := range auth.AccountAttempts {
		rec := r.callAs(http.MethodPost, "/api/auth/login", `{"username":"nobody","password":"wrong"}`, nil, remoteFrom(10+i/4), remoteHost)
		if want := http.StatusUnauthorized; i < auth.AccountAttempts-1 && rec.Code != want {
			t.Fatalf("guess %d answered %d, want %d", i+1, rec.Code, want)
		}
	}
	rec := r.callAs(http.MethodPost, "/api/auth/login", `{"username":"nobody","password":"wrong"}`, nil, remoteFrom(60), remoteHost)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("an unknown name was not locked: %d", rec.Code)
	}
}

func TestTheAdminNameLocksFromManyAddressesToo(t *testing.T) {
	r := newAuthRig(t)
	storeAdminPassword(t, r, "a-real-admin-passphrase")
	for i := range auth.AccountAttempts {
		r.callAs(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil, remoteFrom(10+i/4), remoteHost)
	}
	rec := r.callAs(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"a-real-admin-passphrase"}`, nil, remoteFrom(70), remoteHost)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the admin account was not locked: %d", rec.Code)
	}
}

func TestARefusedDefaultPasswordCountsAgainstNoOne(t *testing.T) {
	r := newAuthRig(t)
	for i := range 30 {
		rec := r.callAs(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil, remoteFrom(10), remoteHost)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("try %d answered %d: the refusal was counted", i+1, rec.Code)
		}
	}
}

func TestALogoutBodyThatIsNotJSONEndsNothing(t *testing.T) {
	r := newAuthRig(t)
	hdr := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))
	other := cookieHeader(r.call(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"123456"}`, nil))

	if rec := r.call(http.MethodPost, "/api/auth/logout", `everywhere=true`, hdr); rec.Code != http.StatusBadRequest {
		t.Fatalf("a body that is not JSON answered %d, want 400", rec.Code)
	}
	if rec := r.call(http.MethodGet, "/api/auth/status", "", other); !strings.Contains(rec.Body.String(), `"authenticated":true`) {
		t.Fatal("a refused logout still ended sessions")
	}
	rec := r.call(http.MethodPost, "/api/auth/logout", "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("a logout with no body answered %d, want 200", rec.Code)
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		cleared = cleared || (c.Name == auth.CookieName && c.MaxAge < 0)
	}
	if !cleared {
		t.Fatal("a logout with no body left the cookie")
	}
}
