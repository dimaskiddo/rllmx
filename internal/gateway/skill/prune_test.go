package skill

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/store/repository"
	store "github.com/dimaskiddo/rllmx/tests/store"
)

func ledger(t *testing.T, s *repository.Store, id, keys string) {
	t.Helper()
	if err := s.KV().Set(context.Background(), repository.ScopeSkillKeys, id, keys); err != nil {
		t.Fatal(err)
	}
}

func settingsRow(t *testing.T, s *repository.Store, row map[string]string) {
	t.Helper()
	if err := s.Settings().Patch(context.Background(), row); err != nil {
		t.Fatal(err)
	}
}

func storedKeys(t *testing.T, s *repository.Store) map[string]bool {
	t.Helper()
	d, err := s.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, k := range d.Keys() {
		out[k] = true
	}
	return out
}

func TestPruneRemovesTheRecordedKeysOfASkillThatIsGone(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	settingsRow(t, st.Store, map[string]string{"mineEnabled": "true", "mine_level": `"x"`, "cloudEnabled": "true"})
	ledger(t, st.Store, "mine", `["mineEnabled","mine_level"]`)

	removed, err := Prune(context.Background(), reg, st.Store)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "mineEnabled,mine_level" {
		t.Fatalf("removed %v", removed)
	}
	left := storedKeys(t, st.Store)
	if left["mineEnabled"] || left["mine_level"] {
		t.Fatalf("a removed skill's keys stayed: %v", left)
	}
	if !left["cloudEnabled"] {
		t.Fatalf("an unrelated setting went: %v", left)
	}
	if _, ok, err := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine"); err != nil || ok {
		t.Fatalf("the ledger row stayed: %v %v", ok, err)
	}
}

func TestPruneSweepsHyphenatedIdsNothingRecorded(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	settingsRow(t, st.Store, map[string]string{
		"commit-lintEnabled": "true", "commit-lintRoutingMode": `"smart"`,
		"hermes-toolkit_char_limit": "6000", "retired-skillEnabled": "true",
		"code-humanizerEnabled": "true", "cavemanEnabled": "true", "rtkEnabled": "true",
		"ecc_auto_skill_routerEnabled": "false", "char_limit": "6000", "watermarksRemoverEnabled": "true",
	})
	removed, err := Prune(context.Background(), reg, st.Store)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"commit-lintEnabled", "commit-lintRoutingMode", "hermes-toolkit_char_limit", "retired-skillEnabled"}
	if strings.Join(removed, ",") != strings.Join(want, ",") {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	left := storedKeys(t, st.Store)
	for _, k := range want {
		if left[k] {
			t.Fatalf("%s stayed: %v", k, left)
		}
	}
	for _, k := range []string{"code-humanizerEnabled", "cavemanEnabled", "rtkEnabled", "ecc_auto_skill_routerEnabled", "char_limit", "watermarksRemoverEnabled"} {
		if !left[k] {
			t.Fatalf("%s went: %v", k, left)
		}
	}
}

func TestPruneChangesNothingWhileASkillFolderIsBroken(t *testing.T) {
	st := store.Migrated(t)
	reg := installed(t, map[string]string{"bad/manifest.json": `{`})
	settingsRow(t, st.Store, map[string]string{"commit-lintEnabled": "true"})
	ledger(t, st.Store, "mine", `["mineEnabled"]`)

	if _, err := Prune(context.Background(), reg, st.Store); !errors.Is(err, ErrSkillsUnreadable) {
		t.Fatalf("err %v", err)
	}
	if !storedKeys(t, st.Store)["commit-lintEnabled"] {
		t.Fatal("a sweep ran while a folder was broken")
	}
	if _, ok, err := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine"); err != nil || !ok {
		t.Fatalf("the ledger was trimmed: %v %v", ok, err)
	}
}

func TestPruneRecordsEachInstalledSkillsKeys(t *testing.T) {
	st := store.Migrated(t)
	reg := installed(t, map[string]string{
		"mine/manifest.json": `{"id":"mine","name":"Mine","description":"d","hook":"system-prompt",` +
			`"source":"custom","default_enabled":true,"routing_mode":"always",` +
			`"config_schema":[{"key":"level","type":"enum","default":"full","options":[{"value":"full"}]}]}`,
		"mine/prompt.txt": "MINE",
	})
	settingsRow(t, st.Store, map[string]string{"cloudEnabled": "true"})
	if _, err := Prune(context.Background(), reg, st.Store); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine")
	if err != nil || !ok {
		t.Fatalf("ledger %v %v", ok, err)
	}
	if got != `["mineEnabled","mineRoutingMode","mine_level"]` {
		t.Fatalf("ledger %s", got)
	}

	before, err := st.Store.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(context.Background(), reg, st.Store); err != nil {
		t.Fatal(err)
	}
	after, err := st.Store.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine")
	if err != nil {
		t.Fatal(err)
	}
	if before.String() != after.String() || again != got {
		t.Fatal("a second run wrote something")
	}
}

