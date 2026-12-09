package providers

import (
	"context"
	"errors"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// skillStartRunner runs the skills start pass once, when the stores are open:
// it writes the manifest default for a built-in nothing has switched yet, then
// removes the stored settings of skills the registry no longer holds. Running
// it at every start means a release that adds a built-in enables it, and one
// that retires a skill cleans up the switches it left behind.
type skillStartRunner struct {
	app    *App
	reg    *skill.Registry
	log    redactor.Log
	ctx    context.Context
	cancel context.CancelFunc
	life   runGuard
}

func newSkillStartRunner(app *App, h *HTTP) *skillStartRunner {
	ctx, cancel := context.WithCancel(app.Context())
	return &skillStartRunner{app: app, reg: h.Skills, log: app.Log, ctx: ctx, cancel: cancel}
}

// Run seeds and prunes once and returns: nothing waits on it, and no request
// reads the ledger.
func (r *skillStartRunner) Run() error {
	defer r.life.enter()()
	if !r.app.Data().Gate.Wait(r.ctx) {
		return nil
	}
	store := r.app.Data().Runner.Store()
	if store == nil || r.reg == nil {
		return nil
	}
	r.pass(store)
	return nil
}

// pass seeds and prunes under the skills write lock, so a Studio write that
// lands during the start cannot be half-read.
func (r *skillStartRunner) pass(store *repository.Store) {
	r.reg.Lock()
	defer r.reg.Unlock()
	seeded, err := skill.SeedDefaults(r.ctx, r.reg, store)
	if err != nil {
		if r.log != nil {
			r.log.Warnf("skills: enabling a default-on skill failed: %v", err)
		}
	} else if len(seeded) > 0 && r.log != nil {
		r.log.Infof("skills: enabled by default: %s", strings.Join(seeded, ", "))
	}
	removed, err := skill.Prune(r.ctx, r.reg, store)
	if err != nil {
		if r.log == nil {
			return
		}
		if errors.Is(err, skill.ErrSkillsMissing) {
			r.log.Warnf("skills: settings cleanup skipped, the skills folder is missing: %v", err)
			return
		}
		if errors.Is(err, skill.ErrSkillsUnreadable) {
			r.log.Warnf("skills: settings cleanup skipped while a skill folder does not load: %s", strings.Join(r.reg.Problems(), "; "))
			return
		}
		r.log.Warnf("skills: removing the settings of removed skills failed: %v", err)
		return
	}
	if len(removed) > 0 && r.log != nil {
		r.log.Infof("skills: removed the settings of skills no longer installed: %s", strings.Join(removed, ", "))
	}
}

func (r *skillStartRunner) Shutdown() error {
	r.cancel()
	r.life.wait(runnerGrace)
	return nil
}
