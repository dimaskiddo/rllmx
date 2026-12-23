package cursor

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const refreshToken = upstream.CursorRefreshPrefix + "abc"

func rig(t *testing.T, key string) (*login.Fake, *oauth.TokenClient, oauth.Flow) {
	t.Helper()
	f := login.NewFake(t)
	c := &oauth.TokenClient{HTTP: f.Client(), Now: func() time.Time { return login.Epoch }}
	flow := oauth.Flow{Provider: "cursor", OAuth: upstream.OAuth{TokenURL: f.URL + "/token?x=1"}}
	if key != "" {
		flow.Params = []upstream.Param{{Name: keyParam, Value: key}}
	}
	return f, c, flow
}

func newKey(t *testing.T) oauth.DPoPKey {
	t.Helper()
	k, err := oauth.NewDPoPKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func part(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestARenewalIsSignedWithTheDeviceKeyAndSentAsJSON(t *testing.T) {
	key := newKey(t)
	f, c, flow := rig(t, key.JSON())
	f.On("/token", login.OK(`{"access_token":"AT2","refresh_token":"session_rt_new","expires_in":7200}`))
	got, err := Refresh(context.Background(), c, flow, refreshToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Access != "AT2" || got.Refresh != "session_rt_new" || got.ExpiresIn != 7200 {
		t.Fatalf("%+v", got)
	}
	hit := f.Last("/token")
	if hit.Method != "POST" || hit.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %q", hit.Method, hit.Header.Get("Content-Type"))
	}
	if gjson.Get(hit.Body, "grant_type").String() != "refresh_token" || gjson.Get(hit.Body, "refresh_token").String() != refreshToken {
		t.Fatalf("body %s", hit.Body)
	}
	parts := strings.Split(hit.Header.Get("DPoP"), ".")
	if len(parts) != 3 {
		t.Fatalf("proof %q", hit.Header.Get("DPoP"))
	}
	head, claims := gjson.ParseBytes(part(t, parts[0])), gjson.ParseBytes(part(t, parts[1]))
	if head.Get("jwk.x").String() != key.X || head.Get("jwk.d").Exists() {
		t.Fatalf("header %s", head.Raw)
	}
	if claims.Get("iat").Int() != login.Epoch.Unix() || claims.Get("htm").String() != "POST" || claims.Get("htu").String() != f.URL+"/token" {
		t.Fatalf("claims %s", claims.Raw)
	}
	sig := part(t, parts[2])
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append([]byte{4}, append(part(t, key.X), part(t, key.Y)...)...))
	if err != nil {
		t.Fatal(err)
	}
	der, _ := asn1.Marshal(struct{ R, S *big.Int }{new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])})
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.VerifyASN1(pub, sum[:], der) {
		t.Fatal("the proof was not signed by the account's key")
	}
}

func TestARenewalThatCannotBeSignedNeverReachesTheServer(t *testing.T) {
	good := newKey(t).JSON()
	for name, tc := range map[string]struct{ key, token string }{
		"a token of another kind": {good, "rt_plain"},
		"no key":                  {"", refreshToken},
		"a key with no scalar":    {`{"kty":"EC","crv":"P-256","x":"a","y":"b"}`, refreshToken},
		"a key that is no object": {`"nope"`, refreshToken},
	} {
		t.Run(name, func(t *testing.T) {
			f, c, flow := rig(t, tc.key)
			_, err := Refresh(context.Background(), c, flow, tc.token, nil)
			if oauth.ClassOf(err) != oauth.ClassInvalidGrant {
				t.Fatalf("class %q: %v", oauth.ClassOf(err), err)
			}
			if f.Count("/token") != 0 {
				t.Fatal("a call went out without a usable key")
			}
		})
	}
}

func TestAnAnswerIsReadByWhatItCarries(t *testing.T) {
	for name, tc := range map[string]struct {
		reply  login.Reply
		class  oauth.Class
		access string
		expiry int64
		keeps  string
	}{
		"no new refresh token":  {reply: login.OK(`{"access_token":"A","expires_in":60}`), access: "A", expiry: 60},
		"no expiry given":       {reply: login.OK(`{"access_token":"A"}`), access: "A", expiry: 3600},
		"a negative expiry":     {reply: login.OK(`{"access_token":"A","expires_in":-5}`), access: "A", expiry: 3600},
		"a dead grant":          {reply: login.Reply{Status: 400, Body: `{"error":"invalid_grant"}`}, class: oauth.ClassInvalidGrant},
		"another refusal":       {reply: login.Reply{Status: 400, Body: `{"error":"invalid_request"}`}, class: oauth.ClassRejected},
		"not json":              {reply: login.OK(`<html>`), class: oauth.ClassMalformed},
		"an answer with no key": {reply: login.OK(`{"expires_in":60}`), class: oauth.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			f, c, flow := rig(t, newKey(t).JSON())
			f.On("/token", tc.reply)
			got, err := Refresh(context.Background(), c, flow, refreshToken, nil)
			if tc.class != "" {
				if oauth.ClassOf(err) != tc.class {
					t.Fatalf("class %q: %v", oauth.ClassOf(err), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Access != tc.access || got.ExpiresIn != tc.expiry || got.Refresh != "" {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestACursorLoginHasNoCodeExchange(t *testing.T) {
	if _, err := Exchange(context.Background(), nil, oauth.Flow{}, oauth.CodeExchange{}); oauth.ClassOf(err) != oauth.ClassRejected {
		t.Fatalf("exchange: %v", err)
	}
}
