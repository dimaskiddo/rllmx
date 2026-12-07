package skill

import "testing"

// A skill that is not routable carries the mode its manifest gives; a stored
// row cannot change it. A routable skill still takes the row's mode.
func TestAFixedSkillIgnoresAStoredRoutingMode(t *testing.T) {
	fixed := Manifest{ID: "fixed", Hook: "system-prompt", DefaultEnabled: true, RoutingMode: "always"}
	free := Manifest{ID: "free", Hook: "system-prompt", DefaultEnabled: true, Routable: true, RoutingMode: "always"}
	stored := func(string) Setting { return Setting{Mode: "smart", HasMode: true} }
	if _, mode := Switch(fixed, stored, nil); mode != "always" {
		t.Fatalf("a fixed skill took the stored mode %q", mode)
	}
	if _, mode := Switch(free, stored, nil); mode != "smart" {
		t.Fatalf("a routable skill ignored the stored mode %q", mode)
	}
}
