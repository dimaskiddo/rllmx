package skill

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	store "github.com/dimaskiddo/rllmx/tests/store"
)

func TestSeedDefaultsEnablesADefaultOnBuiltInOnAnEmptyDatabase(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())

	ids, err := SeedDefaults(context.Background(), reg, st.Store)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"prose-humanizer", "safeguard-guardrails", "watermarks-remover"}; !slices.Equal(ids, want) {
		t.Fatalf("enabled %v, want %v", ids, want)
	}
	doc, err := st.Store.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"prose-humanizer", "safeguard-guardrails", "watermarks-remover"} {
		if raw, ok := doc.GetRaw(id + "Enabled"); !ok || raw != "true" {
			t.Fatalf("%s: %q %v", id, raw, ok)
		}
	}
	if _, ok := doc.GetRaw("taste-skillEnabled"); ok {
		t.Fatal("a default-off skill was written")
	}
}

func TestSeedDefaultsKeepsAStoredSwitch(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	settingsRow(t, st.Store, map[string]string{"prose-humanizerEnabled": "false"})

	ids, err := SeedDefaults(context.Background(), reg, st.Store)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{"safeguard-guardrails", "watermarks-remover"}) {
		t.Fatalf("enabled %v", ids)
	}
	doc, err := st.Store.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := doc.GetRaw("prose-humanizerEnabled"); raw != "false" {
		t.Fatalf("the stored switch became %q", raw)
	}
}

func TestSeedDefaultsWritesNothingOnASecondPass(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	if _, err := SeedDefaults(context.Background(), reg, st.Store); err != nil {
		t.Fatal(err)
	}
	before := storedKeys(t, st.Store)

	ids, err := SeedDefaults(context.Background(), reg, st.Store)
	if err != nil || len(ids) != 0 {
		t.Fatalf("second pass enabled %v err %v", ids, err)
	}
	after := storedKeys(t, st.Store)
	for key := range after {
		if !before[key] {
			t.Fatalf("the second pass wrote %s", key)
		}
	}
}

// An embedded built-in cannot be swapped in a test, so this one is built into a
// temporary fs: the seed may not outrank a legacy key the switch reads first.
func TestSeedDefaultsHonorsALegacyKey(t *testing.T) {
	builtins := fstest.MapFS{
		"builtin/old/manifest.json": &fstest.MapFile{Data: []byte(`{"id":"old","name":"Old","description":"d",` +
			`"hook":"system-prompt","default_enabled":true,"legacy_enabled_key":"oldOn"}`)},
		"builtin/old/prompt.txt": &fstest.MapFile{Data: []byte("OLD PROMPT")},
	}
	st := store.Migrated(t)
	settingsRow(t, st.Store, map[string]string{"oldOn": "false"})
	reg := NewRegistry(t.TempDir(), builtins)
	if _, ok := reg.Find("old"); !ok {
		t.Fatal("the test built-in did not load")
	}

	ids, err := SeedDefaults(context.Background(), reg, st.Store)
	if err != nil || len(ids) != 0 {
		t.Fatalf("enabled %v err %v", ids, err)
	}
	if doc, err := st.Store.Settings().Get(context.Background()); err != nil {
		t.Fatal(err)
	} else if _, ok := doc.GetRaw("oldEnabled"); ok {
		t.Fatal("the seed outranked a stored legacy switch")
	}

	// With no legacy value stored, the manifest default is written.
	st = store.Migrated(t)
	if ids, err := SeedDefaults(context.Background(), reg, st.Store); err != nil || !slices.Equal(ids, []string{"old"}) {
		t.Fatalf("enabled %v err %v", ids, err)
	}
}

func TestSeedDefaultsLeavesCustomAndCatalogSkillsAlone(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "skills", "mine", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"id":"mine","name":"Mine","description":"d","hook":"system-prompt","source":"custom","default_enabled":true}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)

	ids, err := SeedDefaults(context.Background(), NewRegistry(filepath.Join(dir, "skills"), nil), st.Store)
	if err != nil || len(ids) != 0 {
		t.Fatalf("enabled %v err %v", ids, err)
	}
	if doc, err := st.Store.Settings().Get(context.Background()); err != nil {
		t.Fatal(err)
	} else if _, ok := doc.GetRaw("mineEnabled"); ok {
		t.Fatal("a custom skill was seeded")
	}
}
