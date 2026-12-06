package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func envFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".env")
	body := "LOG_OUTPUT=stdout\nDATA_DIR=" + t.TempDir() + "\n" + content
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadReadsTheFileIntoTheSettings(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(envFile(t, "APP_PORT=20999\nDATA_DIR="+dir+"\nJWT_SECRET="+strings.Repeat("j", 40)+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Port != 20999 || cfg.App.DataDir != dir {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.Auth.JWTSecret != strings.Repeat("j", 40) {
		t.Fatalf("jwt secret = %q", cfg.Auth.JWTSecret)
	}
	if Current() != cfg {
		t.Fatal("Current is not the configuration Load resolved")
	}
	if _, err := os.Stat(filepath.Join(dir, "db")); err != nil {
		t.Fatalf("the data folder was not prepared: %v", err)
	}
}

func TestLoadRefusesAnUnknownNameAndNamesIt(t *testing.T) {
	_, err := Load(envFile(t, "SERVER_MAX_BODY=1\n"))
	if err == nil || !strings.Contains(err.Error(), "SERVER_MAX_BODY") {
		t.Fatalf("error = %v", err)
	}
}

func TestLoadRefusesAValueThatNamesATrustBoundary(t *testing.T) {
	cases := map[string]string{
		"AUTH_CAPTCHA_PROVIDER": "recaptch",
		"SERVER_TLS_CERT_FILE":  "/etc/ssl/cert.pem",
		"DB_CONNECTION":         "mysql",
		"JWT_SECRET":            "short",
	}
	for name, value := range cases {
		_, err := Load(envFile(t, name+"="+value+"\n"))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: error = %v", name, value, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%s: the error quotes the value", name)
		}
	}
}

func TestLoadRefusesAPostgresSchemaThatIsNotAnIdentifier(t *testing.T) {
	_, err := Load(envFile(t, "DB_CONNECTION=postgres\nDB_SCHEMA=bad-name\n"))
	if err == nil || !strings.Contains(err.Error(), "DB_SCHEMA") {
		t.Fatalf("error = %v", err)
	}
}

func TestLoadKeepsTheDefaultForATuningValueOutOfRange(t *testing.T) {
	cfg, err := Load(envFile(t, "SERVER_MAX_BODY_MB=0\n"))
	if err != nil {
		t.Fatalf("a tuning value out of range stopped the start: %v", err)
	}
	if cfg.Server.MaxBodyMB != 128 {
		t.Fatalf("max body = %d", cfg.Server.MaxBodyMB)
	}
	found := false
	for _, w := range cfg.Warnings() {
		if strings.Contains(w, "SERVER_MAX_BODY_MB") && strings.Contains(w, "; using 128") {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings = %v", cfg.Warnings())
	}
}

func TestLoadRefusesADataDirectoryItCannotResolve(t *testing.T) {
	_, err := Load(envFile(t, "DATA_DIR=~someone/elsewhere\n"))
	if err == nil || !strings.Contains(err.Error(), "DATA_DIR") {
		t.Fatalf("error = %v", err)
	}
}

func TestLoadRefusesAnEnvFileWithInvalidSyntax(t *testing.T) {
	_, err := Load(envFile(t, "BROKEN='unterminated\n"))
	if err == nil || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("error = %v", err)
	}
}

func TestAMissingEnvFileLoadsTheDefaults(t *testing.T) {
	t.Setenv("LOG_OUTPUT", "stdout")
	t.Setenv("DATA_DIR", t.TempDir())
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.env"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Port != 20128 || cfg.Server.Host != "127.0.0.1" {
		t.Fatalf("cfg = %+v", cfg)
	}
}
