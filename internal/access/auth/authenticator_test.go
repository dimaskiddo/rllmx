package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func newUserAuth(t *testing.T) (*Authenticator, *store.Store) {
	t.Helper()
	s := store.Migrated(t)
	db := func() *repository.Store { return s.Store }
	secret := []byte("0123456789abcdef0123456789abcdef")
	a := NewAuthenticator(NewStore(db), nil, bcryptHasher(), "", func() []byte { return secret }, true, false)
	a.Users = NewUsers(NewUserRepo(db, 0))
	return a, s
}

func withCookie(cookie string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
	return r
}

func addStandardUser(t *testing.T, a *Authenticator, id, name, email string) User {
	t.Helper()
	hash, err := a.Pass.Hash("a-user-password")
	if err != nil {
		t.Fatal(err)
	}
	u := User{ID: id, Username: name, Email: email, Hash: hash}
	if err := a.Users.Put(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestAUserSessionNamesThatUser(t *testing.T) {
	a, _ := newUserAuth(t)
	ctx := context.Background()
	u := addStandardUser(t, a, "u1", "Dimas", "dimas@example.com")
	cookie, ok := a.IssueUser(ctx, u, MethodPassword, false)
	if !ok {
		t.Fatal("a user session was not issued")
	}
	info, ok := a.SessionInfo(withCookie(cookie.Value))
	if !ok {
		t.Fatal("the user session did not verify")
	}
	if info.Role != RoleUser || info.UserID != "u1" || info.Name != "Dimas" || info.Email != "dimas@example.com" {
		t.Fatalf("%+v", info)
	}
	if info.Admin() {
		t.Fatal("a standard user is reported as the admin")
	}
	if _, ok := a.SessionInfo(withCookie(cookie.Value)); !ok {
		t.Fatal("Session did not agree with SessionInfo")
	}
}

func TestAnAdminSessionStaysTheAdmin(t *testing.T) {
	a, _ := newUserAuth(t)
	ctx := context.Background()
	addStandardUser(t, a, "u1", "Dimas", "")
	cookie, ok := a.Issue(ctx, MethodPassword, "", "", false)
	if !ok {
		t.Fatal("the admin session was not issued")
	}
	info, ok := a.SessionInfo(withCookie(cookie.Value))
	if !ok || info.Role != RoleAdmin || info.UserID != "" {
		t.Fatalf("%+v %v", info, ok)
	}
}

func TestAUserPasswordChangeOrDeletionEndsTheirSession(t *testing.T) {
	a, _ := newUserAuth(t)
	ctx := context.Background()
	u := addStandardUser(t, a, "u1", "Dimas", "")
	other := addStandardUser(t, a, "u2", "Other", "")
	mine, _ := a.IssueUser(ctx, u, MethodPassword, false)
	theirs, _ := a.IssueUser(ctx, other, MethodPassword, false)

	// A reset changes only this user's hash.
	u.Hash, _ = a.Pass.Hash("a-new-password")
	if err := a.Users.Put(ctx, u); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.SessionInfo(withCookie(mine.Value)); ok {
		t.Fatal("a session survived its user's password change")
	}
	if _, ok := a.SessionInfo(withCookie(theirs.Value)); !ok {
		t.Fatal("another user's session ended with a password change")
	}

	// Deleting the account ends the sessions it holds.
	if err := a.Users.Delete(ctx, "u2"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.SessionInfo(withCookie(theirs.Value)); ok {
		t.Fatal("a deleted user's session still verifies")
	}
}

func TestATokenForAnUnknownUserIsNotASession(t *testing.T) {
	a, _ := newUserAuth(t)
	addStandardUser(t, a, "u1", "Dimas", "")
	token, err := Sign([]byte("0123456789abcdef0123456789abcdef"), Claims{
		Authenticated: true, Method: MethodPassword, UID: "nope", PV: PV([]byte("0123456789abcdef0123456789abcdef"), "h", "0"),
	}, SessionTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.SessionInfo(withCookie(token)); ok {
		t.Fatal("a token naming no stored user was accepted")
	}
}

func enableOIDC(t *testing.T, a *Authenticator, s *store.Store) {
	t.Helper()
	if err := s.Store.Settings().Patch(context.Background(), map[string]string{
		"authMode": `"both"`, "oidcIssuerUrl": `"https://idp.example"`,
		"oidcClientId": `"client"`, "oidcClientSecret": `"secret"`,
	}); err != nil {
		t.Fatal(err)
	}
	a.Store.Changed()
	a.OIDCUsable = func(issuer, clientID, secret string) bool { return true }
	a.SSOAdmin = func(string, bool) bool { return false }
}

func TestSingleSignOnProvisionsAnUnlistedAddressAsAStandardUser(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)

	cookie, ok := a.IssueSSO(ctx, MethodOIDC, "Anyone@Example.com", "Anyone", false, false, false)
	if !ok {
		t.Fatal("an unlisted address was refused")
	}
	info, ok := a.SessionInfo(withCookie(cookie.Value))
	if !ok || info.Role != RoleUser || info.UserID == "" {
		t.Fatalf("%+v %v", info, ok)
	}
	u, found := a.Users.ByEmail(ctx, "anyone@example.com")
	if !found || u.Username != "anyone@example.com" || !u.Provisioned || u.Hash == "" {
		t.Fatalf("%+v %v", u, found)
	}

	// The second sign-in reuses the row.
	again, ok := a.IssueSSO(ctx, MethodOIDC, "anyone@example.com", "Anyone", false, false, false)
	if !ok {
		t.Fatal("the second sign-in was refused")
	}
	if info, _ := a.SessionInfo(withCookie(again.Value)); info.UserID != u.ID {
		t.Fatalf("%+v", info)
	}
	if list := a.Users.All(ctx); len(list) != 1 {
		t.Fatalf("%d users after two sign-ins", len(list))
	}
}

// A sign-in that brings the name already stored writes nothing, so the cached
// user list is not dropped on every sign-in: a row added behind its back stays
// unseen until the cache expires, and one real change drops it.
func TestAnUnchangedSingleSignOnNameWritesNothing(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "same@example.com", "Same Name", false, false, false); !ok {
		t.Fatal("the sign-in was refused")
	}
	a.Users.All(ctx)
	if err := NewUserRepo(func() *repository.Store { return s.Store }, 0).Put(ctx, User{ID: "u9", Username: "late", Hash: "h"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "same@example.com", "Same Name", false, false, false); !ok {
		t.Fatal("the second sign-in was refused")
	}
	for _, u := range a.Users.All(ctx) {
		if u.Username == "late" {
			t.Fatal("an unchanged sign-in dropped the cached user list")
		}
	}
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "same@example.com", "New Name", false, false, false); !ok {
		t.Fatal("the third sign-in was refused")
	}
	seen := false
	for _, u := range a.Users.All(ctx) {
		seen = seen || u.Username == "late"
	}
	if !seen {
		t.Fatal("a changed name did not refresh the list")
	}
}

// The provider's full name is stored beside the username, refreshed on every
// sign-in, and shown as the session name.
func TestSingleSignOnKeepsTheProvidersFullName(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)

	cookie, ok := a.IssueSSO(ctx, MethodOIDC, "anyone@example.com", "Anyone Smith", false, false, false)
	if !ok {
		t.Fatal("the sign-in was refused")
	}
	u, found := a.Users.ByEmail(ctx, "anyone@example.com")
	if !found || u.FullName != "Anyone Smith" || u.SSOName != "Anyone Smith" {
		t.Fatalf("%+v %v", u, found)
	}
	if info, _ := a.SessionInfo(withCookie(cookie.Value)); info.Name != "Anyone Smith" {
		t.Fatalf("session name = %q", info.Name)
	}

	// A later sign-in replaces the stored name; an empty one leaves it.
	again, ok := a.IssueSSO(ctx, MethodOIDC, "anyone@example.com", "A. Smith", false, false, false)
	if !ok {
		t.Fatal("the second sign-in was refused")
	}
	if u, _ = a.Users.ByEmail(ctx, "anyone@example.com"); u.FullName != "A. Smith" || u.SSOName != "A. Smith" {
		t.Fatalf("%+v", u)
	}
	if info, _ := a.SessionInfo(withCookie(again.Value)); info.Name != "A. Smith" {
		t.Fatalf("session name = %q", info.Name)
	}
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "anyone@example.com", "", false, false, false); !ok {
		t.Fatal("a sign-in with no name was refused")
	}
	if u, _ = a.Users.ByEmail(ctx, "anyone@example.com"); u.FullName != "A. Smith" {
		t.Fatalf("an empty name erased the stored one: %+v", u)
	}

	// A password user the address matches keeps its own name.
	addStandardUser(t, a, "u2", "Boss", "boss@example.com")
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "boss@example.com", "The Boss", false, false, false); !ok {
		t.Fatal("a password user was refused")
	}
	if u, _ := a.Users.ByEmail(ctx, "boss@example.com"); u.FullName != "" {
		t.Fatalf("a password user's name was overwritten: %+v", u)
	}
}

