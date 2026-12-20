package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"syscall"
	"time"

	"dealscanner/internal/db/query"
	"dealscanner/internal/scanners"
)

const (
	// vacuumMinFreeBytes avoids rewriting the file for a few free pages.
	vacuumMinFreeBytes = 256 << 20
	vacuumInterval     = 24 * time.Hour
)

// maintenanceStore is the database work between scan passes.
type maintenanceStore interface {
	PruneDatabase(ctx context.Context, now time.Time, policy query.RetentionPolicy) (query.RetentionPruneResult, error)
	DatabaseFreeBytes(ctx context.Context) (int64, error)
	VacuumDatabase(ctx context.Context) error
}

// passMaintenance keeps the database volume from filling. Retention prunes old
// rows, VACUUM returns the freed pages to the volume, and when the volume is
// still below the floor the pass is skipped rather than writing into a full disk.
type passMaintenance struct {
	store            maintenanceStore
	retention        query.RetentionPolicy
	retentionEnabled bool
	pruneInterval    time.Duration
	volumeDir        string // empty when the database is not a local file
	minFreeBytes     uint64

	nextPrune  time.Time
	nextVacuum time.Time
	now        func() time.Time
	freeBytes  func(dir string) (uint64, error)
}

func newPassMaintenance(store maintenanceStore, databasePath string, minFreeMB int, retention query.RetentionPolicy, pruneHours int, enabled bool) *passMaintenance {
	volumeDir := ""
	if databasePath != "" {
		volumeDir = filepath.Dir(databasePath)
	}
	return &passMaintenance{
		store:            store,
		retention:        retention,
		retentionEnabled: enabled,
		pruneInterval:    time.Duration(pruneHours) * time.Hour,
		volumeDir:        volumeDir,
		minFreeBytes:     uint64(minFreeMB) << 20,
		now:              time.Now,
		freeBytes:        volumeFreeBytes,
	}
}

// volumeFreeBytes reports space available to unprivileged writers on dir's volume.
func volumeFreeBytes(dir string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, fmt.Errorf("stat volume %s: %w", dir, err)
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

// BetweenPasses returns scanners.ErrPassSkipped (joined with any maintenance
// error) when the volume is still below the free-space floor afterwards.
func (m *passMaintenance) BetweenPasses(ctx context.Context) error {
	now := m.now()
	low, err := m.volumeLow()
	if err != nil {
		log.Printf("Disk check failed: %v", err)
	}

	var errs []error
	if err := m.prune(ctx, now, low); err != nil {
		errs = append(errs, err)
	}
	if err := m.reclaim(ctx, now, low); err != nil {
		errs = append(errs, err)
	}

	if m.volumeDir == "" {
		return errors.Join(errs...)
	}
	free, err := m.freeBytes(m.volumeDir)
	if err != nil {
		errs = append(errs, err)
		return errors.Join(errs...)
	}
	if free < m.minFreeBytes {
		errs = append(errs, fmt.Errorf("%w: %d MiB free on database volume, need %d MiB",
			scanners.ErrPassSkipped, free>>20, m.minFreeBytes>>20))
	}
	return errors.Join(errs...)
}

func (m *passMaintenance) volumeLow() (bool, error) {
	if m.volumeDir == "" {
		return false, nil
	}
	free, err := m.freeBytes(m.volumeDir)
	if err != nil {
		return false, err
	}
	return free < m.minFreeBytes, nil
}

func (m *passMaintenance) prune(ctx context.Context, now time.Time, low bool) error {
	if !m.retentionEnabled || (!low && now.Before(m.nextPrune)) {
		return nil
	}
	result, err := m.store.PruneDatabase(ctx, now, m.retention)
	log.Printf("Between-pass retention: %+v", result)
	if err != nil {
		return fmt.Errorf("retention: %w", err)
	}
	if !result.Pending {
		m.nextPrune = now.Add(m.pruneInterval)
	}
	return nil
}

func (m *passMaintenance) reclaim(ctx context.Context, now time.Time, low bool) error {
	if !low && now.Before(m.nextVacuum) {
		return nil
	}
	free, err := m.store.DatabaseFreeBytes(ctx)
	if err != nil {
		return err
	}
	m.nextVacuum = now.Add(vacuumInterval)
	if !low && free < vacuumMinFreeBytes {
		return nil
	}
	if free == 0 {
		return nil
	}
	if err := m.store.VacuumDatabase(ctx); err != nil {
		return err
	}
	log.Printf("Between-pass vacuum reclaimed up to %d MiB of free pages", free>>20)
	return nil
}
