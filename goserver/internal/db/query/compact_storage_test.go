package query

import (
	"context"
	"dealscanner/internal/models"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCompactRejectionsAreBoundedAndNotificationReceiptsSurvive(t *testing.T) {
	db, err := models.Open("file:"+filepath.Join(t.TempDir(), "compact.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	now := time.Now().UTC()
	if err := db.Create(&models.SearchQuery{ID: "q"}).Error; err != nil {
		t.Fatal(err)
	}
	reason := "AboveMaxPrice"
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("listing-%03d", i)
		if err := db.Create(&models.Listing{ID: id, Source: "cashConverters", Title: id, CanonicalUrl: "https://example.test/" + id, FirstSeenAt: now, LastSeenAt: now}).Error; err != nil {
			t.Fatal(err)
		}
		state := models.QueryListingState{QueryId: "q", ListingId: id, Source: "cashConverters", Status: models.QueryListingStateStatusRejected, LastEvaluatedAt: now, LastRejectedReason: &reason}
		if err := Use(db).UpsertQueryListingState(context.Background(), &state); err != nil {
			t.Fatal(err)
		}
	}
	var states, samples int64
	db.Model(&models.QueryListingState{}).Count(&states)
	db.Model(&models.QueryEvaluationSample{}).Count(&samples)
	var daily models.QueryEvaluationDaily
	if err := db.First(&daily).Error; err != nil {
		t.Fatal(err)
	}
	if states != 0 || samples > 32 || samples == 0 || daily.Attempts != 200 {
		t.Fatalf("states=%d samples=%d attempts=%d", states, samples, daily.Attempts)
	}
	receipt := models.QueryListingState{QueryId: "q", ListingId: "listing-000", Source: "cashConverters", Status: models.QueryListingStateStatusNotified, LastEvaluatedAt: now, FirstMatchedAt: &now, LastNotifiedAt: &now}
	if err := Use(db).UpsertQueryListingState(context.Background(), &receipt); err != nil {
		t.Fatal(err)
	}
	receipt.Status = models.QueryListingStateStatusRejected
	if err := Use(db).UpsertQueryListingState(context.Background(), &receipt); err != nil {
		t.Fatal(err)
	}
	var kept models.QueryListingState
	if err := db.First(&kept).Error; err != nil || kept.LastNotifiedAt == nil {
		t.Fatalf("notification receipt lost: %+v %v", kept, err)
	}
	// Statistics and samples are part of the caller's transaction, not detached writes.
	tx := db.Begin()
	state := models.QueryListingState{QueryId: "q", ListingId: "listing-001", Status: models.QueryListingStateStatusRejected, LastEvaluatedAt: now, LastRejectedReason: &reason}
	if err := tx.Create(&state).Error; err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if err := db.First(&daily).Error; err != nil || daily.Attempts != 200 {
		t.Fatalf("rolled-back rejection changed statistics: %+v %v", daily, err)
	}
}

func TestDetailQueueBoundedDeferredAndLateCompletionSkipsHistoricalRefreshes(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	var ids []string
	for i := 0; i < maxPendingDetailJobs+20; i++ {
		ids = append(ids, fmt.Sprintf("item-%05d", i))
	}
	if err := enqueueCashConvertersDetailJobs(q.db.WithContext(ctx), ids, now.Add(-6*time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	var count int64
	q.db.Model(&models.CashConvertersDetailJob{}).Count(&count)
	if count != maxPendingDetailJobs {
		t.Fatalf("queue size=%d", count)
	}
	jobs, err := q.ListDueCashConvertersDetailJobs(ctx, 1, now)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("load: %v %v", jobs, err)
	}
	id := jobs[0].ListingID
	if err := q.CompleteCashConvertersDetailJob(ctx, jobs[0].ID, now); err != nil {
		t.Fatal(err)
	}
	if err := q.CompleteCashConvertersDetailJob(ctx, jobs[0].ID, now); err != nil {
		t.Fatal(err)
	}
	var meta models.CashConvertersListingMeta
	if err := q.db.Where("listingId=?", id).First(&meta).Error; err != nil || meta.DetailStagesDone != 31 {
		t.Fatalf("terminal receipt: %+v %v", meta, err)
	}
	if err := q.EnqueueCashConvertersDetailJobs(ctx, id, now, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ListDueCashConvertersDetailJobs(ctx, 1, now); err != nil {
		t.Fatal(err)
	}
	q.db.Model(&models.CashConvertersDetailJob{}).Count(&count)
	if count != maxPendingDetailJobs {
		t.Fatalf("deferred work was not admitted: %d", count)
	}
	var requeued int64
	q.db.Model(&models.CashConvertersDetailJob{}).Where("listingId=?", id).Count(&requeued)
	if requeued != 0 {
		t.Fatal("completed listing was requeued")
	}
}

func TestMigratedStorageCompatibility(t *testing.T) {
	path := os.Getenv("DEALSCANNER_COMPACT_DB")
	if path == "" {
		t.Skip("set DEALSCANNER_COMPACT_DB to a disposable migrated database")
	}
	db, err := models.Open("file:"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	q := Use(db)
	jobs, err := q.ListDueCashConvertersDetailJobs(context.Background(), 20, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) > 20 {
		t.Fatal("unbounded delivery batch")
	}
	var pending, queries, samples int64
	db.Model(&models.CashConvertersDetailJob{}).Count(&pending)
	db.Model(&models.SearchQuery{}).Count(&queries)
	db.Model(&models.QueryEvaluationSample{}).Count(&samples)
	if pending > maxPendingDetailJobs || samples > queries*32 {
		t.Fatalf("pending=%d samples=%d queries=%d", pending, samples, queries)
	}
	var saved []models.SearchQuery
	if err := db.Find(&saved).Error; err != nil {
		t.Fatal(err)
	}
	var selected []QueryItem
	for _, query := range saved {
		selected = append(selected, QueryItem{QueryId: query.ID, Type: "cashConverters"})
	}
	evidence, err := q.AgentQueryEvidenceFor(context.Background(), selected, time.Now().UTC().Add(-7*24*time.Hour))
	if err != nil || len(evidence) != len(saved) {
		t.Fatalf("evidence: %d %v", len(evidence), err)
	}
	t.Logf("real migrated database: queries=%d pending=%d rejection samples=%d", queries, pending, samples)
}

func TestDetailStagesUseOnePendingRowAndIdempotentCompletion(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := q.EnqueueCashConvertersDetailJobs(ctx, "test", now, 100); err != nil {
		t.Fatal(err)
	}
	for i := range detailStages {
		at := now.Add(detailDelays[i])
		jobs, err := q.ListDueCashConvertersDetailJobs(ctx, 10, at)
		if err != nil || len(jobs) != 1 || jobs[0].Stage != detailStages[i] {
			t.Fatalf("stage %d: %+v %v", i, jobs, err)
		}
		if err := q.CompleteCashConvertersDetailJob(ctx, jobs[0].ID, at); err != nil {
			t.Fatal(err)
		}
		if err := q.CompleteCashConvertersDetailJob(ctx, jobs[0].ID, at); err != nil {
			t.Fatal(err)
		}
		var count int64
		q.db.Model(&models.CashConvertersDetailJob{}).Count(&count)
		expected := int64(1)
		if i == len(detailStages)-1 {
			expected = 0
		}
		if count != expected {
			t.Fatalf("stage %d: retained %d jobs", i, count)
		}
	}
	var meta models.CashConvertersListingMeta
	if err := q.db.Where("listingId=?", "test").First(&meta).Error; err != nil || meta.DetailStagesDone != 31 {
		t.Fatalf("compact receipt: %+v %v", meta, err)
	}
}
