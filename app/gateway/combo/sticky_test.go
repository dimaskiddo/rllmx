package combo

import (
	"testing"
	"time"
)

// A session that keeps using its choice keeps it: the reference slides the life
// on every read.
func TestAStickyChoiceStaysAliveWhileItIsUsed(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s := NewSticky()
	s.Put("chain", "s1", "m", now)
	if got := s.Get("chain", "s1", now.Add(time.Hour)); got != "m" {
		t.Fatalf("an hour later: %q", got)
	}
	if got := s.Get("chain", "s1", now.Add(2*time.Hour+30*time.Minute)); got != "m" {
		t.Fatalf("the read did not slide the life: %q", got)
	}
	if got := s.Get("chain", "s1", now.Add(5*time.Hour)); got != "" {
		t.Fatalf("an unused choice outlived its life: %q", got)
	}
}

// Forget drops one session's choice and leaves the others alone.
func TestForgettingOneSessionKeepsTheOthers(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s := NewSticky()
	s.Put("chain", "s1", "a", now)
	s.Put("chain", "s2", "b", now)
	s.Forget("chain", "s1")
	if got := s.Get("chain", "s1", now); got != "" {
		t.Fatalf("s1 kept its choice: %q", got)
	}
	if got := s.Get("chain", "s2", now); got != "b" {
		t.Fatalf("s2 lost its choice: %q", got)
	}
}