func TestAnEditableClaimNeverSignsInAsAnAccount(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)

	if _, ok := a.IssueSSO(ctx, MethodOIDC, "claim@example.com", "", true, false, false); ok {
		t.Fatal("a user-editable claim provisioned an account")
	}
	addStandardUser(t, a, "u1", "Claim", "claim@example.com")
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "CLAIM@example.com", "", true, false, false); ok {
		t.Fatal("a user-editable claim signed in as the account that owns that address")
	}
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "CLAIM@example.com", "", false, false, false); !ok {
		t.Fatal("a verified address was refused for its own account")
	}
}

func TestAListedAddressSignsInAsTheAdmin(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)
	a.SSOAdmin = func(email string, exact bool) bool { return strings.EqualFold(email, "ops@example.com") }

	cookie, ok := a.IssueSSO(ctx, MethodOIDC, "Ops@Example.com", "Ops", false, false, false)
	if !ok {
		t.Fatal("a listed address was refused")
	}
	if info, _ := a.SessionInfo(withCookie(cookie.Value)); info.Role != RoleAdmin || info.UserID != "" {
		t.Fatalf("%+v", info)
	}
	if list := a.Users.All(ctx); len(list) != 0 {
		t.Fatalf("%d user rows for an admin sign-in", len(list))
	}

	// Any other address is still a standard user.
	other, ok := a.IssueSSO(ctx, MethodOIDC, "other@example.com", "Other", false, false, false)
	if !ok {
		t.Fatal("an unlisted address was refused")
	}
	if info, _ := a.SessionInfo(withCookie(other.Value)); info.Role != RoleUser {
		t.Fatalf("%+v", info)
	}
}

