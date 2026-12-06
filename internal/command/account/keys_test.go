package account_test

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/command/account"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func TestKeysCreatePrintsTheKeyOnceAndStoresItActive(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	machine := identity.NewMachine("")
	if _, err := machine.Ensure(r.Dir); err != nil {
		t.Fatal(err)
	}

	c := &cli.AuthConsole{Opts: map[string]string{"name": "ci"}, Secrets: []string{"a-known-password"}}
	if err := (&account.KeysCreate{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	var printed string
	for _, line := range c.Lines {
		if strings.HasPrefix(line, "sk-") {
			printed = line
		}
	}
	if printed == "" {
		t.Fatalf("no key printed: %q", c.Lines)
	}
	if identity.NewKeys("").Classify(printed) != identity.ClassOK {
		t.Fatalf("the printed key does not classify as ok: %q", printed)
	}

	rows, err := r.St.APIKeys().List(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %d %v", len(rows), err)
	}
	if rows[0].Key != printed || !rows[0].IsActive || rows[0].Name != "ci" {
		t.Fatalf("%+v", rows[0])
	}
}

func TestKeysCreateRefusesWithoutAMachineID(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	c := &cli.AuthConsole{Opts: map[string]string{"name": "ci"}, Secrets: []string{"a-known-password"}}
	err := (&account.KeysCreate{R: r.Runtime()}).Run(c)
	if err == nil || !strings.Contains(err.Error(), "machine id") {
		t.Fatalf("err %v", err)
	}
}

func TestKeysCreateRefusesABadName(t *testing.T) {
	r := cli.NewAuthRig(t)
	for _, name := range []string{"", " ", strings.Repeat("x", 65), "a\nb"} {
		c := &cli.AuthConsole{Opts: map[string]string{"name": name}, Secrets: []string{"a-known-password"}}
		if err := (&account.KeysCreate{R: r.Runtime()}).Run(c); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
}

func TestKeysCreateRefusesWithoutATerminal(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.TTY = false
	c := &cli.AuthConsole{Opts: map[string]string{"name": "ci"}, Secrets: []string{"a-known-password"}}
	err := (&account.KeysCreate{R: r.Runtime()}).Run(c)
	if err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("err %v", err)
	}
}

func TestKeysCreateRefusesTheWrongPasswordThreeTimes(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	c := &cli.AuthConsole{Opts: map[string]string{"name": "ci"}, Secrets: []string{"wrong", "wrong", "wrong"}}
	err := (&account.KeysCreate{R: r.Runtime()}).Run(c)
	if err == nil || !strings.Contains(err.Error(), "wrong password") {
		t.Fatalf("err %v", err)
	}
	if rows, _ := r.St.APIKeys().List(context.Background()); len(rows) != 0 {
		t.Fatal("a key was created after a failed verification")
	}
}

func TestKeysCreateNeverAcceptsAnEmptyAnswer(t *testing.T) {
	r := cli.NewAuthRig(t)
	c := &cli.AuthConsole{Opts: map[string]string{"name": "ci"}, Secrets: []string{""}}
	err := (&account.KeysCreate{R: r.Runtime()}).Run(c)
	if err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("err %v", err)
	}
}

func TestKeysListMasksTheKeyAndShowsTheClass(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	key, err := identity.NewKeys("").New("0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.St.APIKeys().Create(context.Background(), "ci", "0123456789abcdef", key); err != nil {
		t.Fatal(err)
	}

	c := &cli.AuthConsole{Secrets: []string{"a-known-password"}}
	if err := (&account.KeysList{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if len(c.TableRows) != 1 {
		t.Fatalf("rows %v", c.TableRows)
	}
	for _, cell := range c.TableRows[0] {
		if cell == key {
			t.Fatal("the full key was printed")
		}
	}
	if c.TableRows[0][3] != "ok" || c.TableRows[0][4] != "active" {
		t.Fatalf("row %v", c.TableRows[0])
	}
}

func TestKeysListReportsAMismatchedChecksumAndARevokedKey(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	ctx := context.Background()
	key, _ := identity.NewKeys("").New("0123456789abcdef")
	row, err := r.St.APIKeys().Create(ctx, "ci", "0123456789abcdef", key)
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := r.St.APIKeys().Update(ctx, row.ID, repository.APIKeyPatch{IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	legacy, _ := r.St.APIKeys().Create(ctx, "old", "", "sk-legacykey1")

	c := &cli.AuthConsole{Secrets: []string{"a-known-password"}}
	if err := (&account.KeysList{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if len(c.TableRows) != 2 {
		t.Fatalf("rows %v", c.TableRows)
	}
	// Two keys made in one millisecond have no stored order, so the rows are
	// found by id rather than by position.
	byID := map[string][]string{}
	for _, r := range c.TableRows {
		byID[r[0]] = r
	}
	if r := byID[row.ID]; len(r) < 5 || r[4] != "revoked" || r[3] != "ok" {
		t.Errorf("revoked key row %v", r)
	}
	if r := byID[legacy.ID]; len(r) < 5 || r[3] != "legacy" || r[4] != "active" {
		t.Errorf("legacy key row %v", r)
	}
}

func TestKeysRevokeDeactivates(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	key, _ := identity.NewKeys("").New("0123456789abcdef")
	row, err := r.St.APIKeys().Create(context.Background(), "ci", "0123456789abcdef", key)
	if err != nil {
		t.Fatal(err)
	}

	c := &cli.AuthConsole{Opts: map[string]string{"arg0": row.ID}, Secrets: []string{"a-known-password"}}
	if err := (&account.KeysRevoke{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	got, ok, err := r.St.APIKeys().GetByID(context.Background(), row.ID)
	if err != nil || !ok || got.IsActive {
		t.Fatalf("the key is still active: %+v (%v)", got, err)
	}
}

func TestKeysRevokeNeedsAnID(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	c := &cli.AuthConsole{Opts: map[string]string{}, Secrets: []string{"a-known-password"}}
	if err := (&account.KeysRevoke{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("a revoke with no id was accepted")
	}
}
