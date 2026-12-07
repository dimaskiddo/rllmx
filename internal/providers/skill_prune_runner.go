package providers

import (
	"context"
	"errors"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

// skillPruneRunner removes the stored settings of skills the registry no longer
// holds once, when the stores are open. Running it at every start means a
// release that changes the built-ins cleans up the switches it retired.
type skillPruneRunner struct {
	app    *App
	reg    *skill.Registry
	log    redactor.Log
	ctx    context.Context
	cancel context.CancelFunc
	life   runGuard
}

func newSkillPruneRunner(app *App, h *HTTP) *skillPruneRunner {
	ctx, cancel := context.WithCancel(app.Context())
	return &skillPruneRunner{app: app, reg: h.Skills, log: app.Log, ctx: ctx, cancel: cancel}
}

// Run prunes once and returns: nothing waits on it, and no request reads the
// ledger.
func (r *skillPruneRunner) Run() error {
	defer r.life.enter()()
	if !r.app.Data().Gate.Wait(r.ctx) {
		return nil
	}
	store := r.app.Data().Runner.Store()
	if store == nil || r.reg == nil {
		return nil
	}
	removed, err := skill.Prune(r.ctx, r.reg, store)
	if err != nil {
		if r.log == nil {
			return nil
		}
		if errors.Is(err, skill.ErrSkillsMissing) {
			r.log.Warnf("skills: settings cleanup skipped, the skills folder is missing: %v", err)
			return nil
		}
		if errors.Is(err, skill.ErrSkillsUnreadable) {
			r.log.Warnf("skills: settings cleanup skipped while a skill folder does not load: %s", strings.Join(r.reg.Problems(), "; "))
			return nil
		}
		r.log.Warnf("skills: removing the settings of removed skills failed: %v", err)
		return nil
	}
	if len(removed) > 0 && r.log != nil {
		r.log.Infof("skills: removed the settings of skills no longer installed: %s", strings.Join(removed, ", "))
	}
	return nil
}

func (r *skillPruneRunner) Shutdown() error {
	r.cancel()
	r.life.wait(runnerGrace)
	return nil
}
