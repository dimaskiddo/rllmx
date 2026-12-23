package data

import (
	"context"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func TestTheReplayJobDropsExpiredRowsOnTheRetentionCron(t *testing.T) {
	s := store.Migrated(t)
	ctx := context.Background()
	if err := s.Replay().Put(ctx, "k", []byte("v"), time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	jobs := ReplayJobs(func() *repository.Store { return s.Store }, testCrons())
	if len(jobs) != 1 || jobs[0].Cron != settings.DefaultRetention {
		t.Fatalf("%+v", jobs)
	}
	if err := jobs[0].Run(ctx); err != nil {
		t.Fatal(err)
	}
	var n []int64
	if err := s.SQ.DB.Select(&n, `SELECT count(*) FROM "replayEntries"`); err != nil || n[0] != 0 {
		t.Fatalf("%v %v", n, err)
	}
}

func TestTheReplayJobDoesNothingBeforeTheStoreIsOpen(t *testing.T) {
	for _, j := range ReplayJobs(func() *repository.Store { return nil }, testCrons()) {
		if err := j.Run(context.Background()); err != nil {
			t.Fatalf("%s: %v", j.Name, err)
		}
	}
}
