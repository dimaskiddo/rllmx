package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

func skillRegistry(t *testing.T) *skill.Registry {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"terse/manifest.json": `{"id":"terse","name":"Terse","description":"short answers",` +
			`"hook":"system-prompt","default_enabled":true,"routing_mode":"always"}`,
		"terse/prompt.txt": "PROMPT TEXT THAT MUST NOT LEAVE",
		"simple/manifest.json": `{"id":"simple","name":"Simplifier","description":"smallest change",` +
			`"hook":"system-prompt","routable":true,"default_enabled":true,"routing_mode":"smart"}`,
		"simple/prompt.txt":    "SIMPLE PROMPT",
		"broken/manifest.json": `{"id":"broken","name":"","description":"","hook":"nope"}`,
		"broken/prompt.txt":    "text",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return skill.NewRegistry(root, nil)
}

func skillsRoutes(m *mgmtRig, c *Skills) {
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodGet, "/api/skills", c.List)
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodPost, "/api/skills/sync", c.Sync)
}

func studioRoutes(m *mgmtRig, c *Skills) {
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodGet, "/api/skills", c.List)
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodPost, "/api/skills", c.Create)
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodGet, "/api/skills/{id}", c.Get)
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodPut, "/api/skills/{id}", c.Update)
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodDelete, "/api/skills/{id}", c.Delete)
}

func TestTheStudioCreatesReadsUpdatesAndDeletes(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	dir := t.TempDir()
	// The registry reads DATA_DIR/skills and the handler is given DATA_DIR, as
	// the server wires them.
	reg := skill.NewRegistry(filepath.Join(dir, "skills"), skill.Builtin())
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: reg, Dir: dir}
	studioRoutes(m, c)

	body := `{"id":"mine","name":"Mine","description":"a custom skill","hook":"system-prompt",` +
		`"routing_mode":"always","prompt_template":"MY PROMPT"}`
	if code, _, raw := m.call(http.MethodPost, "/api/skills", body, true); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	code, out, raw := m.call(http.MethodGet, "/api/skills/mine", "", true)
	if code != 200 || out["promptTemplate"] != "MY PROMPT" || out["editable"] != true {
		t.Fatalf("get: %d %s", code, raw)
	}
	if code, _, raw := m.call(http.MethodPost, "/api/skills", body, true); code != 409 {
		t.Fatalf("duplicate create: %d %s", code, raw)
	}
	update := `{"id":"mine","name":"Mine Again","description":"a custom skill","hook":"system-prompt",` +
		`"prompt_template":"SECOND PROMPT"}`
	if code, _, raw := m.call(http.MethodPut, "/api/skills/mine", update, true); code != 200 {
		t.Fatalf("update: %d %s", code, raw)
	}
	if code, out, raw := m.call(http.MethodGet, "/api/skills/mine", "", true); out["promptTemplate"] != "SECOND PROMPT" {
		t.Fatalf("reads back %d %s", code, raw)
	}
	if code, _, raw := m.call(http.MethodDelete, "/api/skills/mine", "", true); code != 200 {
		t.Fatalf("delete: %d %s", code, raw)
	}
	if code, _, raw := m.call(http.MethodGet, "/api/skills/mine", "", true); code != 404 {
		t.Fatalf("after delete: %d %s", code, raw)
	}
}

// A deleted custom skill takes its stored switch, mode and field values with
// it, so a skill made later under the same name starts from its manifest.
func TestDeletingAStudioSkillRemovesItsSettings(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	dir := t.TempDir()
	reg := skill.NewRegistry(filepath.Join(dir, "skills"), skill.Builtin())
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: reg, Dir: dir}
	studioRoutes(m, c)

	body := `{"id":"mine","name":"Mine","description":"d","hook":"system-prompt","default_enabled":true,` +
		`"routable":true,"routing_mode":"smart","prompt_template":"P",` +
		`"config_schema":[{"key":"tone","type":"text","label":"Tone"}]}`
	m.ok(t, http.MethodPost, "/api/skills", body, http.StatusCreated)
	ctx := context.Background()
	st := m.st.Store
	if err := st.Settings().Patch(ctx, map[string]string{
		"mineEnabled": "false", "mineRoutingMode": `"always"`, "mine_tone": `"x"`,
	}); err != nil {
		t.Fatal(err)
	}

	m.ok(t, http.MethodDelete, "/api/skills/mine", "", http.StatusOK)

	doc, err := st.Settings().Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"mineEnabled", "mineRoutingMode", "mine_tone"} {
		if doc.Has(key) {
			t.Errorf("%s stayed after the delete", key)
		}
	}
	if _, ok, _ := st.KV().Get(ctx, repository.ScopeSkillKeys, "mine"); ok {
		t.Error("the ledger row stayed after the delete")
	}

	m.ok(t, http.MethodPost, "/api/skills", body, http.StatusCreated)
	if _, out, raw := m.call(http.MethodGet, "/api/skills/mine", "", true); out["enabled"] != true || out["mode"] != "smart" {
		t.Fatalf("a recreated skill inherited the old switch: %s", raw)
	}
}

