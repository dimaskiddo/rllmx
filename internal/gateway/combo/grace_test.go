package combo

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestGraceHoldsAMemberUntilItsTime(t *testing.T) {
	g := NewGrace()
	now := time.Unix(1000, 0)
	g.Hold("chain", "a/m1", now.Add(time.Minute))
	if !g.Held("chain", "a/m1", now) {
		t.Fatal("a held member is not skipped")
	}
	if g.Held("chain", "a/m2", now) || g.Held("other", "a/m1", now) {
		t.Fatal("the hold leaked to another member or combo")
	}
	if g.Held("chain", "a/m1", now.Add(time.Minute)) {
		t.Fatal("the member is skipped past its time")
	}
	if g.len() != 0 {
		t.Fatal("an expired entry was kept")
	}
}

func TestGraceIsBounded(t *testing.T) {
	g := NewGrace()
	now := time.Unix(1000, 0)
	for i := range graceLimit + 50 {
		g.Hold("chain", fmt.Sprintf("a/m%d", i), now.Add(time.Hour))
	}
	if g.len() != graceLimit {
		t.Fatalf("%d entries, want %d", g.len(), graceLimit)
	}
	if g.Held("chain", "a/m0", now) || !g.Held("chain", fmt.Sprintf("a/m%d", graceLimit+49), now) {
		t.Fatal("the oldest entry did not go first")
	}
}

func TestGraceDropForgetsOneComboOrAll(t *testing.T) {
	g := NewGrace()
	now := time.Unix(1000, 0)
	g.Hold("one", "a/m", now.Add(time.Hour))
	g.Hold("one-more", "a/m", now.Add(time.Hour))
	g.Drop("one")
	if g.Held("one", "a/m", now) || !g.Held("one-more", "a/m", now) {
		t.Fatal("Drop took a combo that shares a prefix")
	}
	g.DropAll()
	if g.len() != 0 {
		t.Fatal("DropAll left entries")
	}
}

func TestANilGraceHoldsNothing(t *testing.T) {
	var g *Grace
	g.Hold("c", "m", time.Now().Add(time.Hour))
	if g.Held("c", "m", time.Now()) {
		t.Fatal("a nil table skipped a member")
	}
	g.Drop("c")
	g.DropAll()
}

func TestGraceIsSafeForConcurrentUse(t *testing.T) {
	g := NewGrace()
	now := time.Unix(1000, 0)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 500 {
				m := fmt.Sprintf("a/m%d", (i*500+j)%50)
				g.Hold("chain", m, now.Add(time.Hour))
				g.Held("chain", m, now)
				if j%100 == 0 {
					g.Drop("chain")
				}
			}
		}()
	}
	wg.Wait()
}
