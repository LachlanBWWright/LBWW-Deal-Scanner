package query

import (
	"context"
	"dealscanner/internal/models"
	"errors"
	"gorm.io/driver/sqlite"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func seedMissingBacklog(t *testing.T, q *Query, n int) {
	t.Helper()
	for _, sql := range []string{
		`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO Listing(id,source,title,canonicalUrl) SELECT printf('item-%03d',x),'cashConverters','Item','https://example.test/'||x FROM n`,
		`INSERT INTO CashConvertersListingMeta(listingId,lastSeenSweepId,sourceStatus) SELECT id,1,'available' FROM Listing`,
		`INSERT INTO CashConvertersSearchDoc(listingId,title,description,canonicalUrl,availability,sourceStatus) SELECT id,title,'',canonicalUrl,'available','available' FROM Listing`,
	} {
		var args []interface{}
		if sql[0:4] == "WITH" {
			args = append(args, n)
		}
		if err := q.db.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestMissingDetectionCommitsBoundedAtomicBatches(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	seedMissingBacklog(t, q, 205)
	if err := q.db.Exec(`CREATE TRIGGER fail_second_missing_batch BEFORE UPDATE ON CashConvertersSearchDoc WHEN NEW.listingId='item-150' BEGIN SELECT RAISE(ABORT,'injected document failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	err := q.MarkCashConvertersMissingCandidates(context.Background(), 2, time.Now().UTC())
	if err == nil {
		t.Fatal("expected injected failure")
	}
	for _, table := range []string{"CashConvertersListingMeta", "CashConvertersSearchDoc"} {
		var count int64
		if err := q.db.Table(table).Where("sourceStatus='suspected_missing'").Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 100 {
			t.Fatalf("%s: expected first 100 committed and failing batch rolled back, got %d", table, count)
		}
	}
	if err := q.db.Exec(`DROP TRIGGER fail_second_missing_batch`).Error; err != nil {
		t.Fatal(err)
	}
	if err := q.MarkCashConvertersMissingCandidates(context.Background(), 2, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := q.db.Table("CashConvertersSearchDoc").Where("sourceStatus='suspected_missing'").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 205 {
		t.Fatalf("retry did not finish remaining candidates: %d", count)
	}
}

func TestRetentionKeepsCommittedProgressOnLaterBatchFailure(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	if err := q.db.Exec(`INSERT INTO Listing(id,source,title,canonicalUrl) VALUES ('parent','ebay','Item','https://example.test')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := q.db.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<450) INSERT INTO ListingObservation(id,listingId,source,title,observedAt) SELECT printf('obs-%03d',x),'parent','ebay','Item','2020-01-01 00:00:00' FROM n`).Error; err != nil {
		t.Fatal(err)
	}
	if err := q.db.Exec(`CREATE TRIGGER fail_second_retention_batch BEFORE DELETE ON ListingObservation WHEN OLD.id='obs-250' BEGIN SELECT RAISE(ABORT,'injected delete failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	result, err := q.PruneDatabase(context.Background(), time.Now().UTC(), RetentionPolicy{ObservationRetention: time.Hour})
	if err == nil {
		t.Fatal("expected injected failure")
	}
	var remaining int64
	if err := q.db.Table("ListingObservation").Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if result.ListingObservationsDeleted != 200 || remaining != 250 {
		t.Fatalf("lost committed progress: reported=%d remaining=%d", result.ListingObservationsDeleted, remaining)
	}
}

func TestMissingDetectionNeverWritesUnboundedRows(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	seedMissingBacklog(t, q, 205)
	if err := q.db.Callback().Update().After("gorm:update").Register("test:bounded_missing", func(tx *gorm.DB) {
		if tx.RowsAffected > 100 {
			t.Errorf("unbounded missing update: %d rows", tx.RowsAffected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkCashConvertersMissingCandidates(context.Background(), 2, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func TestPersistObservationCancellationWhilePoolIsExhausted(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	pool, err := q.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	held, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := q.PersistListingObservation(ctx, DiscoveredListing{Source: "ebay", CanonicalUrl: "https://example.test"}, time.Now().UTC())
		finished <- err
	}()
	select {
	case err := <-finished:
		if closeErr := held.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		<-finished
		t.Fatal("cancelled persistence waited for transaction acquisition")
	}
}

func TestRetentionCancellationReportsCommittedBatches(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	if err := q.db.Exec(`INSERT INTO Listing(id,source,title,canonicalUrl) VALUES ('parent','ebay','Item','https://example.test')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := q.db.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<450) INSERT INTO ListingObservation(id,listingId,source,title,observedAt) SELECT printf('obs-%03d',x),'parent','ebay','Item','2020-01-01 00:00:00' FROM n`).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := q.db.Callback().Raw().After("gorm:raw").Register("test:cancel_committed_batch", func(tx *gorm.DB) {
		if tx.RowsAffected == 200 {
			cancel()
		}
	}); err != nil {
		t.Fatal(err)
	}
	result, err := q.PruneDatabase(ctx, time.Now().UTC(), RetentionPolicy{ObservationRetention: time.Hour})
	if !errors.Is(err, context.Canceled) || result.ListingObservationsDeleted != 200 {
		t.Fatalf("incorrect committed progress after cancellation: %+v, %v", result, err)
	}
}

func TestRetentionReleasesWriterBetweenBatches(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "fairness.db") + "?_journal_mode=WAL&_busy_timeout=0&_txlock=immediate"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, handle := range []*gorm.DB{db, peer} {
		pool, err := handle.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := pool.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err := db.AutoMigrate(&models.Listing{}, &models.ListingObservation{}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`CREATE TABLE writer_probe(value INTEGER)`,
		`INSERT INTO Listing(id,source,title,canonicalUrl) VALUES ('parent','ebay','Item','https://example.test')`,
		`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<450) INSERT INTO ListingObservation(id,listingId,source,title,observedAt) SELECT printf('obs-%03d',x),'parent','ebay','Item','2020-01-01 00:00:00' FROM n`,
	} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	probes := 0
	if err := db.Callback().Raw().After("gorm:raw").Register("test:interleaved_writer", func(tx *gorm.DB) {
		if tx.RowsAffected != 200 {
			return
		}
		if err := peer.Exec("INSERT INTO writer_probe VALUES (1)").Error; err != nil {
			t.Errorf("retention monopolized writer between batches: %v", err)
		}
		probes++
	}); err != nil {
		t.Fatal(err)
	}
	result, err := Use(db).PruneDatabase(context.Background(), time.Now().UTC(), RetentionPolicy{ObservationRetention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if probes != 2 || result.ListingObservationsDeleted != 450 {
		t.Fatalf("missing interleaved writes: probes=%d deleted=%d", probes, result.ListingObservationsDeleted)
	}
}

func TestCancelledCatalogQueriesDoNotRetryWithFullTableFallback(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	if err := q.db.Callback().Query().Before("gorm:query").Register("test:cancel_fts", func(tx *gorm.DB) {
		calls++
		cancel()
		tx.AddError(context.Canceled)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CountCashConvertersCatalog(ctx, CashConvertersCatalogSearchInput{Text: "camera"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled count, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("cancelled count retried fallback: %d calls", calls)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	calls = 0
	if _, err := q.SearchCashConvertersCatalog(ctx, CashConvertersCatalogSearchInput{Text: "camera"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled search, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("cancelled search retried fallback: %d calls", calls)
	}
}

func TestMissingDocumentUpdateLooksUpOnlySelectedListings(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	seedMissingBacklog(t, q, 205)
	statement := ""
	var args []interface{}
	if err := q.db.Callback().Update().After("gorm:update").Register("test:capture_document_update", func(tx *gorm.DB) {
		if tx.Statement.Table == "CashConvertersSearchDoc" && statement == "" {
			statement = tx.Statement.SQL.String()
			args = append(args, tx.Statement.Vars...)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkCashConvertersMissingCandidates(context.Background(), 2, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if statement == "" {
		t.Fatal("no document update captured")
	}
	var plan []struct{ Detail string }
	if err := q.db.Raw("EXPLAIN QUERY PLAN "+statement, args...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	for _, step := range plan {
		if strings.Contains(step.Detail, "source_status") {
			t.Fatalf("bounded update scans all available documents: %s", step.Detail)
		}
	}
}

func TestRetentionEligibilityUsesCoveringIndexWithoutSorting(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	statement := ""
	var args []interface{}
	if err := q.db.Callback().Raw().After("gorm:raw").Register("test:capture_retention", func(tx *gorm.DB) {
		if strings.HasPrefix(tx.Statement.SQL.String(), "DELETE FROM QueryListingState") {
			statement = tx.Statement.SQL.String()
			args = append(args, tx.Statement.Vars...)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.PruneDatabase(context.Background(), time.Now().UTC(), RetentionPolicy{ListingRetention: time.Hour}); err != nil {
		t.Fatal(err)
	}
	var plan []struct{ Detail string }
	if err := q.db.Raw("EXPLAIN QUERY PLAN "+statement, args...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	covered := false
	for _, step := range plan {
		covered = covered || strings.Contains(step.Detail, "COVERING INDEX")
		if strings.Contains(step.Detail, "TEMP B-TREE") {
			t.Fatalf("retention sorts a backlog before applying its limit: %s", step.Detail)
		}
	}
	if !covered {
		t.Fatal("retention eligibility requires full state-row reads")
	}
}

func TestMissingDetectionProcessesWorkUnitsWithoutTimeouts(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	seedMissingBacklog(t, q, 1105)
	for pass, want := range []int64{1000, 1105} {
		if err := q.MarkCashConvertersMissingCandidates(context.Background(), 2, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		var count int64
		if err := q.db.Table("CashConvertersListingMeta").Where("sourceStatus='suspected_missing'").Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Fatalf("pass %d processed %d candidates, want %d", pass, count, want)
		}
	}
}

func TestRetentionPendingResumesQueueNextPass(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	if err := q.db.Exec(`INSERT INTO Listing(id,source,title,canonicalUrl) VALUES ('parent','ebay','Item','https://example.test')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := q.db.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<2105) INSERT INTO ListingObservation(id,listingId,source,title,observedAt) SELECT printf('obs-%04d',x),'parent','ebay','Item','2020-01-01 00:00:00' FROM n`).Error; err != nil {
		t.Fatal(err)
	}
	result, err := q.PruneDatabase(context.Background(), time.Now().UTC(), RetentionPolicy{ObservationRetention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.ListingObservationsDeleted != 2000 || !result.Pending {
		t.Fatalf("incorrect work-unit progress: %+v", result)
	}
	result, err = q.PruneDatabase(context.Background(), time.Now().UTC(), RetentionPolicy{ObservationRetention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.ListingObservationsDeleted != 105 || result.Pending {
		t.Fatalf("queue did not finish: %+v", result)
	}
}
