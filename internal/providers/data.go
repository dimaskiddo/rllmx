package providers

import (
	"context"
	"errors"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// drainTimeout bounds the last usage flush at shutdown.
const drainTimeout = 30 * time.Second

// Data is the store wiring: the settings, the gate the server waits on, the
// runner that opens the stores and the maintenance job set.
type Data struct {
	Settings *settings.Store
	// Gate is opened by the runner once the stores are ready; the HTTP server
	// waits on it.
	Gate   *data.Gate
	Runner *data.Runner
	Jobs   *data.JobSet
}

// newData builds the settings view, the gate, the runner and the job set. The
// settings are checked already, so a command that opens nothing builds this and
// stops there; the runner refuses a missing secret when it opens the store.
func newData(app *App, version string) *Data {
	cfg := app.Config
	s := cfg.DB
	d := &Data{Settings: s, Gate: data.NewGate()}
	sched := cfg.Schedule
	crons := data.Crons{Housekeeping: sched.Housekeeping, Retention: sched.Retention}
	sqlite := s.Engine == settings.EngineSQLite
	jobList := append(
		data.MainJobs(func() *repository.Store { return d.Runner.Store() }, crons, sqlite),
		data.ReplayJobs(func() *repository.Store { return d.Runner.Store() }, crons)...,
	)
	jobList = append(jobList,
		data.AnalyticsJobs(func() *analytics.Store { return d.Runner.Analytics() }, func() int { return s.RetentionDays }, crons, app.Log, sqlite)...,
	)
	if sched.AgentVersions {
		jobList = append(jobList, agentVersionJob(app, app.Log, sched.AgentVersion))
	}
	if sched.ProviderModelsOn {
		jobList = append(jobList, providerModelsJob(app, app.Log, sched.ProviderModels))
	}
	jobs := data.NewJobSet(jobList, sched.Enabled, app.Context(), app.Log, time.Now)
	d.Jobs = jobs
	d.Runner = data.NewRunner(data.Options{
		DataDir: s.DataDir, Gate: d.Gate, Log: app.Log, Context: app.Context(),
		Open: openMain(app, s, version),
		OnReady: func() {
			jobs.LogStart()
			jobs.RunStartup()
		},
	})
	return d
}

// openMain connects the configuration database through the store and its
// schema, migrates it and seals its secrets. Nothing before this call has
// written to the database. The usage store opens next: its schema is created by
// its own pass and its writer starts before the gate opens, so no request can
// find a store that is not there yet.
func openMain(app *App, s *settings.Store, version string) func(context.Context) (*data.Opened, error) {
	return func(ctx context.Context) (opened *data.Opened, err error) {
		if err := s.RequireSecret(); err != nil {
			return nil, err
		}
		conn, err := data.Connect(s, data.Connection(s.Engine, data.ModeWrite))
		if err != nil {
			return nil, err
		}
		// A start that fails after the connection opened must give it back: the
		// runner closes only what it was handed.
		defer func() {
			if err != nil {
				_ = conn.Close()
			}
		}()
		store, err := data.NewStore(data.Deps{DB: conn, Log: app.Log, Version: version}, s)
		if err != nil {
			return nil, err
		}
		warnings, err := store.Migrate(ctx)
		if err != nil {
			return nil, err
		}
		authWarnings, err := authStartup(ctx, app, store)
		if err != nil {
			return nil, err
		}
		warnings = append(warnings, authWarnings...)
		onSettingsWrite(store, func() *cache.Cache { return app.Cache() })
		// The guard's copy of the settings decides whether a login is required;
		// a dashboard change must not wait for its TTL.
		if h := app.HTTP(); h != nil && h.Auth != nil {
			store.OnSettingsChange(h.Auth.Store.Changed)
		}

		usage, err := openAnalytics(ctx, app, s, version)
		if err != nil {
			return nil, err
		}
		writer := usage.NewWriter(analytics.WriterOptions{})
		replay := store.Replay().NewWriter()
		return &data.Opened{
			Store: store, Analytics: usage, Writer: writer, Replay: replay, Warnings: warnings,
			// The writers go first: they are still draining rows into their
			// stores, so neither store may close under them. The drain is
			// bounded, because shutdown waits on this call.
			Close: func() error {
				ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
				defer cancel()
				werr := writer.Close(ctx)
				rerr := replay.Close(ctx)
				aerr := usage.Close(ctx)
				cerr := store.Checkpoint(ctx)
				return errors.Join(werr, rerr, aerr, cerr)
			},
		}, nil
	}
}

// openAnalytics connects the usage store through the one open path the db
// commands use, so a command sees the file the server sees.
func openAnalytics(ctx context.Context, app *App, s *settings.Store, version string) (*analytics.Store, error) {
	return data.OpenAnalytics(ctx, s, data.AnalyticsDeps{
		Connect: func(name string) (sqldb.Conn, error) { return data.Connect(s, name) },
		Log:     app.Log, Open: SQLiteOpener(), Version: version,
	})
}

// authStartup runs the two auth checks the start owns once the store is open:
// it creates the machine id a key is bound to, and refuses the start while the
// dashboard password is still a public default when
// AUTH_REFUSE_DEFAULT_PASSWORD is set. The warnings never repeat a value.
func authStartup(ctx context.Context, app *App, store *repository.Store) ([]string, error) {
	cfg := app.Config
	if cfg == nil {
		return nil, nil
	}
	dir := app.Data().Settings.DataDir
	var warnings []string

	if err := EnsureSessionSecret(cfg); err != nil {
		return nil, err
	}

	machine := identity.NewMachine(cfg.Auth.MachineIDSalt)
	if _, err := machine.Ensure(dir); err != nil {
		return nil, err
	}
	if machine.DefaultSalt() {
		warnings = append(warnings, "AUTH_MACHINE_ID_SALT is the public default; set it to the value the previous install used, or keys created elsewhere read as a checksum mismatch")
	}
	if identity.NewKeys(cfg.Auth.APIKeySecret).DefaultSecret() {
		warnings = append(warnings, "AUTH_API_KEY_SECRET is the public default; set it to the value the previous install used, or keys created elsewhere read as a checksum mismatch")
	}

	if !cfg.Auth.RefuseDefaultPassword {
		return warnings, nil
	}
	pass := auth.NewPasswords(auth.Bcrypt{}, cfg.Auth.InitialPassword)
	d, err := store.Settings().Effective(ctx)
	if err != nil {
		return nil, err
	}
	stored, _ := d.GetString("password")
	if pass.WellKnown(stored) {
		return nil, errors.New("providers: AUTH_REFUSE_DEFAULT_PASSWORD is set and the dashboard password is still a public default; change it with: rllmx password:reset")
	}
	return warnings, nil
}

// purgeResponseCache drops the cached settings projection and every cached
// answer, after a settings write.
func purgeResponseCache(c *cache.Cache) {
	if c != nil {
		c.Purge(cache.Settings)
		c.Purge(cache.Response)
	}
}

// onSettingsWrite drops what is cached from the settings row when it changes:
// an identity provider's metadata, which a changed provider must not outlive,
// and the response cache's switch and answers.
func onSettingsWrite(store *repository.Store, c func() *cache.Cache) {
	store.OnSettingsChange(func() { oidc.Purge(c()) })
	store.OnSettingsChange(func() { purgeResponseCache(c()) })
}
