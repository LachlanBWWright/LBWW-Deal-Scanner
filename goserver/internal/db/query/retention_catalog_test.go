package query

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"dealscanner/internal/models"
)

func TestRetentionDeletesCatalogChildrenWithParentAndKeepsLiveJobs(t *testing.T) {
	db, err := models.Open("file:"+filepath.Join(t.TempDir(), "retention.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	now := time.Now().UTC()
	fixtures := []struct {
		id     string
		seen   time.Time
		status string
	}{
		{id: "expired", seen: now.Add(-8 * 24 * time.Hour), status: "confirmed_missing"},
		{id: "old_available", seen: now.Add(-8 * 24 * time.Hour), status: "available"},
		{id: "active", seen: now, status: "available"},
	}
	for _, fixture := range fixtures {
		if err := db.Create(&models.Listing{ID: fixture.id, Source: "cashConverters", CanonicalUrl: "https://example.test/" + fixture.id, Title: fixture.id, FirstSeenAt: fixture.seen, LastSeenAt: fixture.seen}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&models.CashConvertersListingMeta{ListingID: fixture.id, SourceStatus: fixture.status}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&models.CashConvertersSearchDoc{ListingID: fixture.id, Title: fixture.id, Description: "searchable fixture"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&models.CashConvertersDetailJob{ID: fixture.id + "-job", ListingID: fixture.id, Stage: "initial", DueAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	result, err := Use(db).PruneDatabase(context.Background(), now, RetentionPolicy{ListingRetention: 7 * 24 * time.Hour})
	if err != nil || result.ListingsDeleted != 1 {
		t.Fatalf("prune: %+v %v", result, err)
	}
	for _, table := range []string{"CashConvertersDetailJob", "CashConvertersListingMeta", "CashConvertersSearchDoc"} {
		var stale, oldAvailable, live int64
		if err := db.Table(table).Where("listingId = ?", "expired").Count(&stale).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Table(table).Where("listingId = ?", "old_available").Count(&oldAvailable).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Table(table).Where("listingId = ?", "active").Count(&live).Error; err != nil {
			t.Fatal(err)
		}
		if stale != 0 || oldAvailable != 1 || live != 1 {
			t.Errorf("%s retained orphan=%d oldAvailable=%d active=%d", table, stale, oldAvailable, live)
		}
	}
	// With FTS5 enabled the document delete must also remove its search tokens.
	if db.Migrator().HasTable("CashConvertersSearchFts") {
		var stale int64
		if err := db.Raw("SELECT COUNT(*) FROM CashConvertersSearchFts WHERE CashConvertersSearchFts MATCH 'expired'").Scan(&stale).Error; err != nil {
			t.Fatal(err)
		}
		if stale != 0 {
			t.Error("FTS retained deleted document")
		}
	}
}