func TestPruneKeepsAKeyAnInstalledSkillStillOwns(t *testing.T) {
	st := store.Migrated(t)
	reg := installed(t, map[string]string{
		"mine/manifest.json": `{"id":"mine","name":"Mine","description":"d","hook":"system-prompt",` +
			`"source":"custom","legacy_enabled_key":"goneEnabled"}`,
		"mine/prompt.txt": "MINE",
	})
	settingsRow(t, st.Store, map[string]string{"goneEnabled": "true", "gone_other": "true"})
	ledger(t, st.Store, "gone", `["goneEnabled","gone_other"]`)

	if _, err := Prune(context.Background(), reg, st.Store); err != nil {
		t.Fatal(err)
	}
	left := storedKeys(t, st.Store)
	if !left["goneEnabled"] {
		t.Fatalf("a legacy key an installed skill reads went: %v", left)
	}
	if left["gone_other"] {
		t.Fatalf("the gone skill's other key stayed: %v", left)
	}
}

func TestPruneNeverDeletesASettingTheProductReads(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	settingsRow(t, st.Store, map[string]string{"rtkEnabled": "true", "cavemanEnabled": "true", "gone_level": `"x"`})
	ledger(t, st.Store, "gone", `["rtkEnabled","cavemanEnabled","password","gone_level"]`)

	removed, err := Prune(context.Background(), reg, st.Store)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "gone_level" {
		t.Fatalf("removed %v", removed)
	}
	if left := storedKeys(t, st.Store); !left["rtkEnabled"] || !left["cavemanEnabled"] {
		t.Fatalf("a core switch went: %v", left)
	}
	if _, ok, _ := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "gone"); ok {
		t.Fatal("a ledger row that only named safe keys stayed, so every start would retry it")
	}
}

func TestPruneKeepsADamagedLedgerRow(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	settingsRow(t, st.Store, map[string]string{"goneEnabled": "true"})
	ledger(t, st.Store, "gone", `{"not":"a list"}`)

	removed, err := Prune(context.Background(), reg, st.Store)
	if err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
	if _, ok, _ := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "gone"); !ok {
		t.Fatal("a row nobody could read was forgotten")
	}
}

func TestPruneWaitsWhileTheSkillsFolderIsMissing(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir()+"/not-mounted", Builtin())
	settingsRow(t, st.Store, map[string]string{"mineEnabled": "true"})
	ledger(t, st.Store, "mine", `["mineEnabled"]`)

	if _, err := Prune(context.Background(), reg, st.Store); !errors.Is(err, ErrSkillsMissing) {
		t.Fatalf("err %v", err)
	}
	if !storedKeys(t, st.Store)["mineEnabled"] {
		t.Fatal("a custom skill's switch went while its folder was missing")
	}
	if _, ok, _ := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine"); !ok {
		t.Fatal("its ledger row went")
	}
}

func TestPruneNeverDeletesALegacyKeyTheProductReads(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	settingsRow(t, st.Store, map[string]string{"goneEnabled": "true", "autoPlanEnabled": "true", "providerThinking": `{"a":"b"}`})
	ledger(t, st.Store, "gone", `["goneEnabled","autoPlanEnabled","providerThinking"]`)

	removed, err := Prune(context.Background(), reg, st.Store)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "goneEnabled" {
		t.Fatalf("removed %v", removed)
	}
	if left := storedKeys(t, st.Store); !left["autoPlanEnabled"] || !left["providerThinking"] {
		t.Fatalf("a key the product reads went: %v", left)
	}
}

func TestPruneSweepsNothingWhileTheSkillsFolderIsMissing(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir()+"/not-mounted", Builtin())
	settingsRow(t, st.Store, map[string]string{"my-skillEnabled": "true", "my-skill_level": `"x"`})

	removed, err := Prune(context.Background(), reg, st.Store)
	if err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
	if left := storedKeys(t, st.Store); !left["my-skillEnabled"] || !left["my-skill_level"] {
		t.Fatalf("a custom skill's keys went while its folder was missing: %v", left)
	}
}

func TestPruneKeepsTheKeysOfASkillSavedAfterTheFirstRead(t *testing.T) {
	st := store.Migrated(t)
	dir := t.TempDir()
	reg := NewRegistry(dir, Builtin())
	reg.List() // the view Prune would otherwise reuse
	writeCustom(t, dir, "new-skill")
	settingsRow(t, st.Store, map[string]string{"new-skillEnabled": "true"})

	removed, err := Prune(context.Background(), reg, st.Store)
	if err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
	if !storedKeys(t, st.Store)["new-skillEnabled"] {
		t.Fatal("a skill saved after the registry was read lost its switch")
	}
}

