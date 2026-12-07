package skill

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// ErrSkillsUnreadable reports a folder that failed to load, so an installed
// skill could look gone and its settings keys would be removed.
var ErrSkillsUnreadable = errors.New("skill: a skill folder does not load")

// ErrSkillsMissing reports a skills folder that is absent while the ledger
// names skills nothing installed holds, so they could be on a volume that did not
// mount rather than removed.
var ErrSkillsMissing = errors.New("skill: the skills folder is missing")

// reSweptKey matches a settings key shaped like a skill's own whose id holds a
// hyphen. No fixed setting uses one: the reference's keys are camelCase and the
// catalog router's carry no hyphen, so the sweep can never reach them.
var reSweptKey = regexp.MustCompile(`^([a-z0-9][a-z0-9_]*-[a-z0-9_-]*?)(Enabled|RoutingMode|_[A-Za-z0-9_]+)$`)

// Prune removes the settings keys of skills the registry no longer holds and
// returns what it removed. A key is found through the ledger of the keys each
// installed skill owned at the last start, and, for keys older than the ledger,
// through a hyphenated id nothing installed holds. It changes nothing while a
// folder fails to load or while the skills folder is missing and the ledger
// names a skill nothing installed holds.
func Prune(ctx context.Context, reg *Registry, st *repository.Store) ([]string, error) {
	if reg == nil || st == nil {
		return nil, nil
	}
	if problems := reg.Problems(); len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrSkillsUnreadable, problems[0])
	}
	owned := map[string]bool{}
	installed := map[string][]string{}
	for _, m := range reg.List() {
		installed[m.ID] = m.SettingKeys()
		for _, key := range installed[m.ID] {
			owned[key] = true
		}
	}
	recorded, err := st.KV().List(ctx, repository.ScopeSkillKeys)
	if err != nil {
		return nil, fmt.Errorf("skill: read the settings ledger: %w", err)
	}
	if reg.DirMissing() {
		for id := range recorded {
			if _, ok := installed[id]; !ok {
				return nil, fmt.Errorf("%w: the ledger still names %q", ErrSkillsMissing, id)
			}
		}
	}
	dead := map[string]bool{}
	var stale []string
	for id, raw := range recorded {
		if _, ok := installed[id]; ok {
			continue
		}
		var keys []string
		if err := codec.Unmarshal([]byte(raw), &keys); err != nil {
			// Fail open: a damaged ledger row deletes nothing and stays for an
			// operator to look at.
			continue
		}
		stale = append(stale, id)
		for _, key := range keys {
			dead[key] = true
		}
	}
	doc, err := st.Settings().Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("skill: read settings: %w", err)
	}
	for _, key := range doc.Keys() {
		m := reSweptKey.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		if _, ok := installed[m[1]]; !ok {
			dead[key] = true
		}
	}
	// A shared legacy key or a reinstalled id can name a key an installed skill
	// still reads, so the installed set has the last word. A key the product
	// itself reads is never a skill's to lose, whatever a ledger row says.
	for key := range dead {
		if owned[key] || repository.IsFixedSetting(key) {
			delete(dead, key)
		}
	}

	removed, err := st.Settings().Delete(ctx, slices.Sorted(maps.Keys(dead)))
	if err != nil {
		return nil, fmt.Errorf("skill: remove settings: %w", err)
	}
	// The ledger is trimmed after the keys, so a failed delete is retried from
	// the row it names rather than forgotten.
	for _, id := range stale {
		if err := st.KV().Delete(ctx, repository.ScopeSkillKeys, id); err != nil {
			return removed, fmt.Errorf("skill: trim the settings ledger: %w", err)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(installed)) {
		raw, err := codec.Marshal(installed[id])
		if err != nil {
			return removed, fmt.Errorf("skill: encode the settings ledger: %w", err)
		}
		if prev, ok := recorded[id]; ok && prev == string(raw) {
			continue
		}
		if err := st.KV().Set(ctx, repository.ScopeSkillKeys, id, string(raw)); err != nil {
			return removed, fmt.Errorf("skill: write the settings ledger: %w", err)
		}
	}
	return removed, nil
}
