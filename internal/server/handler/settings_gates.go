package handler

import (
	"maps"
	"slices"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// gate applies the switch rules to a validated patch against the stored
// settings. It rewrites the response cache object in place, so a write that
// leaves the cache off moves only its switch, and answers the refusal for the
// first dependent key whose switch is off after the write.
func (h *Settings) gate(cur document.Doc, patch map[string]string) string {
	if val, ok := patch["responseCache"]; ok {
		stored, has := cur.GetRaw("responseCache")
		if out, keep := cacheWrite(stored, has, val); keep {
			patch["responseCache"] = out
		} else {
			delete(patch, "responseCache")
		}
	}
	post := withPatch(cur, patch)
	for _, key := range slices.Sorted(maps.Keys(patch)) {
		if need := h.gateOf(key, post); need != "" {
			return "Setting " + key + " needs " + need + " switched on"
		}
	}
	return ""
}

// parentOf names the switch each dependent setting hangs under. The dashboard
// hides or disables a child while its switch is off, and the API refuses the
// same write, so a script cannot store what the page would not let a person.
var parentOf = map[string]string{
	"fallbackStrategy": "routingEnabled", "stickyRoundRobinLimit": "routingEnabled",
	"comboStrategy": "routingEnabled", "comboStickyRoundRobinLimit": "routingEnabled",
	"headroomUrl": "headroomEnabled", "headroomCompressUserMessages": "headroomEnabled", "headroomTimeoutMs": "headroomEnabled",
	"cavemanLevel": "cavemanEnabled", "cavemanRoutingMode": "cavemanEnabled",
	"ponytailLevel": "ponytailEnabled", "ponytailRoutingMode": "ponytailEnabled",
	"customPrompt":    "customPromptEnabled",
	"autoSwitchRules": "autoSwitchEnabled",
	"autoPlanMode":    "autoPlanEnabled", "autoPlanComplexityThreshold": "autoPlanEnabled", "autoPlanMaxTokens": "autoPlanEnabled",
	"autoPlanTimeoutMs": "autoPlanEnabled", "autoPlanSmartClassify": "autoPlanEnabled", "autoPlanShowInResponse": "autoPlanEnabled",
	"autoPlanComboId": "autoPlanEnabled", "autoCodeComboId": "autoPlanEnabled",
}

// catalogRouterKeys are the catalog router's own settings.
var catalogRouterKeys = map[string]bool{
	"ecc_auto_skill_routerEnabled": true, "ecc_auto_skill_routerConfidence": true, "ecc_auto_skill_routerMaxSkills": true,
}

// gateOf answers which switch a write to key needs and finds off in post, the
// settings as the request would leave them. Empty means the write may go ahead.
// The master, group and parent switches themselves are never gated.
func (h *Settings) gateOf(key string, post document.Doc) string {
	if parent, ok := parentOf[key]; ok {
		// Global routing is on unless the row says otherwise; every other
		// parent is off unless it says so.
		if !post.Bool(parent, parent == "routingEnabled") {
			return parent
		}
		if (key == "autoPlanComboId" || key == "autoCodeComboId") && post.Str("autoPlanMode", "auto") != "manual" {
			return "autoPlanMode manual"
		}
		return ""
	}
	if catalogRouterKeys[key] {
		return skillSwitchOff(post, "ecc")
	}
	o, ok := h.skillKeyOwner(key)
	if !ok {
		return ""
	}
	own := ""
	if o.kind != ownerEnabled {
		own = o.m.ID + "Enabled"
	}
	if off := skillSwitchOff(post, o.m.Source); off != "" {
		return off
	}
	if own != "" {
		get, legacy := skill.Readers(post.GetRaw)
		if on, _ := skill.Switch(o.m, get, legacy); !on {
			return own
		}
	}
	return ""
}

// skillSwitchOff names the first of the master switch and the source's group
// switch that is off.
func skillSwitchOff(post document.Doc, source string) string {
	if !post.Bool("globalSkillsEnabled", true) {
		return "globalSkillsEnabled"
	}
	if group := skill.GroupKey(source); !post.Bool(group, true) {
		return group
	}
	return ""
}

// skillLocked is true when the master switch or the skill's group is off: the
// page shows the skill's controls disabled.
func skillLocked(doc document.Doc, m skill.Manifest) bool {
	return skillSwitchOff(doc, m.Source) != ""
}

// responseCacheOn reads the answer cache's master switch.
func responseCacheOn(doc document.Doc) bool {
	raw, ok := doc.GetRaw("responseCache")
	return ok && gjson.Get(raw, "enabled").Type == gjson.True
}

// cacheWrite decides what a write of the responseCache object stores. While the
// cache is off after the write only its switch moves: the other fields keep what
// is stored, because the page shows them disabled. keep is false when nothing
// should be stored at all.
func cacheWrite(stored string, hasStored bool, val string) (out string, keep bool) {
	sw := gjson.Get(val, "enabled")
	on := sw.Type == gjson.True
	if !sw.Exists() {
		on = hasStored && gjson.Get(stored, "enabled").Type == gjson.True
	}
	if on {
		return val, true
	}
	if !sw.Exists() {
		return "", false
	}
	base := "{}"
	if hasStored && gjson.Valid(stored) {
		base = stored
	}
	out, err := sjson.Set(base, "enabled", false)
	return out, err == nil
}

// withPatch is the settings as a write would leave them.
func withPatch(cur document.Doc, patch map[string]string) document.Doc {
	for _, k := range slices.Sorted(maps.Keys(patch)) {
		_ = cur.SetRaw(k, patch[k])
	}
	return cur
}

// The kinds of key a skill owns.
const (
	ownerEnabled = iota
	ownerMode
	ownerField
)

// skillOwnership is the installed skill a settings key belongs to, and which of
// its keys it is: the switch, the routing mode, or a config field.
type skillOwnership struct {
	m    skill.Manifest
	kind int
	f    skill.Field
}

// skillKeyOwner resolves a settings key against the installed skills.
func (h *Settings) skillKeyOwner(key string) (skillOwnership, bool) {
	if h.Skills == nil {
		return skillOwnership{}, false
	}
	if m := reSkillKey.FindStringSubmatch(key); m != nil {
		if man, ok := h.Skills.Find(m[1]); ok {
			if m[2] == "Enabled" {
				return skillOwnership{m: man, kind: ownerEnabled}, true
			}
			return skillOwnership{m: man, kind: ownerMode}, true
		}
	}
	for _, man := range h.Skills.List() {
		if man.LegacyEnabledKey == key {
			return skillOwnership{m: man, kind: ownerEnabled}, true
		}
		for _, f := range man.Config {
			if skill.SettingKey(man, f) == key {
				return skillOwnership{m: man, kind: ownerField, f: f}, true
			}
		}
	}
	return skillOwnership{}, false
}
