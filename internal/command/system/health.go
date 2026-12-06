package system

import (
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// Health asks the local server's health route. It exits 0 only when the answer
// is 200 with {"ok":true}, so a container health check can use it.
type Health struct {
	// Settings loads the server settings, which name the address to ask.
	Settings func() (*settings.Server, error)
}

func (r *Health) Run(ctx command.Console) error {
	s, err := r.Settings()
	if err != nil {
		return err
	}
	if err := server.Probe(ctx, server.HealthTargetOf(s)); err != nil {
		return err
	}
	ctx.Line("ok")
	return nil
}
