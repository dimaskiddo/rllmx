package account_test

import (
	"context"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/command/account"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func TestPasswordResetStoresAHashAndBumpsTheEpoch(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	ctx := context.Background()
	before, _ := r.St.Settings().Effective(ctx)
	beforeHash, _ := before.GetString("password")

	c := &cli.AuthConsole{Secrets: []string{"a-known-password", "a-much-better-passphrase", "a-much-better-passphrase"}}
	if err := (&account.PasswordReset{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	after, _ := r.St.Settings().Effective(ctx)
	afterHash, _ := after.GetString("password")
	if afterHash == beforeHash || afterHash != "hashed:a-much-better-passphrase" {
		t.Fatalf("hash %q", afterHash)
	}
	epoch, found, err := r.St.KV().Get(ctx, auth.ScopeSession, auth.EpochKey)
	if err != nil || !found || epoch == "0" {
		t.Fatalf("epoch %q found=%v err=%v", epoch, found, err)
	}
}

func TestPasswordResetJudgesTheNewPassword(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	for _, bad := range []string{"123456", "short"} {
		c := &cli.AuthConsole{Secrets: []string{"a-known-password", bad, bad}}
		if err := (&account.PasswordReset{R: r.Runtime()}).Run(c); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPasswordResetRefusesATypo(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	c := &cli.AuthConsole{Secrets: []string{"a-known-password", "a-much-better-passphrase", "a-much-better-passphras"}}
	if err := (&account.PasswordReset{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("two different passwords were accepted")
	}
}
