package catalog

import (
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// MaxSyncedModels bounds one saved list: it is read on every model listing.
const MaxSyncedModels = 5000

// SyncedList is the kv value of one provider's synced model ids, in the
// reference's shape so either program reads the other's list.
type SyncedList struct {
	Provider string `json:"provider"`
	Models   []struct {
		ID string `json:"id"`
	} `json:"models"`
	SyncedAt int64 `json:"syncedAt"`
}

// NewSyncedList keeps the non-empty, distinct ids in order, up to MaxSyncedModels.
func NewSyncedList(provider string, ids []string, now time.Time) SyncedList {
	l := SyncedList{Provider: provider, SyncedAt: now.UnixMilli()}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] || len(l.Models) >= MaxSyncedModels {
			continue
		}
		seen[id] = true
		l.Models = append(l.Models, struct {
			ID string `json:"id"`
		}{ID: id})
	}
	return l
}

// syncedIDs are the ids a saved value names for provider; an unreadable value or
// one saved for another provider names none.
func syncedIDs(raw, provider string) []string {
	var l SyncedList
	if codec.Unmarshal([]byte(raw), &l) != nil || l.Provider != provider {
		return nil
	}
	ids := make([]string, 0, len(l.Models))
	for _, m := range l.Models {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return ids
}
