package providers

import (
	"context"
	"time"

	"github.com/goravel/framework/contracts/foundation"
	"github.com/goravel/framework/contracts/log"

	"rllmx/app/platform/network"
	"rllmx/app/store/data"
)

// agentVersionTimeout bounds the whole refresh, so the start-up pass that runs
// it once never waits long on an unreachable registry.
const agentVersionTimeout = 4 * time.Second

// agentVersionJob refreshes every agent CLI fingerprint from the npm registry.
// It resolves the server pieces when it runs: the data provider registers its
// jobs before the server provider is built, and the store is only needed on a
// run.
func agentVersionJob(app foundation.Application, l log.Log, cron string) data.Job {
	return data.Job{
		Name: "agent-version", Cron: cron, Offset: time.Minute,
		// Each instance keeps its own copy in memory, so a second instance of a
		// shared database must refresh its own even with the upkeep switched off.
		PerInstance: true,
		Run: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, agentVersionTimeout)
			defer cancel()
			h := HTTPOf(app)
			client := network.NewClient(network.Options{
				ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: 3,
				Allow: h.Upstream.Allow, BodyCap: -1, Curves: h.Upstream.Curves,
			})
			changes := h.Agents.Refresh(ctx, client)
			changed, failed := 0, 0
			for _, c := range changes {
				switch {
				case c.Err != nil:
					failed++
					l.Warningf("agent version product=%s failed: %v", c.Name, c.Err)
				case c.To != c.From:
					changed++
					l.Infof("agent version product=%s from=%s to=%s", c.Name, c.From, c.To)
				}
			}
			l.Infof("agent version refreshed products=%d changed=%d failed=%d", len(changes), changed, failed)
			return nil
		},
	}
}