func TestProvisioningRespectsTheUserCap(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)
	a.Users.repo.limit = 1
	if err := a.Users.Put(ctx, User{ID: "u1", Username: "seed", Hash: "h"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.IssueSSO(ctx, MethodOIDC, "new@example.com", "", false, false, false); ok {
		t.Fatal("an account was provisioned past the cap")
	}
}

func TestALongAddressStillSignsIn(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)
	long := strings.Repeat("a", 70) + "@example.com"
	cookie, ok := a.IssueSSO(ctx, MethodOIDC, long, "", false, false, false)
	if !ok {
		t.Fatal("an address over the username limit was refused")
	}
	if info, ok := a.SessionInfo(withCookie(cookie.Value)); !ok || info.Email != long {
		t.Fatalf("%+v %v", info, ok)
	}
}

func TestAPasswordUserNamedLikeAnAddressDoesNotBlockItsSignIn(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)
	addStandardUser(t, a, "u1", "boss@example.com", "")
	cookie, ok := a.IssueSSO(ctx, MethodOIDC, "boss@example.com", "", false, false, false)
	if !ok {
		t.Fatal("the address was refused because a password user already holds that name")
	}
	info, _ := a.SessionInfo(withCookie(cookie.Value))
	if info.UserID == "u1" {
		t.Fatal("the sign-in landed on the password user: an address a person can claim by name is not proof of it")
	}
}

