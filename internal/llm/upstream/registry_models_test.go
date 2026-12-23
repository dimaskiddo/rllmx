package upstream

import (
	"testing"
	"testing/fstest"
)

func TestTheModelIndexResolvesRowsAndWireIDs(t *testing.T) {
	reg, err := Load(fstest.MapFS{"data/a.json": mapFile(
		`{"id":"a","category":"apikey","transport":{"baseUrl":"https://x.example/v1"},` +
			`"models":[{"id":"m1","upstreamId":"wire-1"},{"id":"m2"}]}`)}, "data")
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := reg.Model("a", "m1"); !ok || m.UpstreamID != "wire-1" {
		t.Errorf("m1: %+v %v", m, ok)
	}
	if _, ok := reg.Model("a", "none"); ok {
		t.Error("an unlisted model was found")
	}
	if _, ok := reg.Model("zz", "m1"); ok {
		t.Error("a model of an unknown provider was found")
	}
	for _, tc := range []struct{ id, model, want string }{
		{"a", "m1", "wire-1"}, {"a", "m2", "m2"}, {"a", "none", "none"}, {"zz", "m1", "m1"},
	} {
		if got := reg.WireModel(tc.id, tc.model); got != tc.want {
			t.Errorf("WireModel(%s, %s) = %s, want %s", tc.id, tc.model, got, tc.want)
		}
	}
}

func TestAnEmptyRegistryAnswersWithoutPanicking(t *testing.T) {
	reg := &Registry{}
	if _, ok := reg.Model("a", "m"); ok {
		t.Error("found a model")
	}
	if got := reg.WireModel("a", "m"); got != "m" {
		t.Errorf("%q", got)
	}
}
