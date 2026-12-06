package providers

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/tests"
)

func cacheValues(over map[string]any) *settings.Config {
	m := map[string]any{
		"database.redis.default.host":     "",
		"database.redis.default.port":     "6379",
		"database.redis.default.database": 0,
	}
	maps.Copy(m, over)
	return tests.Config{Values: m}.Settings()
}

func TestWithNoRedisTheSharedGroupsStayInMemory(t *testing.T) {
	log := &tests.Log{}
	c := New(context.Background(), cacheValues(nil), log, "t").Cache()
	c.Set(cache.Settings, "probe", []byte("v"), time.Minute)
	if got, ok := c.Get(cache.Settings, "probe"); !ok || string(got) != "v" {
		t.Fatalf("got %q, %v", got, ok)
	}
	if len(log.Lines()) != 0 {
		t.Fatalf("a store was reported missing: %v", log.Lines())
	}
}

// A configured host that does not answer at start leaves every group in
// process memory: the cache fails open.
func TestARedisHostThatDoesNotAnswerFallsBackToMemory(t *testing.T) {
	c := New(context.Background(), cacheValues(map[string]any{"database.redis.default.host": "127.0.0.1"}), &tests.Log{}, "t").Cache()
	c.Set(cache.Settings, "probe", []byte("v"), time.Minute)
	if got, ok := c.Get(cache.Settings, "probe"); !ok || string(got) != "v" {
		t.Fatalf("got %q, %v", got, ok)
	}
	if c.Shared() {
		t.Fatal("a store that did not answer reports itself shared")
	}
}

// The warning is the loader's: the configuration gate prints it once at start,
// before any provider is built, and it never repeats a configured value.
func TestANonLoopbackRedisWarnsOnceWithoutAValue(t *testing.T) {
	s, err := settings.LoadCache(tests.Config{Values: map[string]any{
		"database.redis.default.host":     "cache.example.test",
		"database.redis.default.password": "pw-should-not-appear",
		"database.redis.default.port":     "6379",
		"database.redis.default.database": 0,
	}}.Env())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "not this machine") {
		t.Fatalf("warnings = %v", s.Warnings)
	}
	for _, l := range s.Warnings {
		for _, leak := range []string{"cache.example.test", "pw-should-not-appear"} {
			if strings.Contains(l, leak) {
				t.Errorf("the warning repeated %q: %s", leak, l)
			}
		}
	}
}
