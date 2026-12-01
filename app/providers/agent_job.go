package providers

import (
	"context"
	"fmt"
	"time"

	"github.com/goravel/framework/contracts/foundation"
	"github.com/goravel/framework/contracts/log"

	"rllmx/app/llm/upstream"
	"rllmx/app/platform/network"
	"rllmx/app/store/data"
)

// agentVersionTimeout bounds the whole refresh (the npm probes and the Edge
// release feed), so the start-up pass that runs it once never waits long on an
// unreachable host.
const agentVersionTimeout = 8 * time.Second

// agentVersionJob refreshes every agent CLI fingerprint from the npm registry
// and the browser identity this router shows anything that is not an LLM
// provider. It resolves the server pieces when it runs: the data provider
// registers its jobs before the server provider is built, and the store is only
// needed on a run.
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
			// The curve pin shapes a provider fingerprint. These hosts are read as
			// a browser, and one of them refuses a hello that offers only x25519.
			client := network.NewClient(network.Options{
				ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: 3,
				Allow: h.Upstream.Allow, BodyCap: -1,
			})
			// The browser identity goes first, so the probes below carry the
			// release this run just claimed.
			from, to, edgeErr := network.RefreshEdge(ctx, client)
			if edgeErr != nil {
				l.Warningf("edge user agent refresh failed: %v", edgeErr)
			} else if to != from {
				l.Infof("edge user agent from=%s to=%s", from, to)
			}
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
			return agentRunError(edgeErr, changes)
		},
	}
}

// agentRunError is the run's outcome for the job's status: it fails when the
// Edge read failed or no product got an answer. One product failing among
// others is logged, and the next run tries it again.
func agentRunError(edge error, changes []upstream.Change) error {
	if edge != nil {
		return fmt.Errorf("agent-version: refresh the browser release: %w", edge)
	}
	if len(changes) == 0 {
		return nil
	}
	for _, c := range changes {
		if c.Err == nil {
			return nil
		}
	}
	return fmt.Errorf("agent-version: no product answered: %w", changes[0].Err)
}
