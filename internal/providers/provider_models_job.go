package providers

import (
	"context"
	"fmt"
	"time"

	gwcatalog "github.com/dimaskiddo/rllmx/internal/gateway/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/catalog"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	// providerModelsTimeout bounds one refresh of every provider's list.
	providerModelsTimeout = 2 * time.Minute
)

// providerModelsJob refreshes the model list of every provider that has a live
// lister and saves it for the model catalog to merge with the static rows. A
// failed read keeps the last saved list.
func providerModelsJob(app *App, l redactor.Log, cron string) data.Job {
	return data.Job{
		Name: "provider-models", Cron: cron, Offset: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			store := app.Data().Runner.Store()
			h := app.HTTP()
			if store == nil || h == nil {
				return nil
			}
			ctx, cancel := context.WithTimeout(ctx, providerModelsTimeout)
			defer cancel()
			return syncProviderModels(ctx, store, CatalogGuard(h, app), l)
		},
	}
}

// syncProviderModels reads each listed provider's models through one active
// account and stores the ids. A provider with no account, or whose read fails,
// keeps whatever was saved before.
func syncProviderModels(ctx context.Context, store *repository.Store, guard *catalog.Guard, l redactor.Log) error {
	if store == nil || guard == nil {
		return nil
	}
	active := true
	conns, err := store.Connections().List(ctx, repository.ConnFilter{IsActive: &active})
	if err != nil {
		return err
	}
	byProvider := map[string][]repository.Connection{}
	for _, cn := range conns {
		if !cn.Corrupt {
			byProvider[cn.Provider] = append(byProvider[cn.Provider], cn)
		}
	}
	var firstErr error
	for provider, cs := range byProvider {
		if !guard.HasList(provider) {
			continue
		}
		ids := listedIDs(ctx, guard, provider, cs)
		if len(ids) == 0 {
			continue
		}
		raw, err := codec.Marshal(gwcatalog.NewSyncedList(provider, ids, time.Now()))
		if err != nil {
			continue
		}
		if err := store.KV().Set(ctx, repository.ScopeProviderModels, provider, string(raw)); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("provider-models: save %s: %w", provider, err)
		}
	}
	if firstErr != nil && l != nil {
		l.Warnf("%v", firstErr)
	}
	return firstErr
}

// listedIDs asks the provider's accounts in order until one answers.
func listedIDs(ctx context.Context, guard *catalog.Guard, provider string, cs []repository.Connection) []string {
	for _, cn := range cs {
		if ids, ok := guard.Live(ctx, provider, cn); ok && len(ids) > 0 {
			return ids
		}
	}
	return nil
}