// A create from the dashboard sends no id: the server names the skill after its
// title and answers the id it used.
func TestTheStudioNamesASkillAfterItsTitle(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	dir := t.TempDir()
	reg := skill.NewRegistry(filepath.Join(dir, "skills"), skill.Builtin())
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: reg, Dir: dir}
	studioRoutes(m, c)

	body := `{"name":"My Skill!","description":"d","hook":"system-prompt","prompt_template":"p"}`
	code, out, raw := m.call(http.MethodPost, "/api/skills", body, true)
	if code != 201 || out["id"] != "my-skill" {
		t.Fatalf("create: %d %s", code, raw)
	}
	if code, _, raw := m.call(http.MethodPost, "/api/skills", body, true); code != 201 {
		t.Fatalf("second create: %d %s", code, raw)
	}
	if code, out, raw := m.call(http.MethodGet, "/api/skills/my-skill-1", "", true); code != 200 || out["name"] != "My Skill!" {
		t.Fatalf("read back: %d %s", code, raw)
	}
}

// A Studio skill's switch is its only mode control: the mode travels in the
// manifest, a stored routing key cannot move it, and the terms that decide when
// it fires save and load with it.
func TestAStudioSkillKeepsItsTermsAndItsSwitch(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	dir := t.TempDir()
	reg := skill.NewRegistry(filepath.Join(dir, "skills"), skill.Builtin())
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: reg, Dir: dir}
	studioRoutes(m, c)

	body := `{"id":"mine","name":"Mine","description":"a custom skill","hook":"system-prompt",` +
		`"routable":false,"routing_mode":"smart","triggers":["write a commit"],"keywords":["commit"],` +
		`"prompt_template":"MY PROMPT"}`
	m.ok(t, http.MethodPost, "/api/skills", body, http.StatusCreated)

	// An older build let the list store a routing mode for any skill; it must not
	// move a pinned one.
	if err := m.st.Store.Settings().Patch(context.Background(), map[string]string{"mineRoutingMode": `"always"`}); err != nil {
		t.Fatal(err)
	}

	read := func() (mode string, routable bool, triggers, keywords []string) {
		t.Helper()
		code, _, raw := m.call(http.MethodGet, "/api/skills/mine", "", true)
		if code != http.StatusOK {
			t.Fatalf("get: %d %s", code, raw)
		}
		var item struct {
			Mode     string   `json:"mode"`
			Routable bool     `json:"routable"`
			Triggers []string `json:"triggers"`
			Keywords []string `json:"keywords"`
		}
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			t.Fatalf("get: %v %s", err, raw)
		}
		return item.Mode, item.Routable, item.Triggers, item.Keywords
	}

	if mode, routable, triggers, keywords := read(); mode != "smart" || routable ||
		!slices.Equal(triggers, []string{"write a commit"}) || !slices.Equal(keywords, []string{"commit"}) {
		t.Fatalf("stored key moved the switch: mode %q routable %v triggers %v keywords %v", mode, routable, triggers, keywords)
	}

	update := `{"id":"mine","name":"Mine","description":"a custom skill","hook":"system-prompt",` +
		`"routable":false,"routing_mode":"always","triggers":["write a commit"],"keywords":["commit"],` +
		`"prompt_template":"MY PROMPT"}`
	m.ok(t, http.MethodPut, "/api/skills/mine", update, http.StatusOK)
	if mode, _, triggers, keywords := read(); mode != "always" ||
		!slices.Equal(triggers, []string{"write a commit"}) || !slices.Equal(keywords, []string{"commit"}) {
		t.Fatalf("switch not kept: mode %q triggers %v keywords %v", mode, triggers, keywords)
	}
}

