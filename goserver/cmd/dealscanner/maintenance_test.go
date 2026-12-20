package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"dealscanner/internal/db/query"
	"dealscanner/internal/scanners"
)

type fakeStore struct {
	freeBytes   int64
	pruneResult query.RetentionPruneResult
	pruneErr    error
	pruneCalls  int
	vacuumCalls int
	vacuumErr   error
	onVacuum    func()
}

func (f *fakeStore) PruneDatabase(_ context.Context, _ time.Time, _ query.RetentionPolicy) (query.RetentionPruneResult, error) {
	f.pruneCalls++
	return f.pruneResult, f.pruneErr
}

func (f *fakeStore) DatabaseFreeBytes(_ context.Context) (int64, error) {
	return f.freeBytes, nil
}

func (f *fakeStore) VacuumDatabase(_ context.Context) error {
	f.vacuumCalls++
	if f.onVacuum != nil {
		f.onVacuum()
	}
	return f.vacuumErr
}

const testMinFreeMB = 2048

func newTestMaintenance(store *fakeStore, volumeFree *uint64) *passMaintenance {
	m := newPassMaintenance(store, "/data/dealscanner.db", testMinFreeMB, query.RetentionPolicy{}, 24, true)
	m.freeBytes = func(string) (uint64, error) { return *volumeFree, nil }
	m.now = func() time.Time { return time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC) }
	return m
}

func TestBetweenPassesHealthyVolumeRunsRetentionAndProceeds(t *testing.T) {
	store := &fakeStore{freeBytes: 0}
	free := uint64(10) << 30
	m := newTestMaintenance(store, &free)

	if err := m.BetweenPasses(context.Background()); err != nil {
		t.Fatalf("BetweenPasses() error = %v, want nil", err)
	}
	if store.pruneCalls != 1 {
		t.Fatalf("prune calls = %d, want 1", store.pruneCalls)
	}
	if store.vacuumCalls != 0 {
		t.Fatalf("vacuum calls = %d, want 0 when there are no free pages", store.vacuumCalls)
	}
}

func TestBetweenPassesSkipsWhenVolumeStaysFull(t *testing.T) {
	store := &fakeStore{freeBytes: 64 << 20}
	free := uint64(100) << 20
	m := newTestMaintenance(store, &free)

	err := m.BetweenPasses(context.Background())
	if !errors.Is(err, scanners.ErrPassSkipped) {
		t.Fatalf("BetweenPasses() error = %v, want ErrPassSkipped", err)
	}
	if store.pruneCalls != 1 {
		t.Fatalf("prune must run on a low volume even when not due; calls = %d", store.pruneCalls)
	}
	if store.vacuumCalls != 1 {
		t.Fatalf("vacuum calls = %d, want 1 to reclaim free pages on a low volume", store.vacuumCalls)
	}
}

func TestBetweenPassesProceedsWhenVacuumRecoversSpace(t *testing.T) {
	store := &fakeStore{freeBytes: 512 << 20}
	free := uint64(100) << 20
	store.onVacuum = func() { free = uint64(8) << 30 }
	m := newTestMaintenance(store, &free)

	if err := m.BetweenPasses(context.Background()); err != nil {
		t.Fatalf("BetweenPasses() error = %v, want nil after vacuum recovered space", err)
	}
}

func TestBetweenPassesReportsPruneFailureWithoutSkippingWhenSpaceIsFine(t *testing.T) {
	store := &fakeStore{pruneErr: errors.New("boom")}
	free := uint64(10) << 30
	m := newTestMaintenance(store, &free)

	err := m.BetweenPasses(context.Background())
	if err == nil {
		t.Fatal("BetweenPasses() error = nil, want prune error")
	}
	if errors.Is(err, scanners.ErrPassSkipped) {
		t.Fatalf("prune failure on a healthy volume must not skip the pass: %v", err)
	}
}

func TestBetweenPassesRetentionDisabledStillReclaims(t *testing.T) {
	store := &fakeStore{freeBytes: 512 << 20}
	free := uint64(10) << 30
	m := newTestMaintenance(store, &free)
	m.retentionEnabled = false

	if err := m.BetweenPasses(context.Background()); err != nil {
		t.Fatalf("BetweenPasses() error = %v", err)
	}
	if store.pruneCalls != 0 {
		t.Fatalf("prune calls = %d, want 0 when retention is disabled", store.pruneCalls)
	}
	if store.vacuumCalls != 1 {
		t.Fatalf("vacuum calls = %d, want 1 for a large freelist", store.vacuumCalls)
	}
}

func TestBetweenPassesWithoutLocalVolumeSkipsFreeSpaceCheck(t *testing.T) {
	store := &fakeStore{}
	free := uint64(0)
	m := newPassMaintenance(store, "", testMinFreeMB, query.RetentionPolicy{}, 24, true)
	m.freeBytes = func(string) (uint64, error) { return free, nil }
	m.now = time.Now

	if err := m.BetweenPasses(context.Background()); err != nil {
		t.Fatalf("BetweenPasses() error = %v, want nil when database is not a local file", err)
	}
}
