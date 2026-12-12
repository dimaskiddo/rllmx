package google

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"math/big"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// JSON is the key as the object an account stores.
func (k DPoPKey) JSON() string {
	raw, _ := codec.Marshal(k)
	return string(raw)
}

func decode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return b
}

func TestAProofIsAnES256JWTThatVerifiesAgainstItsOwnPublicKey(t *testing.T) {
	key, err := NewDPoPKey()
	if err != nil {
		t.Fatal(err)
	}
	if !key.Valid() || key.D == "" {
		t.Fatalf("%+v", key)
	}
	proof, err := key.Proof("https://oauth2.googleapis.com/token?x=1#f", "jti-1", 1700000000, "nonce-1")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("%q", proof)
	}
	head, claims := gjson.ParseBytes(decode(t, parts[0])), gjson.ParseBytes(decode(t, parts[1]))
	if head.Get("typ").String() != "dpop+jwt" || head.Get("alg").String() != "ES256" || head.Get("jwk.kty").String() != "EC" || head.Get("jwk.crv").String() != "P-256" {
		t.Fatalf("%s", head.Raw)
	}
	if head.Get("jwk.d").Exists() {
		t.Fatalf("the private member went into the header: %s", head.Raw)
	}
	if claims.Get("jti").String() != "jti-1" || claims.Get("htm").String() != "POST" || claims.Get("iat").Int() != 1700000000 || claims.Get("nonce").String() != "nonce-1" {
		t.Fatalf("%s", claims.Raw)
	}
	if claims.Get("htu").String() != "https://oauth2.googleapis.com/token" {
		t.Fatalf("the target keeps a query or a fragment: %s", claims.Raw)
	}
	sig := decode(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("the signature is %d bytes, JOSE wants r and s at 32 each", len(sig))
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append([]byte{4}, append(decode(t, head.Get("jwk.x").String()), decode(t, head.Get("jwk.y").String())...)...))
	if err != nil {
		t.Fatal(err)
	}
	der, _ := asn1.Marshal(struct{ R, S *big.Int }{new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])})
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.VerifyASN1(pub, sum[:], der) {
		t.Fatal("the signature does not verify")
	}
}

func TestAProofOmitsTheNonceWhenThereIsNone(t *testing.T) {
	key, _ := NewDPoPKey()
	proof, err := key.Proof("https://oauth2.googleapis.com/token", "j", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if claims := gjson.ParseBytes(decode(t, strings.Split(proof, ".")[1])); claims.Get("nonce").Exists() {
		t.Fatalf("%s", claims.Raw)
	}
}

func TestAKeySurvivesItsJSONFormAndABadOneIsRefused(t *testing.T) {
	key, _ := NewDPoPKey()
	got, ok := ParseDPoPKey(key.JSON())
	if !ok || got != key {
		t.Fatalf("%+v %v", got, ok)
	}
	for name, raw := range map[string]string{
		"empty":         ``,
		"not an object": `[]`,
		"no private":    `{"kty":"EC","crv":"P-256","x":"a","y":"b"}`,
		"another curve": `{"kty":"EC","crv":"P-384","x":"a","y":"b","d":"c"}`,
		"another type":  `{"kty":"RSA","crv":"P-256","x":"a","y":"b","d":"c"}`,
	} {
		if _, ok := ParseDPoPKey(raw); ok {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := (DPoPKey{KTY: "EC", CRV: "P-256", X: "!", Y: "!", D: "!"}).Proof("https://x.example/t", "j", 1, ""); err == nil {
		t.Error("a key that is not base64 signed")
	}
}

func TestACodeHashJTIIsTheUnpaddedSHA256OfTheCode(t *testing.T) {
	sum := sha256.Sum256([]byte("code-1"))
	if got, want := CodeJTI("code-1"), base64.RawURLEncoding.EncodeToString(sum[:]); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}