func writeCustom(t *testing.T, dir, id string) {
	t.Helper()
	p := filepath.Join(dir, id, "manifest.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"id":"` + id + `","name":"N","description":"d","hook":"system-prompt","source":"custom"}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id, "prompt.txt"), []byte("P"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestForgetRemovesADeletedSkillsOwnKeysAndLedgerRow(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	m := Manifest{ID: "mine", Config: []Field{{Key: "tone"}}, LegacyEnabledKey: "sharedFlag"}
	settingsRow(t, st.Store, map[string]string{
		"mineEnabled": "false", "mineRoutingMode": `"always"`, "mine_tone": `"x"`, "mine_old": `"y"`,
		"sharedFlag": "true", "cloudEnabled": "true", "otherEnabled": "true",
	})
	ledger(t, st.Store, "mine", `["mineEnabled","mine_old","mine_tone"]`)

	removed, err := Forget(context.Background(), reg, st.Store, m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "mineEnabled,mineRoutingMode,mine_old,mine_tone" {
		t.Fatalf("removed %v", removed)
	}
	left := storedKeys(t, st.Store)
	if !left["sharedFlag"] || !left["cloudEnabled"] || !left["otherEnabled"] {
		t.Fatalf("a key that is not the skill's went: %v", left)
	}
	if _, ok, err := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine"); err != nil || ok {
		t.Fatalf("the ledger row stayed: %v %v", ok, err)
	}
}

func TestForgetKeepsAKeyAnInstalledSkillOwns(t *testing.T) {
	st := store.Migrated(t)
	reg := installed(t, map[string]string{
		"other/manifest.json": `{"id":"other","name":"Other","description":"d","hook":"system-prompt",` +
			`"source":"custom","legacy_enabled_key":"mineEnabled"}`,
		"other/prompt.txt": "OTHER",
	})
	settingsRow(t, st.Store, map[string]string{"mineEnabled": "true", "mine_tone": `"x"`})

	if _, err := Forget(context.Background(), reg, st.Store, Manifest{ID: "mine", Config: []Field{{Key: "tone"}}}); err != nil {
		t.Fatal(err)
	}
	left := storedKeys(t, st.Store)
	if !left["mineEnabled"] || left["mine_tone"] {
		t.Fatalf("an installed skill's key or the gone skill's own: %v", left)
	}
}

func TestForgetDoesNothingWhileTheSkillIsStillInstalled(t *testing.T) {
	st := store.Migrated(t)
	dir := t.TempDir()
	reg := NewRegistry(dir, Builtin())
	writeCustom(t, dir, "mine")
	settingsRow(t, st.Store, map[string]string{"mineEnabled": "true"})
	ledger(t, st.Store, "mine", `["mineEnabled"]`)

	removed, err := Forget(context.Background(), reg, st.Store, Manifest{ID: "mine"})
	if err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
	if !storedKeys(t, st.Store)["mineEnabled"] {
		t.Fatal("an installed skill lost its switch")
	}
	if _, ok, _ := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine"); !ok {
		t.Fatal("an installed skill lost its ledger row")
	}
}

func TestRecordWritesTheRowForgetFinishesFrom(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	m := Manifest{ID: "mine", Config: []Field{{Key: "tone"}}}
	settingsRow(t, st.Store, map[string]string{"mine_tone": `"x"`})

	if err := Record(context.Background(), st.Store, m); err != nil {
		t.Fatal(err)
	}
	raw, ok, err := st.Store.KV().Get(context.Background(), repository.ScopeSkillKeys, "mine")
	if err != nil || !ok || !strings.Contains(raw, "mine_tone") {
		t.Fatalf("row %q %v %v", raw, ok, err)
	}
	// A later start finds the keys through the row even when the manifest is gone.
	if removed, err := Prune(context.Background(), reg, st.Store); err != nil || len(removed) != 1 {
		t.Fatalf("%v %v", removed, err)
	}
}

func TestForgetNeverDeletesASettingTheProductReads(t *testing.T) {
	st := store.Migrated(t)
	reg := NewRegistry(t.TempDir(), Builtin())
	settingsRow(t, st.Store, map[string]string{"rtkEnabled": "true", "rtk_level": `"x"`})

	removed, err := Forget(context.Background(), reg, st.Store, Manifest{ID: "rtk", Config: []Field{{Key: "level"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "rtk_level" || !storedKeys(t, st.Store)["rtkEnabled"] {
		t.Fatalf("removed %v, left %v", removed, storedKeys(t, st.Store))
	}
}
