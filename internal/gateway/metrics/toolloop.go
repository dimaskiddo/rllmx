package metrics

import (
	"slices"
	"strconv"
	"sync"
)

// The tool-loop interventions the registry counts. The label values are fixed,
// so the series count is bounded by these lists and never by a client.
var (
	loopModes = [...]string{"nudge", "block"}
	loopKinds = [...]string{"repeat", "cycle"}
)

// loopCounts holds the interventions. It has its own lock so the request path
// never waits on the usage counters.
type loopCounts struct {
	mu sync.Mutex
	n  map[[2]string]uint64
}

func (l *loopCounts) add(mode, kind string) {
	if !slices.Contains(loopModes[:], mode) || !slices.Contains(loopKinds[:], kind) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n == nil {
		l.n = map[[2]string]uint64{}
	}
	l.n[[2]string{mode, kind}]++
}

// ToolLoop counts one intervention against a stalled tool loop. Nil-safe: a
// process with no registry counts nothing.
func (r *Registry) ToolLoop(mode, kind string) {
	if r == nil {
		return
	}
	r.loops.add(mode, kind)
}

// writeLoops writes the family with every mode and kind, at zero until it
// happens, so a rate() over a fresh process has a series to read.
func (r *Registry) writeLoops(out *writer) {
	l := &r.loops
	l.mu.Lock()
	samples := make([]sample, 0, len(loopModes)*len(loopKinds))
	for _, mode := range loopModes {
		for _, kind := range loopKinds {
			samples = append(samples, sample{
				labels: pair("mode", mode) + pair("kind", kind),
				value:  strconv.FormatUint(l.n[[2]string{mode, kind}], 10),
			})
		}
	}
	l.mu.Unlock()
	out.family("rllmx_tool_loop_interventions", "counter", "Stalled tool-loop interventions by mode (nudge, block) and kind (repeat, cycle).", samples)
}