// A sync from the dashboard names no repository: it takes the official catalog
// and its branch, and an explicit one is kept as sent.
func TestASyncWithNoSourceTakesTheOfficialCatalog(t *testing.T) {
	for _, c := range []struct {
		body syncBody
		src  string
		ref  string
	}{
		{syncBody{}, skill.ECCSource, skill.ECCBranch},
		{syncBody{Source: "https://example.test/c.git", Tag: "dev"}, "https://example.test/c.git", "dev"},
		{syncBody{Source: "  ", Tag: " "}, skill.ECCSource, skill.ECCBranch},
	} {
		source, ref := syncTarget(c.body)
		if source != c.src || ref != c.ref {
			t.Errorf("%+v: %q %q, want %q %q", c.body, source, ref, c.src, c.ref)
		}
	}
}

func TestTheStudioRefusesWhatItMayNotWrite(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	dir := t.TempDir()
	writeFiles := func(name, body string) {
		p := filepath.Join(dir, "skills", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFiles("hand/manifest.json", `{"id":"hand","name":"Hand","description":"placed by hand","hook":"system-prompt"}`)
	writeFiles("hand/prompt.txt", "text")
	reg := skill.NewRegistry(filepath.Join(dir, "skills"), skill.Builtin())
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: reg, Dir: dir}
	studioRoutes(m, c)

	base := `"name":"X","description":"d","hook":"system-prompt","prompt_template":"p"`
	for name, c := range map[string]struct {
		method, path, body string
		code               int
	}{
		"traversal id":   {http.MethodPost, "/api/skills", `{"id":"../escape",` + base + `}`, 400},
		"built-in id":    {http.MethodPut, "/api/skills/human-commit", `{"id":"human-commit",` + base + `}`, 400},
		"hook script":    {http.MethodPost, "/api/skills", `{"id":"x",` + base + `,"hook_script":"process.exit(1)"}`, 400},
		"install":        {http.MethodPost, "/api/skills", `{"id":"x",` + base + `,"install_command":"npm i"}`, 400},
		"source":         {http.MethodPost, "/api/skills", `{"id":"x",` + base + `,"source":"ecc"}`, 400},
		"hand-written":   {http.MethodPut, "/api/skills/hand", `{"id":"hand",` + base + `}`, 403},
		"catalog folder": {http.MethodDelete, "/api/skills/ecc-imported", "", 400},
		"missing":        {http.MethodGet, "/api/skills/nope", "", 404},
	} {
		if got, _, raw := m.call(c.method, c.path, c.body, true); got != c.code {
			t.Errorf("%s: %d %s", name, got, raw)
		}
	}
}

func TestTheSkillsListCarriesTheEffectiveSwitch(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	if err := m.st.Store.Settings().Patch(context.Background(), map[string]string{
		"terseEnabled": `false`, "simpleRoutingMode": `"always"`,
	}); err != nil {
		t.Fatal(err)
	}
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: skillRegistry(t), Dir: t.TempDir()}
	skillsRoutes(m, c)
	code, out, raw := m.call(http.MethodGet, "/api/skills", "", true)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if strings.Contains(raw, "PROMPT TEXT THAT MUST NOT LEAVE") {
		t.Fatalf("prompt text left the route: %s", raw)
	}
	list, _ := out["skills"].([]any)
	if len(list) != 2 {
		t.Fatalf("skills %v", out["skills"])
	}
	seen := map[string]map[string]any{}
	for _, item := range list {
		row, _ := item.(map[string]any)
		seen[row["id"].(string)] = row
	}
	if seen["terse"]["enabled"] != false || seen["terse"]["mode"] != "always" {
		t.Fatalf("terse %v", seen["terse"])
	}
	if seen["simple"]["enabled"] != true || seen["simple"]["mode"] != "always" {
		t.Fatalf("simple %v", seen["simple"])
	}
	if problems, _ := out["problems"].([]any); len(problems) != 1 {
		t.Fatalf("problems %v", out["problems"])
	}
}

