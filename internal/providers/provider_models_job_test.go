package providers

import (
	"context"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/catalog"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func TestTheProviderModelsJobSavesOneListPerListedProvider(t *testing.T) {
	st := store.Migrated(t)
	ctx := context.Background()
	yes := true
	for _, c := range []repository.ConnInput{
		{Provider: "minimax", AuthType: "apikey", Fields: map[string]string{"apiKey": `"k"`}, IsActive: &yes},
		{Provider: "alpha", AuthType: "apikey", Fields: map[string]string{"apiKey": `"k"`}, IsActive: &yes},
	} {
		if _, err := st.Connections().Create(ctx, c, nil); err != nil {
			t.Fatal(err)
		}
	}
	guard := &catalog.Guard{Lists: map[string]catalog.Listed{
		"minimax": func(context.Context, repository.Connection) ([]string, bool, error) {
			return []string{"m1", "m2"}, false, nil
		},
	}}
	if err := syncProviderModels(ctx, st.Store, guard, nil); err != nil {
		t.Fatal(err)
	}
	got, err := st.KV().List(ctx, repository.ScopeProviderModels)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["minimax"] == "" {
		t.Fatalf("saved %v", got)
	}
	if _, found := got["alpha"]; found {
		t.Fatal("a provider with no lister was saved")
	}
}

func TestAFailedProviderListKeepsTheLastSavedOne(t *testing.T) {
	st := store.Migrated(t)
	ctx := context.Background()
	yes := true
	if _, err := st.Connections().Create(ctx, repository.ConnInput{
		Provider: "minimax", AuthType: "apikey", Fields: map[string]string{"apiKey": `"k"`}, IsActive: &yes,
	}, nil); err != nil {
		t.Fatal(err)
	}
	old := `{"provider":"minimax","models":[{"id":"old"}],"syncedAt":1}`
	if err := st.KV().Set(ctx, repository.ScopeProviderModels, "minimax", old); err != nil {
		t.Fatal(err)
	}
	guard := &catalog.Guard{Lists: map[string]catalog.Listed{
		"minimax": func(context.Context, repository.Connection) ([]string, bool, error) {
			return nil, false, catalog.ErrNoCatalog
		},
	}}
	if err := syncProviderModels(ctx, st.Store, guard, nil); err != nil {
		t.Fatal(err)
	}
	got, _, err := st.KV().Get(ctx, repository.ScopeProviderModels, "minimax")
	if err != nil || got != old {
		t.Fatalf("saved %q, err %v", got, err)
	}
}
