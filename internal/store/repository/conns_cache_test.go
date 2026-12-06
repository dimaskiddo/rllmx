package repository

import (
	"context"
	"sync"
	"testing"
	"time"
)

// The active list is read once and reused, so a write behind the store's back
// is not seen. A write through the store drops the snapshot at once.
func TestTheActiveListIsCachedAndDroppedOnAWrite(t *testing.T) {
	s := newMigrated(t)
	ctx := context.Background()
	active := true
	c := mkConn(t, s, ConnInput{Provider: "p", AuthType: "apikey", Name: "a"})
	if _, err := s.Connections().List(ctx, ConnFilter{Provider: "p", IsActive: &active}); err != nil {
		t.Fatal(err)
	}

	s.exec(t, `UPDATE "providerConnections" SET "name"='direct' WHERE "id"=?`, c.ID)
	again, err := s.Connections().List(ctx, ConnFilter{Provider: "p", IsActive: &active})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 1 || again[0].Name != "a" {
		t.Fatalf("the cached list changed without a write through the store: %+v", again)
	}

	inactive := false
	if _, err := s.Connections().Update(ctx, c.ID, ConnPatch{IsActive: &inactive}); err != nil {
		t.Fatal(err)
	}
	list, err := s.Connections().List(ctx, ConnFilter{Provider: "p", IsActive: &active})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("the list still holds %d rows after the write", len(list))
	}
}

// A caller that changes the returned slice changes nothing of the cache.
func TestTheCachedListIsCopiedForTheCaller(t *testing.T) {
	s := newMigrated(t)
	ctx := context.Background()
	active := true
	mkConn(t, s, ConnInput{Provider: "p", AuthType: "apikey", Name: "a"})
	list, err := s.Connections().List(ctx, ConnFilter{Provider: "p", IsActive: &active})
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	list[0].Name = "changed"
	again, err := s.Connections().List(ctx, ConnFilter{Provider: "p", IsActive: &active})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 1 || again[0].Name != "a" {
		t.Fatalf("the caller's change reached the cache: %+v", again)
	}
}

// Many picks read the snapshot while rotation writes drop it.
func TestTheActiveListServesConcurrentPicks(t *testing.T) {
	s := newMigrated(t)
	ctx := context.Background()
	active := true
	c := mkConn(t, s, ConnInput{Provider: "p", AuthType: "apikey", Name: "a"})
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 20 {
				if _, err := s.Connections().List(ctx, ConnFilter{Provider: "p", IsActive: &active}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Go(func() {
		for range 10 {
			_ = s.Connections().TouchUsageAt(ctx, c.ID, true, time.Now())
		}
	})
	wg.Wait()
}