func TestTheSkillSyncRefusesWhatTheRouteMayNotDo(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: skillRegistry(t), Dir: t.TempDir()}
	skillsRoutes(m, c)
	for name, body := range map[string]string{
		"not json":   `nope`,
		"local path": `{"source":"/etc/skills"}`,
		"plain http": `{"source":"http://example.com/x"}`,
		"not listed": `{"source":"https://github.com/acme/skills"}`,
	} {
		code, _, raw := m.call(http.MethodPost, "/api/skills/sync", body, true)
		if code != 400 && code != 502 {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
}

func TestTheSkillsRoutesNeedASession(t *testing.T) {
	m := newMgmtRig(t)
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: skillRegistry(t), Dir: t.TempDir()}
	skillsRoutes(m, c)
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/api/skills"},
		{http.MethodPost, "/api/skills/sync"},
	} {
		if code, _, _ := m.call(call.method, call.path, "", false); code != 401 {
			t.Errorf("%s %s: %d", call.method, call.path, code)
		}
	}
}

func TestTheSkillsListCarriesTheStoredConfigValues(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	root := t.TempDir()
	for name, body := range map[string]string{
		"tuned/manifest.json": `{"id":"tuned","name":"Tuned","description":"d","hook":"system-prompt","config_schema":[` +
			`{"key":"level","type":"enum","default":"full","options":[{"value":"lite"},{"value":"full"}]},` +
			`{"key":"scale","type":"slider","default":3,"min":1,"max":10,"legacy_key":"tunedScaleLegacy"},` +
			`{"key":"loud","type":"toggle","default":false},` +
			`{"key":"untouched","type":"text","default":"x"}]}`,
		"tuned/prompt.txt": "{level}",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.st.Store.Settings().Patch(context.Background(), map[string]string{
		"tuned_level": `"lite"`, "tunedScaleLegacy": `7`, "tuned_loud": `true`,
	}); err != nil {
		t.Fatal(err)
	}
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: skill.NewRegistry(root, nil), Dir: t.TempDir()}
	skillsRoutes(m, c)
	code, out, raw := m.call(http.MethodGet, "/api/skills", "", true)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	list, _ := out["skills"].([]any)
	row, _ := list[0].(map[string]any)
	values, _ := row["values"].(map[string]any)
	if values["level"] != "lite" || values["scale"] != float64(7) || values["loud"] != true {
		t.Fatalf("values %v", row["values"])
	}
	if _, set := values["untouched"]; set {
		t.Fatalf("a field nobody set carries a value: %v", values)
	}
}

// The page shows a row's edit and delete controls only for a folder this router
// may rewrite, so the list has to say which those are.
func TestTheSkillsListSaysWhichFoldersItMayRewrite(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	dir := t.TempDir()
	reg := skill.NewRegistry(filepath.Join(dir, "skills"), skill.Builtin())
	c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: reg, Dir: dir}
	studioRoutes(m, c)

	body := `{"name":"Mine","description":"a custom skill","hook":"system-prompt","prompt_template":"p"}`
	code, made, raw := m.call(http.MethodPost, "/api/skills", body, true)
	if code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	id, _ := made["id"].(string)
	code, out, raw := m.call(http.MethodGet, "/api/skills", "", true)
	if code != 200 {
		t.Fatalf("list: %d %s", code, raw)
	}
	seen := 0
	for _, item := range out["skills"].([]any) {
		row, _ := item.(map[string]any)
		editable, ok := row["editable"].(bool)
		if !ok {
			t.Fatalf("a row carries no editable: %v", row)
		}
		seen++
		if row["id"] == id {
			if !editable {
				t.Fatalf("a custom skill is not marked editable: %v", row)
			}
			continue
		}
		if editable {
			t.Fatalf("a folder this router does not own is editable: %v", row)
		}
	}
	if seen == 0 {
		t.Fatal("the list is empty")
	}
}

