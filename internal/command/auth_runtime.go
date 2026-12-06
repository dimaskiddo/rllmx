package command

import (
	"context"
	"errors"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/store/data"
)

// errNoTerminal and errWrongPassword are the two refusals the auth commands
// share. Neither repeats a value.
var (
	errNoTerminal = func(noun string) error {
		return errors.New(noun + " needs a terminal to ask for the dashboard password")
	}
	errWrongPassword = errors.New("wrong password")
)

// PasswordAttempts is how many tries a command gives for the dashboard
// password before it refuses the run.
const PasswordAttempts = 3

// PasswordPause is how long a command waits after a wrong password, so a wrong
// answer costs more than a correct one.
const PasswordPause = 2 * time.Second

// AuthRuntime is what the commands that prove the dashboard password need.
// Open reads the store the way the server does; Hash is the bcrypt
// hasher; Now and Sleep let a test run without waiting.
type AuthRuntime struct {
	Open  func(ctx context.Context) (*Handle, error)
	Hash  func() auth.Hasher
	Now   func() time.Time
	Sleep func(time.Duration)
	R     *DatabaseRuntime
}

// NewAuthRuntime builds the runtime the auth commands share.
func NewAuthRuntime(r *DatabaseRuntime, hasher func() auth.Hasher) *AuthRuntime {
	return &AuthRuntime{
		Open: func(ctx context.Context) (*Handle, error) { return r.Open(ctx, data.ModeWrite) },
		Hash: hasher, Now: time.Now, Sleep: time.Sleep, R: r,
	}
}

// Passwords builds the checker over the hasher and AUTH_INITIAL_PASSWORD, which
// the runtime reads from the config the db commands already carry.
func (a *AuthRuntime) Passwords() auth.Passwords {
	return auth.NewPasswords(a.Hash(), a.R.Deps().Config.Auth.InitialPassword)
}

// OpenVerified opens the store and proves the dashboard password, so a command
// that reads or changes credentials starts from one place. reason names the
// command in the refusals. It returns the open store, or the error that stopped
// the command.
func (a *AuthRuntime) OpenVerified(ctx Console, reason string) (*Handle, error) {
	h, err := a.Open(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := a.Verify(ctx, h, reason); err != nil {
		return nil, err
	}
	return h, nil
}

// Verify prompts for the dashboard password and reports whether it matched. A
// false answer always comes with the reason as an error: an empty answer never
// passes, and a missing terminal refuses, because the prompt reads standard
// input.
func (a *AuthRuntime) Verify(ctx Console, store *Handle, reason string) (bool, error) {
	if !a.R.Terminal() {
		return false, errNoTerminal(reason)
	}
	st, err := store.Store.Settings().Effective(ctx)
	if err != nil {
		return false, err
	}
	stored, _ := st.GetString("password")
	pass := a.Passwords()

	for attempt := 1; attempt <= PasswordAttempts; attempt++ {
		answer, err := ctx.Secret("Dashboard password")
		if err != nil {
			return false, err
		}
		if answer == "" {
			return false, errNoTerminal(reason)
		}
		if pass.Check(stored, answer) {
			return true, nil
		}
		if attempt < PasswordAttempts {
			ctx.Warning("Wrong password")
			a.Sleep(PasswordPause)
		}
	}
	return false, errWrongPassword
}
