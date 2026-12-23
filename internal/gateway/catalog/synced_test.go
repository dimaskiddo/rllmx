package catalog

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

func TestSyncedModelsReadsOnlyAWellFormedListOfTheSameProvider(t *testing.T) {
	synced := map[string]string{
		"a": `{"provider":"a","models":[{"id":"x"},{"id":""},{"id":"y"}]}`,
		"b": `{"provider":"other","models":[{"id":"x"}]}`,
		"c": `not json`,
	}
	for provider, want := range map[string][]string{"a": {"x", "y"}, "b": nil, "c": nil, "missing": nil} {
		if got := syncedModels(synced, provider); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", provider, got, want)
		}
	}
}

func TestASyncedListKeepsTheReferenceShapeAndRoundTrips(t *testing.T) {
	l := NewSyncedList("p", []string{"a", "b"}, time.UnixMilli(1700000000000))
	raw, err := codec.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"provider":"p","models":[{"id":"a"},{"id":"b"}],"syncedAt":1700000000000}`
	if string(raw) != want {
		t.Fatalf("%s, want %s", raw, want)
	}
	if got := syncedIDs(string(raw), "p"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("%v", got)
	}
}

func TestASavedListSkipsEmptyAndRepeatedIdsAndIsCapped(t *testing.T) {
	ids := []string{"a", "", "b", "a"}
	for i := 0; i < MaxSyncedModels+10; i++ {
		ids = append(ids, "m"+strconv.Itoa(i))
	}
	l := NewSyncedList("p", ids, time.Unix(1, 0))
	if len(l.Models) != MaxSyncedModels || l.Models[0].ID != "a" || l.Models[1].ID != "b" || l.Models[2].ID != "m0" {
		t.Fatalf("%d models, head %+v", len(l.Models), l.Models[:3])
	}
}
