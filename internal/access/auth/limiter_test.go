package auth

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/tests"
)

// instances builds two limiters over one cache, the way two processes share a
// Redis.
func instances(t *testing.T) (a, b *Limiter, fake *tests.Cache) {
	t.Helper()
	fake = tests.NewCache()
	shared := cache.New(fake)
	a, b = NewLimiter(), NewLimiter()
	a.Shared, b.Shared = shared, shared
	return a, b, fake
}

func lockOut(l *Limiter, key string, now time.Time) time.Duration {
	var locked time.Duration
	for i := 0; i < FreeAttempts; i++ {
		_, locked = l.Fail(key, now)
	}
	return locked
}

func TestALockOneInstanceSetsHoldsOnTheOther(t *testing.T) {
	a, b, _ := instances(t)
	now := time.Now()
	locked := lockOut(a, "203.0.113.9", now)
	if locked != lockSteps[0] {
		t.Fatalf("the first lock is %v, want %v", locked, lockSteps[0])
	}
	if got := b.Locked("203.0.113.9", now); got <= 0 || got > lockSteps[0] {
		t.Fatalf("the other instance reports %v for a caller the first locked", got)
	}
	if got := b.Locked("203.0.113.10", now); got != 0 {
		t.Fatalf("an unrelated caller is locked: %v", got)
	}
}

func TestTheLockEndsOnTheOtherInstanceWhenItsTimeIsUp(t *testing.T) {
	a, b, _ := instances(t)
	now := time.Now()
	lockOut(a, "k", now)
	later := now.Add(lockSteps[0] + time.Second)
	if got := b.Locked("k", later); got != 0 {
		t.Fatalf("the lock outlived its time on the other instance: %v", got)
	}
}

func TestASuccessClearsTheSharedLockToo(t *testing.T) {
	a, b, _ := instances(t)
	now := time.Now()
	lockOut(a, "k", now)
	a.Succeed("k")
	if got := b.Locked("k", now.Add(sharedPoll)); got != 0 {
		t.Fatalf("a correct password left a lock on the other instance: %v", got)
	}
}

func TestTheSharedStoreNeverHoldsTheAddress(t *testing.T) {
	a, _, fake := instances(t)
	lockOut(a, "198.51.100.77", time.Now())
	keys := fake.StoreNamed("redis").Keys("")
	if len(keys) == 0 {
		t.Fatal("the lock was not shared")
	}
	for _, k := range keys {
		if strings.Contains(k, "198.51.100.77") {
			t.Fatalf("the shared key names the address: %s", k)
		}
	}
}

func TestALockSurvivesTheSharedStoreFailing(t *testing.T) {
	a, _, fake := instances(t)
	now := time.Now()
	fake.StoreNamed("redis").SetDown(true)
	lockOut(a, "k", now)
	if got := a.Locked("k", now); got <= 0 {
		t.Fatal("a lock vanished when the shared store was down")
	}
	fake.StoreNamed("redis").SetPanics(true)
	if got := a.Locked("k", now.Add(sharedPoll)); got <= 0 {
		t.Fatal("a lock vanished when the shared store panicked")
	}
}

func TestWithoutASharedStoreTheLimiterStaysInProcess(t *testing.T) {
	fake := tests.NewCache()
	a, b := NewLimiter(), NewLimiter()
	a.Shared = cache.New(fake, cache.WithoutShared())
	b.Shared = a.Shared
	lockOut(a, "k", time.Now())
	if got := b.Locked("k", time.Now()); got != 0 {
		t.Fatalf("two processes with no Redis share a lock: %v", got)
	}
	if n := len(fake.StoreNamed("redis").Keys("")); n != 0 {
		t.Fatalf("%d keys reached a store that is not configured", n)
	}
}

func TestTheSharedLockIsReadOncePerPoll(t *testing.T) {
	a, b, fake := instances(t)
	now := time.Now()
	lockOut(a, "k", now)
	b.Locked("k", now)
	before := fake.StoreNamed("redis").Calls["Get"]
	for i := 0; i < 50; i++ {
		b.Locked("k", now.Add(time.Duration(i)*10*time.Millisecond))
	}
	if got := fake.StoreNamed("redis").Calls["Get"] - before; got > 4 {
		t.Fatalf("%d reads of the shared store for one poll window", got)
	}
}

func TestInstancesLockingAtOnceAreRaceFree(t *testing.T) {
	a, b, _ := instances(t)
	now := time.Now()
	var wg sync.WaitGroup
	for _, l := range []*Limiter{a, b} {
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					l.Fail("k", now)
					l.Locked("k", now)
				}
			}()
		}
	}
	wg.Wait()
	if a.Locked("k", now) <= 0 || b.Locked("k", now) <= 0 {
		t.Fatal("a caller that failed 320 times is not locked on both instances")
	}
}
