package oauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"math/big"
	"net/url"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

const (
	jwkEC    = "EC"
	jwkP256  = "P-256"
	coordLen = 32
)

// DPoPKey is a P-256 device key as a private JWK. Google binds a refresh token
// to the key of the sign-in that made it, so the key lives as long as the account.
type DPoPKey struct {
	KTY string `json:"kty"`
	CRV string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d"`
}

// NewDPoPKey makes a key from the system's random source.
func NewDPoPKey() (DPoPKey, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return DPoPKey{}, err
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil || len(pub) != 1+2*coordLen {
		return DPoPKey{}, errors.New("oauth: the device key did not encode")
	}
	d, err := priv.Bytes()
	if err != nil {
		return DPoPKey{}, err
	}
	return DPoPKey{
		KTY: jwkEC, CRV: jwkP256,
		X: b64(pub[1 : 1+coordLen]), Y: b64(pub[1+coordLen:]), D: b64(d),
	}, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// JSON is the key as the object an account stores.
func (k DPoPKey) JSON() string {
	raw, _ := codec.Marshal(k)
	return string(raw)
}

// Valid reports a private P-256 key with all its members.
func (k DPoPKey) Valid() bool {
	return k.KTY == jwkEC && k.CRV == jwkP256 && k.X != "" && k.Y != "" && k.D != ""
}

// ParseDPoPKey reads a stored key and reports whether it is a usable one.
func ParseDPoPKey(raw string) (DPoPKey, bool) {
	if !gjson.Valid(raw) || !gjson.Parse(raw).IsObject() {
		return DPoPKey{}, false
	}
	g := gjson.Parse(raw)
	k := DPoPKey{KTY: g.Get("kty").String(), CRV: g.Get("crv").String(), X: g.Get("x").String(), Y: g.Get("y").String(), D: g.Get("d").String()}
	return k, k.Valid()
}

// CodeJTI is the proof identifier of a code exchange: the digest of the code. A
// random one would let the code be spent twice from two proofs, which Google
// refuses by burning the code.
func CodeJTI(code string) string {
	sum := sha256.Sum256([]byte(code))
	return b64(sum[:])
}

// Proof signs a DPoP proof (RFC 9449) for a POST to target. The header carries
// the public members only. A query or fragment is not part of the target the
// proof names.
func (k DPoPKey) Proof(target, jti string, iat int64, nonce string) (string, error) {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return "", errors.New("oauth: the proof target is not an address")
	}
	priv, err := k.private()
	if err != nil {
		return "", err
	}
	claims := map[string]any{"jti": jti, "htm": "POST", "htu": u.Scheme + "://" + u.Host + u.Path, "iat": iat}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	head, err := codec.Marshal(map[string]any{"typ": "dpop+jwt", "alg": "ES256", "jwk": map[string]string{"kty": k.KTY, "crv": k.CRV, "x": k.X, "y": k.Y}})
	if err != nil {
		return "", err
	}
	body, err := codec.Marshal(claims)
	if err != nil {
		return "", err
	}
	input := b64(head) + "." + b64(body)
	sum := sha256.Sum256([]byte(input))
	der, err := ecdsa.SignASN1(rand.Reader, priv, sum[:])
	if err != nil {
		return "", err
	}
	var rs struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &rs); err != nil {
		return "", err
	}
	sig := make([]byte, 2*coordLen)
	rs.R.FillBytes(sig[:coordLen])
	rs.S.FillBytes(sig[coordLen:])
	return input + "." + b64(sig), nil
}

// private rebuilds the signing key from its members.
func (k DPoPKey) private() (*ecdsa.PrivateKey, error) {
	if !k.Valid() {
		return nil, errors.New("oauth: the device key is not a private P-256 key")
	}
	d, err := base64.RawURLEncoding.DecodeString(k.D)
	if err != nil {
		return nil, errors.New("oauth: the device key is not base64url")
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	if err != nil {
		return nil, errors.New("oauth: the device key is not a P-256 scalar")
	}
	return priv, nil
}

// randomJTI is a fresh proof identifier.
func RandomJTI() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return b64(b), nil
}
