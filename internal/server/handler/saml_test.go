package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/saml"
	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

// samlRig is the SAML stack over a real store and a signing identity provider.
type samlRig struct {
	route   http.Handler
	auth    *auth.Authenticator
	ctrl    *SAML
	sq      *store.Store
	idp     *samlTestIDP
	baseURL string
}

// newSAMLRig wires the three routes with a provider whose certificate and entry
// point are already in the settings row.
func newSAMLRig(t *testing.T) *samlRig {
	t.Helper()
	p := newSAMLTestIDP(t)
	sq := store.Migrated(t)
	ctx := context.Background()

	if err := sq.Settings().Patch(ctx, map[string]string{
		"authMode":           `"saml"`,
		"samlEntryPoint":     `"` + p.entryPoint + `"`,
		"samlCert":           quoteJSON(p.certPEM),
		"samlIdpEntityId":    `"` + p.entityID + `"`,
		"samlAttributeEmail": `"mail"`,
		"samlAttributeName":  `"cn"`,
	}); err != nil {
		t.Fatal(err)
	}

	db := func() *repository.Store { return sq.Store }
	codec := auth.NewKeys(db, nil, identity.NewKeys(""))
	secret := []byte("0123456789abcdef0123456789abcdef")
	a := auth.NewAuthenticator(auth.NewStore(db), codec, bcryptOnly{}, "", func() []byte { return secret }, true, false)
	a.OIDCUsable = func(string, string, string) bool { return false }
	a.SAMLUsable = func(entryPoint, cert, idpEntity string) bool {
		s := saml.Settings{EntryPoint: entryPoint, Cert: cert, IDPEntityID: idpEntity}
		if !s.Configured() || idpEntity == "" {
			return false
		}
		_, err := s.Validate()
		return err == nil
	}
	a.Users = auth.NewUsers(auth.NewUserRepo(db, 0))
	a.SSOAdmin = sso.ParseAdmins("").IsAdmin

	srv, err := settings.LoadServer(tests.Config{Values: tests.ServerValues()}.Env())
	if err != nil {
		t.Fatal(err)
	}
	ctrl := &SAML{
		Auth: a, Trust: server.NewTrust(nil), Server: srv,
		Log: &tests.Log{}, DB: db,
		Pending: sso.NewPending(), Replay: saml.NewReplay(),
	}

	r := tests.NewEngine(t)
	g := server.NewGuard(a, true)
	g.Handle(r, server.ClassPublic, http.MethodGet, "/api/auth/saml/start", ctrl.Start)
	g.Handle(r, server.ClassPublic, http.MethodPost, "/api/auth/saml/acs", ctrl.ACS)
	g.Handle(r, server.ClassPublic, http.MethodGet, "/api/auth/saml/metadata", ctrl.Metadata)
	return &samlRig{route: r, auth: a, ctrl: ctrl, sq: sq, idp: p, baseURL: "http://localhost:20128"}
}

func (r *samlRig) get(path string, hdr map[string]string) *httptest.ResponseRecorder {
	return r.do(http.MethodGet, path, "", hdr)
}

func (r *samlRig) do(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.RemoteAddr, req.Host = localPeer, localHost
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.route.ServeHTTP(rec, req)
	return rec
}