// A skill's own switch is written through PATCH /api/settings, which answers
// with the settings view; the view has no field for it. The Token Saver page
// therefore reads it from the skills list, and this is the round trip it makes.
func TestASkillSwitchWrittenThroughSettingsIsReadBackFromTheSkillsList(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	reg := skillRegistry(t)
	db := func() *repository.Store { return m.st.Store }
	m.settingsRoutes(&Settings{DB: db, Auth: m.auth, Skills: reg})
	skillsRoutes(m, &Skills{DB: db, Reg: reg, Dir: t.TempDir()})

	read := func() map[string]any {
		_, out, raw := m.call(http.MethodGet, "/api/skills", "", true)
		for _, item := range out["skills"].([]any) {
			if row := item.(map[string]any); row["id"] == "simple" {
				return row
			}
		}
		t.Fatalf("no simple skill in %s", raw)
		return nil
	}
	if got := read(); got["enabled"] != true || got["mode"] != "smart" {
		t.Fatalf("before %v", got)
	}
	if code, _, raw := m.call(http.MethodPatch, "/api/settings", `{"simpleRoutingMode":"always"}`, true); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if code, _, raw := m.call(http.MethodPatch, "/api/settings", `{"simpleEnabled":false}`, true); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if got := read(); got["enabled"] != false || got["mode"] != "always" {
		t.Fatalf("a switch the settings route accepted did not reach the skills list: %v", got)
	}
}

func TestTheCatalogSyncIsRefusedWhileItsGroupOrTheMasterIsOff(t *testing.T) {
	for name, patch := range map[string]string{
		"group":  `{"eccSkillsEnabled":false}`,
		"master": `{"globalSkillsEnabled":false}`,
	} {
		m := newMgmtRig(t)
		seededSettings(t, m)
		c := &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: skillRegistry(t), Dir: t.TempDir()}
		skillsRoutes(m, c)
		m.settingsRoutes(&Settings{DB: func() *repository.Store { return m.st.Store }, Auth: m.auth})
		if code, _, raw := m.call(http.MethodPatch, "/api/settings", patch, true); code != 200 {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
		if code, _, raw := m.call(http.MethodPost, "/api/skills/sync", `{}`, true); code != http.StatusConflict {
			t.Errorf("%s: a sync ran with its switch off: %d %s", name, code, raw)
		}
	}
}

func TestTheSkillListMarksWhatItsSwitchesLock(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	reg := skillRegistry(t)
	skillsRoutes(m, &Skills{DB: func() *repository.Store { return m.st.Store }, Reg: reg, Dir: t.TempDir()})
	m.settingsRoutes(&Settings{DB: func() *repository.Store { return m.st.Store }, Auth: m.auth})
	locked := func() map[string]bool {
		_, out, _ := m.call(http.MethodGet, "/api/skills", "", true)
		got := map[string]bool{}
		for _, item := range out["skills"].([]any) {
			row := item.(map[string]any)
			got[row["id"].(string)] = row["locked"] == true
		}
		return got
	}
	for id, v := range locked() {
		if v {
			t.Fatalf("%s is locked with every switch on", id)
		}
	}
	if code, _, raw := m.call(http.MethodPatch, "/api/settings", `{"builtinSkillsEnabled":false}`, true); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	for _, m := range reg.List() {
		want := m.Source != "ecc" && m.Source != "custom"
		if got := locked()[m.ID]; got != want {
			t.Errorf("%s (source %q) locked=%v after the built-in group went off, want %v", m.ID, m.Source, got, want)
		}
	}
}

// A skill that pins its own routing refuses a write to its mode, while its
// on/off switch and a routable skill's mode still save.
func TestARoutingModeOfAFixedSkillIsRefused(t *testing.T) {
	m := newMgmtRig(t)
	seededSettings(t, m)
	db := func() *repository.Store { return m.st.Store }
	m.settingsRoutes(&Settings{DB: db, Auth: m.auth, Skills: skillRegistry(t)})
	if code, _, raw := m.call(http.MethodPatch, "/api/settings", `{"terseRoutingMode":"smart"}`, true); code != 400 || !strings.Contains(raw, "fixed") {
		t.Fatalf("a fixed skill's mode was accepted: %d %s", code, raw)
	}
	if code, _, raw := m.call(http.MethodPatch, "/api/settings", `{"terseEnabled":false}`, true); code != 200 {
		t.Fatalf("a fixed skill's switch was refused: %d %s", code, raw)
	}
	if code, _, raw := m.call(http.MethodPatch, "/api/settings", `{"simpleRoutingMode":"smart"}`, true); code != 200 {
		t.Fatalf("a routable skill's mode was refused: %d %s", code, raw)
	}
}
