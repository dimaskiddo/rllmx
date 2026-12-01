package skill

import "slices"

// ECCOptions is the imported catalog router's switch and bounds.
type ECCOptions struct {
	Enabled    bool
	Confidence float64
	MaxSkills  int
	// Allow says whether one catalog skill may be injected. Nil allows all. It
	// runs before the count cut, so a switched-off skill never takes a slot.
	Allow func(Manifest) bool
}

// ClassifyECC scores the query against the imported catalog. A zero confidence
// is the default threshold; a count outside one to five is clamped, so a bad
// settings value cannot inject the whole catalog.
func ClassifyECC(reg *Registry, query string, o ECCOptions) []Match {
	if reg == nil || !o.Enabled {
		return nil
	}
	floor := o.Confidence
	if floor <= 0 || floor > 1 {
		floor = DefaultThreshold
	}
	count := o.MaxSkills
	if count <= 0 {
		count = 1
	}
	count = min(count, 5)
	out := reg.eccIndex().Score(query, floor)
	if o.Allow != nil {
		out = slices.DeleteFunc(out, func(m Match) bool {
			e, ok := reg.Find(m.ID)
			return !ok || !o.Allow(e)
		})
	}
	if len(out) > count {
		out = out[:count]
	}
	return out
}