func TestAShortenedAddressNameIsValidUTF8(t *testing.T) {
	long := strings.Repeat("é", 40) + "@example.com"
	name := ssoUsername(long, "0123456789abcdef", false)
	if !utf8.ValidString(name) || len(name) > maxUsername {
		t.Fatalf("%q (%d bytes)", name, len(name))
	}
}

func TestTheSessionLastsAsLongAsTheConfiguredLifetime(t *testing.T) {
	a, _ := newUserAuth(t)
	a.SessionTTL = 10 * time.Minute
	cookie, ok := a.Issue(context.Background(), MethodPassword, "", "", false)
	if !ok {
		t.Fatal("no session")
	}
	if cookie.MaxAge != 600 {
		t.Fatalf("the cookie lives %ds, want 600", cookie.MaxAge)
	}
	secret := []byte("0123456789abcdef0123456789abcdef")
	claims, ok := Verify(secret, cookie.Value, time.Now())
	if !ok || claims.Exp-claims.Iat != 600 {
		t.Fatalf("the token spans %ds", claims.Exp-claims.Iat)
	}
	if _, ok := Verify(secret, cookie.Value, time.Now().Add(10*time.Minute+2*Leeway)); ok {
		t.Fatal("a token verified past its configured lifetime")
	}
}

func TestAnUnsetLifetimeIsTheDefault(t *testing.T) {
	a, _ := newUserAuth(t)
	cookie, ok := a.Issue(context.Background(), MethodPassword, "", "", false)
	if !ok || cookie.MaxAge != int(SessionTTL.Seconds()) {
		t.Fatalf("%v %d", ok, cookie.MaxAge)
	}
}

// An address the provider did not vouch for may still be a standard user, but
// only an exact admin entry can make it the admin: a @domain entry cannot.
func TestAnUnprovenAddressOnlyEverMatchesAnExactAdminEntry(t *testing.T) {
	a, s := newUserAuth(t)
	ctx := context.Background()
	enableOIDC(t, a, s)
	a.SSOAdmin = sso.ParseAdmins("@example.com").IsAdmin
	role := func(cookie string) string {
		if info, ok := a.SessionInfo(withCookie(cookie)); ok {
			return info.Role
		}
		return ""
	}
	cookie, ok := a.IssueSSO(ctx, MethodOIDC, "guest@example.com", "Guest", false, true, false)
	if !ok || role(cookie.Value) != RoleUser {
		t.Fatalf("an unproven address: ok %v role %q, want a standard user", ok, role(cookie.Value))
	}
	a.SSOAdmin = sso.ParseAdmins("guest@example.com").IsAdmin
	admin, ok := a.IssueSSO(ctx, MethodOIDC, "guest@example.com", "Guest", false, true, false)
	if !ok || role(admin.Value) != RoleAdmin {
		t.Fatalf("an unproven address on an exact entry: ok %v role %q, want the admin", ok, role(admin.Value))
	}
}

func TestNamesTheLookupTreatsAsOneAccountShareOneCounter(t *testing.T) {
	// The user lookup folds case with strings.EqualFold, which joins ſ with s and
	// the Kelvin sign with k; a counter that only lower-cases would split them.
	for _, pair := range [][2]string{{"Admin", "admin"}, {"mass", "maſſ"}, {"kim", "Kim"}, {" Admin ", "ADMIN"}} {
		if AccountKey(pair[0]) != AccountKey(pair[1]) {
			t.Errorf("%q and %q count as different accounts", pair[0], pair[1])
		}
	}
	if AccountKey("admin") == AccountKey("admins") {
		t.Error("two names share a counter")
	}
}
