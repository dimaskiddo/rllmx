package providers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func dataValues(over map[string]any) *settings.Config {
	m := map[string]any{
		"database.default":                     "sqlite",
		"database.connections.sqlite.database": "/nonexistent/db/data.sqlite",
		"database.encryption_secret":           tests.DBSecret,
		"database.analytics.retention_days":    90,
		"app.data_dir":                         "/nonexistent",
	}
	for k, v := range over {
		m[k] = v
	}
	return tests.Config{Values: m}.Settings()
}

func TestTheDataIsBuiltUnopened(t *testing.T) {
	d := New(context.Background(), dataValues(nil), &tests.Log{}, "t").Data()
	if d.Gate == nil || d.Runner == nil || d.Jobs == nil {
		t.Fatalf("data = %#v", d)
	}
	if d.Runner.Store() != nil {
		t.Fatal("a store was opened while only building")
	}
}

func TestTheDataNeedsNoSecretUntilTheRunnerOpensTheStore(t *testing.T) {
	d := New(context.Background(), dataValues(map[string]any{"database.encryption_secret": ""}), &tests.Log{}, "t").Data()
	if d == nil {
		t.Fatal("version and health run without a secret")
	}
}

func TestTheScheduleComesFromTheJobSet(t *testing.T) {
	d := New(context.Background(), dataValues(nil), &tests.Log{}, "t").Data()
	d.Jobs = data.NewJobSet([]data.Job{{Name: "a", Cron: "* * * * *", Run: func(context.Context) error { return nil }}}, true, context.Background(), &tests.Log{}, time.Now)
	scheduled := d.Jobs.Scheduled()
	if len(scheduled) != 1 || scheduled[0].Name != "a" {
		t.Fatalf("scheduled = %v", scheduled)
	}
}

func TestASettingsWritePurgesTheSettingsProjectionAndTheAnswers(t *testing.T) {
	c := cache.New(tests.NewCache(), cache.WithoutShared())
	c.Set(cache.Settings, "response", []byte("x"), 1e12)
	c.Set(cache.Response, "k", []byte("y"), 1e12)
	c.Set(cache.APIKeys, "rc:1", []byte("z"), 1e12)
	purgeResponseCache(c)
	if _, ok := c.Get(cache.Settings, "response"); ok {
		t.Error("the settings projection survived")
	}
	if _, ok := c.Get(cache.Response, "k"); ok {
		t.Error("an answer survived")
	}
	if _, ok := c.Get(cache.APIKeys, "rc:1"); !ok {
		t.Error("an unrelated group was purged")
	}
	purgeResponseCache(nil)
}

func TestAWriteToTheSettingsRowPurgesTheCacheThroughTheStore(t *testing.T) {
	st := store.Migrated(t)
	c := cache.New(tests.NewCache(), cache.WithoutShared())
	onSettingsWrite(st.Store, func() *cache.Cache { return c })
	c.Set(cache.Settings, "response", []byte("x"), 1e12)
	c.Set(cache.Response, "k", []byte("y"), 1e12)
	c.Set(cache.Discovery, "d", []byte("z"), 1e12)
	if err := st.Settings().Patch(context.Background(), map[string]string{"responseCache": `{"enabled":true}`}); err != nil {
		t.Fatal(err)
	}
	for g, key := range map[cache.Group]string{cache.Settings: "response", cache.Response: "k", cache.Discovery: "d"} {
		if _, ok := c.Get(g, key); ok {
			t.Errorf("%s survived a settings write", g)
		}
	}
}

func TestAWriteToTheSettingsRowFreesTheResponseBudget(t *testing.T) {
	st := store.Migrated(t)
	rc := responseCache(responseApp(t, "", true), st.Store)
	for i := 0; i < rc.Budget.MaxEntries; i++ {
		if !rc.Budget.Reserve(1, time.Hour) {
			t.Fatalf("entry %d refused", i)
		}
	}
	if rc.Budget.Reserve(1, time.Hour) {
		t.Fatal("the budget was not full")
	}
	if err := st.Settings().Patch(context.Background(), map[string]string{"responseCache": `{"enabled":true}`}); err != nil {
		t.Fatal(err)
	}
	if !rc.Budget.Reserve(1, time.Hour) {
		t.Fatal("purged answers still counted against the budget")
	}
}

// openFiles counts the descriptors this process holds on path. It reads /proc,
// so the test skips where there is none.
func openFiles(t *testing.T, path string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc/self/fd on this platform")
	}
	n := 0
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name())); err == nil && strings.HasPrefix(target, path) {
			n++
		}
	}
	return n
}

// A start that fails after the database opened gives the connection back; the
// runner closes only what a successful open handed it.
func TestAFailedStoreOpenLeavesNoConnectionBehind(t *testing.T) {
	dir := t.TempDir()
	cfg, err := settings.Load(settings.FixedEnv(map[string]string{
		"DATA_DIR":                     dir,
		"DB_ENCRYPTION_SECRET":         tests.DBSecret,
		"AUTH_REFUSE_DEFAULT_PASSWORD": "true",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	app := New(context.Background(), cfg, &tests.Log{}, "t")
	db := filepath.Join(dir, "db", "data.sqlite")
	_, err = openMain(app, cfg.DB, "t")(context.Background())
	if err == nil || !strings.Contains(err.Error(), "AUTH_REFUSE_DEFAULT_PASSWORD") {
		t.Fatalf("the open did not fail on the default password: %v", err)
	}
	if n := openFiles(t, db); n != 0 {
		t.Fatalf("%d descriptors still hold %s after a failed open", n, db)
	}
}