func TestSAMLStartSendsTheBrowserToTheEntryPoint(t *testing.T) {
	r := newSAMLRig(t)
	rec := r.get("/api/auth/saml/start", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	loc := location(rec)
	if !strings.HasPrefix(loc, r.idp.entryPoint+"?") {
		t.Fatalf("location %q", loc)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("SAMLRequest") == "" || u.Query().Get("RelayState") == "" {
		t.Fatalf("location %q", loc)
	}
	var bind *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == SAMLBindCookie {
			bind = c
		}
	}
	if bind == nil || bind.Value == "" || bind.Path != "/api/auth/saml" {
		t.Fatalf("bind cookie %+v", bind)
	}
}

func TestSAMLStartRefusesWithoutAProvider(t *testing.T) {
	r := newSAMLRig(t)
	if err := r.sq.Settings().Patch(context.Background(), map[string]string{"samlCert": `""`}); err != nil {
		t.Fatal(err)
	}
	r.auth.Store.Changed()
	rec := r.get("/api/auth/saml/start", nil)
	if rec.Code != http.StatusFound || !strings.HasSuffix(location(rec), "error="+sso.CodeDisabled) {
		t.Fatalf("%d %q", rec.Code, location(rec))
	}
}

func TestSAMLMetadataServesTheDocument(t *testing.T) {
	r := newSAMLRig(t)
	rec := r.get("/api/auth/saml/metadata", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/xml") {
		t.Fatalf("content type %q", ct)
	}
	body := rec.Body.String()
	want := "http://localhost:20128/api/auth/saml/metadata"
	if !strings.Contains(body, want) {
		t.Fatalf("the entity id %q is missing from %s", want, body)
	}
	if !strings.Contains(body, "http://localhost:20128/api/auth/saml/acs") {
		t.Fatalf("the ACS is missing from %s", body)
	}
}

func TestSAMLMetadataIsAbsentWhenSAMLIsOff(t *testing.T) {
	r := newSAMLRig(t)
	if err := r.sq.Settings().Patch(context.Background(), map[string]string{"authMode": `"password"`}); err != nil {
		t.Fatal(err)
	}
	r.auth.Store.Changed()
	if rec := r.get("/api/auth/saml/metadata", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("%d: the document is served while SAML is off", rec.Code)
	}
}

func TestTheACSRefusesAnEmptyBody(t *testing.T) {
	r := newSAMLRig(t)
	rec := r.do(http.MethodPost, "/api/auth/saml/acs", "RelayState=x", nil)
	if rec.Code != http.StatusFound || !strings.HasSuffix(location(rec), "error="+sso.CodeInvalid) {
		t.Fatalf("%d %q", rec.Code, location(rec))
	}
}

func TestTheACSRefusesAnArtifactBinding(t *testing.T) {
	// The artifact binding needs an outbound SOAP call, which is not built, so a
	// request carrying an artifact is refused even when the rest would verify.
	r := newSAMLRig(t)
	start := r.get("/api/auth/saml/start", nil)
	relay := relayOf(location(start))
	body := url.Values{
		"SAMLResponse": {r.idp.response(t, relay, r.baseURL)},
		"SAMLart":      {"an-artifact"},
		"RelayState":   {relay},
	}.Encode()
	hdr := map[string]string{"Cookie": SAMLBindCookie + "=" + sso.BindFor(r.auth.Secret(), SAMLBindCookie, relay)}
	rec := r.do(http.MethodPost, "/api/auth/saml/acs", body, hdr)
	if sessionCookie(rec) != "" {
		t.Fatal("an artifact binding produced a session")
	}
	if !strings.HasSuffix(location(rec), "error="+sso.CodeInvalid) {
		t.Fatalf("%q", location(rec))
	}
}

func TestTheACSRefusesAMissingBindCookie(t *testing.T) {
	r := newSAMLRig(t)
	start := r.get("/api/auth/saml/start", nil)
	relay := relayOf(location(start))
	// A valid, signed response: the bind cookie is then the only thing standing
	// between the callback and a session.
	body := url.Values{
		"SAMLResponse": {r.idp.response(t, relay, r.baseURL)},
		"RelayState":   {relay},
	}.Encode()
	rec := r.do(http.MethodPost, "/api/auth/saml/acs", body, nil)
	if rec.Code != http.StatusFound || !strings.HasSuffix(location(rec), "error="+sso.CodeInvalid) {
		t.Fatalf("%d %q", rec.Code, location(rec))
	}
	if sessionCookie(rec) != "" {
		t.Fatal("a callback without the bind cookie issued a session")
	}
}

func TestASuccessfulSignInIssuesTheSession(t *testing.T) {
	r := newSAMLRig(t)
	rec, _ := r.flow(t, nil)
	if rec.Code != http.StatusFound || location(rec) != "http://localhost:20128/" {
		t.Fatalf("%d %q", rec.Code, location(rec))
	}
	cookie := sessionCookie(rec)
	if cookie == "" {
		t.Fatal("no session cookie")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: cookie})
	claims, ok := auth.Verify(rigSecret, cookie, time.Now())
	if !ok || claims.Method != auth.MethodSAML || claims.Email != "ops@example.com" || claims.UID == "" {
		t.Fatalf("%+v ok=%v", claims, ok)
	}
	if _, ok := r.auth.SessionInfo(req); !ok {
		t.Fatal("a fresh SAML session does not validate")
	}
}

