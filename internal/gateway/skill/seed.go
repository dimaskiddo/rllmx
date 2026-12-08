package skill

import (
	"context"
	"fmt"

	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// SeedDefaults writes the manifest's switch for a built-in that asks to be on
// and that nothing has stored yet. A stored value, from this router or from a
// database first opened by the reference, is kept.
func SeedDefaults(ctx context.Context, reg *Registry, st *repository.Store) ([]string, error) {
	if reg == nil || st == nil {
		return nil, nil
	}
	doc, err := st.Settings().Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("skill: read settings: %w", err)
	}
	var ids []string
	patch := map[string]string{}
	for _, m := range reg.List() {
		if m.Source != "" || !m.DefaultEnabled {
			continue
		}
		if _, ok := doc.GetRaw(m.ID + "Enabled"); ok {
			continue
		}
		// The switch ranks a legacy key above the manifest, so a stored legacy
		// value wins here too; the seed may not outrank it.
		if m.LegacyEnabledKey != "" {
			if _, ok := doc.GetRaw(m.LegacyEnabledKey); ok {
				continue
			}
		}
		patch[m.ID+"Enabled"] = "true"
		ids = append(ids, m.ID)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if err := st.Settings().Patch(ctx, patch); err != nil {
		return nil, fmt.Errorf("skill: enable a default-on skill: %w", err)
	}
	return ids, nil
}
