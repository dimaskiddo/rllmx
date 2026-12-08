package skill

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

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
// through a hyphenated id nothing installed holds. It removes only keys spelled
// from the gone skill's id, never a legacy key it shared, and it changes nothing
// while a folder fails to load. While the skills folder is missing it sweeps
// nothing and stops at a ledger row for a skill nothing installed holds.
func Prune(ctx context.Context, reg *Registry, st *repository.Store) ([]string, error) {
	if reg == nil || st == nil {
		return nil, nil
	}
	recorded, err := st.KV().List(ctx, repository.ScopeSkillKeys)
	if err != nil {
		return nil, fmt.Errorf("skill: read the settings ledger: %w", err)
	}
	doc, err := st.Settings().Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("skill: read settings: %w", err)
	}
	// The installed set is read after the settings, from the folder itself: a
	// skill saved while this ran has its keys in the row, so it must be in the set.
	reg.Invalidate()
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
	missing := reg.DirMissing()
	if missing {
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
			// A legacy key is shared by definition, so a ledger row names only the
			// keys the skill's own id spells.
			if ownKey(id, key) {
				dead[key] = true
			}
		}
	}
	// Without the folder every custom skill looks gone, so nothing is swept.
	if !missing {
		for _, key := range doc.Keys() {
			m := reSweptKey.FindStringSubmatch(key)
			if m == nil {
				continue
			}
			if _, ok := installed[m[1]]; !ok {
				dead[key] = true
			}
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
		if err := recordKeys(ctx, st, id, installed[id], recorded[id]); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// recordKeys writes one skill's ledger row unless prev already holds it.
func recordKeys(ctx context.Context, st *repository.Store, id string, keys []string, prev string) error {
	raw, err := codec.Marshal(keys)
	if err != nil {
		return fmt.Errorf("skill: encode the settings ledger: %w", err)
	}
	if prev == string(raw) {
		return nil
	}
	if err := st.KV().Set(ctx, repository.ScopeSkillKeys, id, string(raw)); err != nil {
		return fmt.Errorf("skill: write the settings ledger: %w", err)
	}
	return nil
}

// Record writes a skill's ledger row ahead of its folder's removal, so a delete
// that stops halfway leaves the row the start pass finishes from.
func Record(ctx context.Context, st *repository.Store, m Manifest) error {
	if st == nil {
		return nil
	}
	prev, _, err := st.KV().Get(ctx, repository.ScopeSkillKeys, m.ID)
	if err != nil {
		return fmt.Errorf("skill: read the settings ledger: %w", err)
	}
	return recordKeys(ctx, st, m.ID, m.SettingKeys(), prev)
}

// Forget removes the settings keys and the ledger row of a skill whose folder
// was just deleted, so a skill later created under the same id starts from its
// manifest and not from the old switch. It removes what Prune would at the next
// start: only keys spelled from the skill's own id, never one an installed skill
// or the product reads. It changes nothing while the id is still installed.
func Forget(ctx context.Context, reg *Registry, st *repository.Store, m Manifest) ([]string, error) {
	if reg == nil || st == nil {
		return nil, nil
	}
	reg.Invalidate()
	owned := map[string]bool{}
	for _, other := range reg.List() {
		if other.ID == m.ID {
			return nil, nil
		}
		for _, key := range other.SettingKeys() {
			owned[key] = true
		}
	}
	keys := m.SettingKeys()
	if raw, ok, err := st.KV().Get(ctx, repository.ScopeSkillKeys, m.ID); err != nil {
		return nil, fmt.Errorf("skill: read the settings ledger: %w", err)
	} else if ok {
		var recorded []string
		// A damaged row adds nothing: the manifest's own keys still go.
		if codec.Unmarshal([]byte(raw), &recorded) == nil {
			keys = append(keys, recorded...)
		}
	}
	dead := map[string]bool{}
	for _, key := range keys {
		if ownKey(m.ID, key) && !owned[key] && !repository.IsFixedSetting(key) {
			dead[key] = true
		}
	}
	removed, err := st.Settings().Delete(ctx, slices.Sorted(maps.Keys(dead)))
	if err != nil {
		return nil, fmt.Errorf("skill: remove settings: %w", err)
	}
	// The row goes after the keys, so a failed delete is retried at start.
	if err := st.KV().Delete(ctx, repository.ScopeSkillKeys, m.ID); err != nil {
		return removed, fmt.Errorf("skill: trim the settings ledger: %w", err)
	}
	return removed, nil
}

// ownKey reports a settings key spelled from the skill's own id: its switch, its
// routing mode or one of its default field keys.
func ownKey(id, key string) bool {
	return key == id+"Enabled" || key == id+"RoutingMode" || strings.HasPrefix(key, id+"_")
}
