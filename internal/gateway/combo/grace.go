package combo

import (
	"container/list"
	"strings"
	"sync"
	"time"
)

// graceLimit bounds the members held out of their combos, so edited combo names
// cannot grow the table without limit.
const graceLimit = 4096

type graceEntry struct {
	key   string
	until time.Time
}

// Grace remembers which members of a combo timed out before their first token,
// and until when the combo skips them. It is process-local and starts empty: a
// restart forgives every member. The list runs oldest write first.
type Grace struct {
	mu    sync.Mutex
	items map[string]*list.Element
	order *list.List // of *graceEntry
}

// NewGrace builds an empty table.
func NewGrace() *Grace {
	return &Grace{items: map[string]*list.Element{}, order: list.New()}
}

// graceKey separates the combo from the member with a byte neither can hold.
func graceKey(combo, member string) string { return combo + "\x00" + member }

// Hold skips member in combo until the given time. A table that is full drops
// its oldest entry.
func (g *Grace) Hold(combo, member string, until time.Time) {
	if g == nil {
		return
	}
	key := graceKey(combo, member)
	g.mu.Lock()
	defer g.mu.Unlock()
	if el, ok := g.items[key]; ok {
		el.Value.(*graceEntry).until = until
		g.order.MoveToBack(el)
		return
	}
	g.items[key] = g.order.PushBack(&graceEntry{key: key, until: until})
	for len(g.items) > graceLimit {
		oldest := g.order.Front()
		g.order.Remove(oldest)
		delete(g.items, oldest.Value.(*graceEntry).key)
	}
}

// Held reports whether member is still skipped in combo at now. An entry that
// has run out is removed.
func (g *Grace) Held(combo, member string, now time.Time) bool {
	if g == nil {
		return false
	}
	key := graceKey(combo, member)
	g.mu.Lock()
	defer g.mu.Unlock()
	el, ok := g.items[key]
	if !ok {
		return false
	}
	if now.Before(el.Value.(*graceEntry).until) {
		return true
	}
	g.order.Remove(el)
	delete(g.items, key)
	return false
}

// Drop forgets one combo's members, for a combo that was edited or renamed.
func (g *Grace) Drop(combo string) {
	if g == nil {
		return
	}
	prefix := combo + "\x00"
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, el := range g.items {
		if strings.HasPrefix(k, prefix) {
			g.order.Remove(el)
			delete(g.items, k)
		}
	}
}

// DropAll forgets every held member, for a settings write that rewrites how
// combos run.
func (g *Grace) DropAll() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.items = map[string]*list.Element{}
	g.order.Init()
}

// len reports how many members are held; a test asserts the bound.
func (g *Grace) len() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.items)
}
