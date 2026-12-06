package account

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// KeysCreate mints one client key bound to this machine.
type KeysCreate struct{ R *command.AuthRuntime }

func (c *KeysCreate) Run(ctx command.Console) error {
	name := strings.TrimSpace(ctx.Option("name"))
	if name == "" {
		answer, err := ctx.Ask("Key name")
		if err != nil {
			return err
		}
		name = strings.TrimSpace(answer)
	}
	if !auth.ValidName(name) {
		return errors.New("keys:create: the name must be 1 to 64 bytes with no control character")
	}

	h, err := c.R.OpenVerified(ctx, "keys:create")
	if err != nil {
		return err
	}

	cfg := c.R.R.Deps().Config
	machine := identity.NewMachine(cfg.Auth.MachineIDSalt)
	machineID, found := machine.Load(c.R.R.Deps().Config.App.DataDir)
	if !found {
		return errors.New("keys:create: no machine id; start the server once so it can create one")
	}
	key, err := identity.NewKeys(cfg.Auth.APIKeySecret).New(machineID)
	if err != nil {
		return err
	}

	row, err := h.Store.APIKeys().Create(ctx, name, machineID, key)
	if err != nil {
		return err
	}
	ctx.Line("key created: " + row.Name)
	ctx.Line(row.Key)
	ctx.Line("id: " + row.ID)
	ctx.Warning("This key is printed once; store it now.")
	return nil
}

// KeysList prints every key with a masked value and its checksum class.
type KeysList struct{ R *command.AuthRuntime }

func (c *KeysList) Run(ctx command.Console) error {
	h, err := c.R.OpenVerified(ctx, "keys:list")
	if err != nil {
		return err
	}
	rows, err := h.Store.APIKeys().List(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		ctx.Line("no keys")
		return nil
	}
	codec := identity.NewKeys(c.R.R.Deps().Config.Auth.APIKeySecret)
	table := make([][]string, 0, len(rows))
	for _, row := range rows {
		state := "active"
		if !row.IsActive {
			state = "revoked"
		}
		class := "unreadable"
		if !row.Unreadable {
			class = codec.Classify(row.Key).String()
		}
		table = append(table, []string{row.ID, row.Name, auth.MaskKey(row.Key), class, state, row.CreatedAt})
	}
	ctx.Table([]string{"id", "name", "key", "checksum", "state", "created"}, table)
	return nil
}

// KeysRevoke deactivates one key.
type KeysRevoke struct{ R *command.AuthRuntime }

func (c *KeysRevoke) Run(ctx command.Console) error {
	id := strings.TrimSpace(ctx.Argument(0))
	if id == "" {
		return errors.New("keys:revoke: an id is required")
	}
	h, err := c.R.OpenVerified(ctx, "keys:revoke")
	if err != nil {
		return err
	}
	off := false
	row, err := h.Store.APIKeys().Update(ctx, id, repository.APIKeyPatch{IsActive: &off})
	if err != nil {
		return err
	}
	ctx.Line("key revoked: " + row.Name + " (" + row.ID + ")")
	return nil
}

// PasswordReset replaces the dashboard password and ends every session.
type PasswordReset struct{ R *command.AuthRuntime }

func (c *PasswordReset) Run(ctx command.Console) error {
	h, err := c.R.OpenVerified(ctx, "password:reset")
	if err != nil {
		return err
	}

	next, err := ctx.Secret("New password")
	if err != nil {
		return err
	}
	if err := auth.Judge(next); err != nil {
		return err
	}
	again, err := ctx.Secret("Repeat the new password")
	if err != nil {
		return err
	}
	if again != next {
		return errors.New("password:reset: the two passwords differ")
	}

	hash, err := c.R.Passwords().Hash(next)
	if err != nil {
		return err
	}
	if err := h.Store.Settings().SetPasswordHash(ctx, hash); err != nil {
		return err
	}
	epoch, err := h.Store.KV().Increment(ctx, auth.ScopeSession, auth.EpochKey)
	if err != nil {
		return fmt.Errorf("password:reset: the password was stored, but the session epoch did not move: %w", err)
	}
	ctx.Line("password changed; every session ended (epoch " + fmt.Sprint(epoch) + ")")
	return nil
}