func TestASecondUseOfTheSameAssertionIsRefused(t *testing.T) {
	r := newSAMLRig(t)
	rec, cookies := r.flow(t, nil)
	if sessionCookie(rec) == "" {
		t.Fatal("the first sign-in failed")
	}
	start := r.get("/api/auth/saml/start", nil)
	relay := relayOf(location(start))
	// The same response body, replayed under a fresh relay state and cookie.
	body := url.Values{
		"SAMLResponse": {r.idp.lastResponse},
		"RelayState":   {relay},
	}.Encode()
	hdr := map[string]string{"Cookie": SAMLBindCookie + "=" + sso.BindFor(r.auth.Secret(), SAMLBindCookie, relay)}
	again := r.do(http.MethodPost, "/api/auth/saml/acs", body, hdr)
	if sessionCookie(again) != "" {
		t.Fatal("a replayed assertion issued a second session")
	}
	_ = cookies
}

func TestASAMLAddressOutsideTheAdminListSignsInAsAStandardUser(t *testing.T) {
	r := newSAMLRig(t)
	rec, _ := r.flow(t, nil)
	cookie := sessionCookie(rec)
	if cookie == "" {
		t.Fatalf("no session cookie: %s", location(rec))
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: cookie})
	info, ok := r.auth.SessionInfo(req)
	if !ok || info.Role != auth.RoleUser {
		t.Fatalf("%+v %v", info, ok)
	}
	if u, found, err := r.sq.Store.Users().Get(context.Background(), info.UserID); err != nil || !found || !u.Provisioned {
		t.Fatalf("%+v %v %v", u, found, err)
	}
}

func TestASAMLFailureCountsUnderItsOwnPrefix(t *testing.T) {
	r := newSAMLRig(t)
	for range auth.FreeAttempts {
		r.do(http.MethodPost, "/api/auth/saml/acs", "SAMLResponse=x&RelayState=y", nil)
	}
	if r.auth.Limiter.Locked("sso:"+auth.Key(localPeer), time.Now()) == 0 {
		t.Fatal("the failed callbacks did not count")
	}
	if r.auth.Limiter.Locked(auth.Key(localPeer), time.Now()) != 0 {
		t.Fatal("a provider failure spent the password budget")
	}
}

func (r *samlRig) flow(t *testing.T, hdr map[string]string) (*httptest.ResponseRecorder, map[string]string) {
	t.Helper()
	start := r.get("/api/auth/saml/start", nil)
	if start.Code != http.StatusFound || strings.Contains(location(start), "error=") {
		t.Fatalf("start: %d %q", start.Code, location(start))
	}
	relay := relayOf(location(start))
	body := url.Values{
		"SAMLResponse": {r.idp.response(t, relay, r.baseURL)},
		"RelayState":   {relay},
	}.Encode()
	cookies := map[string]string{"Cookie": SAMLBindCookie + "=" + sso.BindFor(r.auth.Secret(), SAMLBindCookie, relay)}
	for k, v := range hdr {
		cookies[k] = v
	}
	return r.do(http.MethodPost, "/api/auth/saml/acs", body, cookies), cookies
}

// quoteJSON renders a string as a JSON literal, for a PEM block with newlines.
func quoteJSON(v string) string {
	return string(mustMarshal(v))
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// relayOf reads RelayState from the redirect.
func relayOf(loc string) string {
	u, err := url.Parse(loc)
	if err != nil {
		return ""
	}
	return u.Query().Get("RelayState")
}

// A settings row that names no email attribute reads Entra's `mail` as a
// fallback, which a guest can edit, so it may still sign in as a standard user
// but can never match a @domain admin entry.
func TestASAMLAddressFromAFallbackAttributeNeverMatchesADomainAdmin(t *testing.T) {
	r := newSAMLRig(t)
	if err := r.sq.Settings().Patch(context.Background(), map[string]string{"samlAttributeEmail": `""`}); err != nil {
		t.Fatal(err)
	}
	r.auth.Store.Changed()
	r.auth.SSOAdmin = sso.ParseAdmins("@example.com").IsAdmin
	rec, _ := r.flow(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: sessionCookie(rec)})
	if info, ok := r.auth.SessionInfo(req); !ok || info.Role != auth.RoleUser {
		t.Fatalf("%+v %v: a fallback mail claim became the admin", info, ok)
	}
}
