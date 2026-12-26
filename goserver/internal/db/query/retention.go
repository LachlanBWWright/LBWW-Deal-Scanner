package query

import (
	"context"
	"fmt"
	"time"

	"dealscanner/internal/models"
)

type RetentionPolicy struct {
	ObservationRetention time.Duration
	ListingRetention     time.Duration
	TtlRetention         time.Duration
}

type RetentionPruneResult struct {
	ListingObservationsDeleted int64
	QueryListingStatesDeleted  int64
	ListingsDeleted            int64
	Pending                    bool
	TtlItemsDeleted            int64
}

// PruneDatabase runs a work unit of at most 2,000 rows per table, committing
// each 200-row DELETE separately. Pending asks the between-pass scheduler to
// resume next pass. Caller cancellation reports already-committed progress.
func (q *Query) PruneDatabase(ctx context.Context, now time.Time, policy RetentionPolicy) (RetentionPruneResult, error) {
	result := RetentionPruneResult{}
	type pruneStep struct {
		sql     string
		args    []interface{}
		deleted *int64
	}
	steps := []pruneStep{}
	if policy.ObservationRetention > 0 {
		steps = append(steps, pruneStep{
			sql:  `DELETE FROM ListingObservation WHERE rowid IN (SELECT rowid FROM ListingObservation WHERE observedAt < ? ORDER BY observedAt,rowid LIMIT 200)`,
			args: []interface{}{now.Add(-policy.ObservationRetention)}, deleted: &result.ListingObservationsDeleted,
		})
	}
	if policy.ListingRetention > 0 {
		cutoff := now.Add(-policy.ListingRetention)
		listingDeleteSQL := `DELETE FROM Listing WHERE rowid IN (SELECT rowid FROM Listing WHERE lastSeenAt < ? AND NOT EXISTS (SELECT 1 FROM QueryListingState s WHERE s.listingId=Listing.id) AND NOT EXISTS (SELECT 1 FROM ListingObservation o WHERE o.listingId=Listing.id) ORDER BY lastSeenAt,rowid LIMIT 200)`
		if q.db.WithContext(ctx).Migrator().HasTable(&models.CashConvertersListingMeta{}) {
			listingDeleteSQL = `DELETE FROM Listing WHERE rowid IN (SELECT rowid FROM Listing WHERE lastSeenAt < ? AND NOT EXISTS (SELECT 1 FROM QueryListingState s WHERE s.listingId=Listing.id) AND NOT EXISTS (SELECT 1 FROM ListingObservation o WHERE o.listingId=Listing.id) AND (source <> 'cashConverters' OR NOT EXISTS (SELECT 1 FROM CashConvertersListingMeta m WHERE m.listingId=Listing.id AND m.sourceStatus IN ('available', 'suspected_missing'))) ORDER BY lastSeenAt,rowid LIMIT 200)`
		}
		steps = append(steps, pruneStep{
			sql:  `DELETE FROM QueryListingState WHERE rowid IN (SELECT rowid FROM QueryListingState WHERE lastEvaluatedAt < ? AND (lastNotifiedAt IS NULL OR lastNotifiedAt < ?) ORDER BY lastEvaluatedAt LIMIT 200)`,
			args: []interface{}{cutoff, cutoff}, deleted: &result.QueryListingStatesDeleted,
		}, pruneStep{
			sql:  listingDeleteSQL,
			args: []interface{}{cutoff}, deleted: &result.ListingsDeleted,
		})
	}
	if policy.TtlRetention > 0 {
		steps = append(steps, pruneStep{
			sql:  `DELETE FROM TtlItem WHERE rowid IN (SELECT rowid FROM TtlItem WHERE lastUpdated < ? ORDER BY lastUpdated,rowid LIMIT 200)`,
			args: []interface{}{now.Add(-policy.TtlRetention)}, deleted: &result.TtlItemsDeleted,
		})
	}
	for _, step := range steps {
		for page := 0; page < 10; page++ {
			batch := q.db.WithContext(ctx).Exec(step.sql, step.args...)
			if batch.Error != nil {
				return result, batch.Error
			}
			*step.deleted += batch.RowsAffected
			if batch.RowsAffected < 200 {
				break
			}
			if page == 9 {
				result.Pending = true
			}
			if err := yieldMaintenanceWriter(ctx); err != nil {
				return result, err
			}
		}
	}
	return result, nil
}

// A brief cancellable pause gives scanner/API writes a chance between batches.
func yieldMaintenanceWriter(ctx context.Context) error {
	timer := time.NewTimer(5 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// DatabaseFreeBytes reports pages SQLite holds free inside the database file.
// Pruned rows leave these pages behind; they are reused but do not shrink the file.
func (q *Query) DatabaseFreeBytes(ctx context.Context) (int64, error) {
	var pageSize, freePages int64
	if err := q.db.WithContext(ctx).Raw("PRAGMA page_size").Scan(&pageSize).Error; err != nil {
		return 0, fmt.Errorf("read page size: %w", err)
	}
	if err := q.db.WithContext(ctx).Raw("PRAGMA freelist_count").Scan(&freePages).Error; err != nil {
		return 0, fmt.Errorf("read free pages: %w", err)
	}
	return pageSize * freePages, nil
}

// VacuumDatabase rewrites the database file, returning free pages to the volume.
// It needs roughly the database's size in free space while it runs, and must be
// called between scan passes.
func (q *Query) VacuumDatabase(ctx context.Context) error {
	if err := q.db.WithContext(ctx).Exec("VACUUM").Error; err != nil {
		return fmt.Errorf("vacuum database: %w", err)
	}
	return nil
}
