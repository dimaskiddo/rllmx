package settings

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pki is a throwaway certificate authority and what it signed, written to disk
// the way an operator would hand them over.
type pki struct {
	dir            string
	caFile         string
	serverCert     tls.Certificate
	clientCertFile string
	clientKeyFile  string
	otherCAFile    string
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func sign(t *testing.T, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, tmpl *x509.Certificate, key *ecdsa.PrivateKey) (*x509.Certificate, []byte) {
	t.Helper()
	signer, signKey := parent, parentKey
	if parent == nil {
		signer, signKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func keyPEM(t *testing.T, k *ecdsa.PrivateKey) []byte {
	t.Helper()
	b, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b})
}

func write(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func newPKI(t *testing.T) *pki {
	t.Helper()
	dir := t.TempDir()
	caKey := newKey(t)
	ca, caPEM := sign(t, nil, nil, &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, caKey)

	srvKey := newKey(t)
	_, srvPEM := sign(t, ca, caKey, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "redis.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"redis.test"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, srvKey)
	serverCert, err := tls.X509KeyPair(srvPEM, keyPEM(t, srvKey))
	if err != nil {
		t.Fatal(err)
	}

	cliKey := newKey(t)
	_, cliPEM := sign(t, ca, caKey, &x509.Certificate{
		SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "client"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, cliKey)

	otherKey := newKey(t)
	_, otherPEM := sign(t, nil, nil, &x509.Certificate{
		SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "another ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, otherKey)

	return &pki{
		dir: dir, caFile: write(t, dir, "ca.pem", caPEM), serverCert: serverCert,
		clientCertFile: write(t, dir, "client.pem", cliPEM), clientKeyFile: write(t, dir, "client.key", keyPEM(t, cliKey)),
		otherCAFile: write(t, dir, "other-ca.pem", otherPEM),
	}
}

func tlsValues(over map[string]any) map[string]any {
	m := map[string]any{
		"database.redis.default.host":            "redis.test",
		"database.redis.default.tls_enabled":     true,
		"database.redis.default.tls_ca_file":     "",
		"database.redis.default.tls_cert_file":   "",
		"database.redis.default.tls_key_file":    "",
		"database.redis.default.tls_server_name": "",
	}
	for k, v := range over {
		m[k] = v
	}
	return m
}

// serve answers TLS handshakes on a local port and reports each outcome, so the
// test sees what a server would: a verified peer, or a refusal.
func serve(t *testing.T, p *pki, requireClient bool) (addr string, results chan error) {
	t.Helper()
	cfg := &tls.Config{Certificates: []tls.Certificate{p.serverCert}, MinVersion: tls.VersionTLS12}
	if requireClient {
		pool := x509.NewCertPool()
		raw, _ := os.ReadFile(p.caFile)
		pool.AppendCertsFromPEM(raw)
		cfg.ClientCAs, cfg.ClientAuth = pool, tls.RequireAndVerifyClientCert
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	results = make(chan error, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				results <- c.(*tls.Conn).Handshake()
			}()
		}
	}()
	return ln.Addr().String(), results
}

func dial(t *testing.T, addr string, cfg *tls.Config) error {
	t.Helper()
	d := &net.Dialer{Timeout: 3 * time.Second}
	c, err := tls.DialWithDialer(d, "tcp", addr, cfg)
	if err != nil {
		return err
	}
	// TLS 1.3 reports a client-certificate refusal on the first read, not the dial.
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	_, err = c.Read(make([]byte, 1))
	c.Close()
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return nil
	}
	if err != nil && strings.Contains(err.Error(), "EOF") {
		return nil
	}
	return err
}

func TestRedisTLSIsOffByDefaultAndSaysNothing(t *testing.T) {
	c, err := LoadCache(cacheValues(map[string]any{"database.redis.default.host": "127.0.0.1"}))
	if err != nil || c.TLS != nil {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestATLSConnectionVerifiesTheServerAgainstTheConfiguredCA(t *testing.T) {
	p := newPKI(t)
	addr, results := serve(t, p, false)
	c, err := LoadCache(cacheValues(tlsValues(map[string]any{"database.redis.default.tls_ca_file": p.caFile})))
	if err != nil {
		t.Fatal(err)
	}
	if c.TLS == nil || c.TLS.MinVersion < tls.VersionTLS12 || c.TLS.InsecureSkipVerify {
		t.Fatalf("%+v", c.TLS)
	}
	if len(c.Warnings) != 0 {
		t.Fatalf("an encrypted connection still warned: %v", c.Warnings)
	}
	if err := dial(t, addr, c.TLS); err != nil {
		t.Fatalf("the right CA and name were refused: %v", err)
	}
	if err := <-results; err != nil {
		t.Fatalf("the server saw %v", err)
	}
}

func TestATLSConnectionRefusesAnUnknownCA(t *testing.T) {
	p := newPKI(t)
	addr, _ := serve(t, p, false)
	c, err := LoadCache(cacheValues(tlsValues(map[string]any{"database.redis.default.tls_ca_file": p.otherCAFile})))
	if err != nil {
		t.Fatal(err)
	}
	if err := dial(t, addr, c.TLS); err == nil {
		t.Fatal("a server signed by another CA was trusted")
	}
}

func TestATLSConnectionRefusesAWrongServerName(t *testing.T) {
	p := newPKI(t)
	addr, _ := serve(t, p, false)
	c, err := LoadCache(cacheValues(tlsValues(map[string]any{
		"database.redis.default.host":            "not-the-certificate.test",
		"database.redis.default.tls_ca_file":     p.caFile,
		"database.redis.default.tls_server_name": "",
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := dial(t, addr, c.TLS); err == nil {
		t.Fatal("a certificate for another name was accepted")
	}
	c, err = LoadCache(cacheValues(tlsValues(map[string]any{
		"database.redis.default.host":            "not-the-certificate.test",
		"database.redis.default.tls_ca_file":     p.caFile,
		"database.redis.default.tls_server_name": "redis.test",
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := dial(t, addr, c.TLS); err != nil {
		t.Fatalf("an explicit server name was refused: %v", err)
	}
}

func TestAServerThatAsksForAClientCertificateGetsOneWhenConfigured(t *testing.T) {
	p := newPKI(t)
	addr, _ := serve(t, p, true)
	without, err := LoadCache(cacheValues(tlsValues(map[string]any{"database.redis.default.tls_ca_file": p.caFile})))
	if err != nil {
		t.Fatal(err)
	}
	if err := dial(t, addr, without.TLS); err == nil {
		t.Fatal("a client with no certificate was admitted by a server that requires one")
	}
	with, err := LoadCache(cacheValues(tlsValues(map[string]any{
		"database.redis.default.tls_ca_file":   p.caFile,
		"database.redis.default.tls_cert_file": p.clientCertFile,
		"database.redis.default.tls_key_file":  p.clientKeyFile,
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := dial(t, addr, with.TLS); err != nil {
		t.Fatalf("the configured client certificate was refused: %v", err)
	}
}

func TestBadTLSSettingsStopTheStartWithoutRepeatingAValue(t *testing.T) {
	p := newPKI(t)
	junk := write(t, p.dir, "junk.pem", []byte("not a certificate"))
	huge := write(t, p.dir, "huge.pem", make([]byte, maxTLSFile+1))
	cases := []struct {
		name string
		over map[string]any
		want string
	}{
		{"a typo is not off", map[string]any{"database.redis.default.tls_enabled": "ture"}, "REDIS_TLS"},
		{"a missing CA file", map[string]any{"database.redis.default.tls_ca_file": filepath.Join(p.dir, "missing.pem")}, "REDIS_TLS_CA_FILE"},
		{"a CA file with no certificate", map[string]any{"database.redis.default.tls_ca_file": junk}, "REDIS_TLS_CA_FILE"},
		{"a huge CA file", map[string]any{"database.redis.default.tls_ca_file": huge}, "REDIS_TLS_CA_FILE"},
		{"a certificate without its key", map[string]any{"database.redis.default.tls_cert_file": p.clientCertFile}, "set both or neither"},
		{"a key without its certificate", map[string]any{"database.redis.default.tls_key_file": p.clientKeyFile}, "set both or neither"},
		{"a key that is not the certificate's", map[string]any{"database.redis.default.tls_cert_file": p.clientCertFile, "database.redis.default.tls_key_file": junk}, "key pair"},
		{"a server name with a space", map[string]any{"database.redis.default.tls_server_name": "a b"}, "REDIS_TLS_SERVER_NAME"},
		{"a file option with TLS off", map[string]any{"database.redis.default.tls_enabled": false, "database.redis.default.tls_ca_file": p.caFile}, "is not true"},
	}
	for _, tc := range cases {
		_, err := LoadCache(cacheValues(tlsValues(tc.over)))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
			continue
		}
		for _, leak := range []string{p.dir, "ture", "a b", "not a certificate"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: the message repeats %q: %v", tc.name, leak, err)
			}
		}
	}
}

func TestOnlyAPlainNonLoopbackConnectionWarns(t *testing.T) {
	plain, err := LoadCache(cacheValues(map[string]any{"database.redis.default.host": "cache.example.com"}))
	if err != nil || len(plain.Warnings) != 1 || !strings.Contains(plain.Warnings[0], "REDIS_TLS") {
		t.Fatalf("%v %+v", err, plain)
	}
	enc, err := LoadCache(cacheValues(tlsValues(map[string]any{"database.redis.default.host": "cache.example.com"})))
	if err != nil || len(enc.Warnings) != 0 {
		t.Fatalf("an encrypted connection warned: %v %+v", err, enc)
	}
}
