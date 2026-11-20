package query

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dealscanner/internal/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestAgentEvidenceFiltersBoundsSamplesAndPreservesObservationTime(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "evidence.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := db.AutoMigrate(&models.SearchQuery{}, &models.Listing{}, &models.ListingObservation{}, &models.QueryListingState{}, &models.ScannerDailyCoverage{}, &models.CashConvertersScanState{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"target", "other"} {
		if err := db.Create(&models.SearchQuery{ID: id}).Error; err != nil {
			t.Fatal(err)
		}
	}
	reason := "AboveMaxPrice"
	currency := "AUD"
	for n := range 12 {
		id := fmt.Sprintf("listing-%02d", n)
		listing := models.Listing{ID: id, Source: "ebay", Title: fmt.Sprintf("Listing %d", n), CanonicalUrl: "https://example.com/" + id, FirstSeenAt: now, LastSeenAt: now}
		if err := db.Create(&listing).Error; err != nil {
			t.Fatal(err)
		}
		price := float64(101 + n)
		observed := now.Add(-time.Minute)
		description := strings.Repeat("x", 1200)
		observation := models.ListingObservation{ID: "old-" + id, ListingId: id, Source: "ebay", ObservedAt: observed, TotalPrice: &price, Currency: &currency, Title: listing.Title, Description: &description}
		if err := db.Create(&observation).Error; err != nil {
			t.Fatal(err)
		}
		futurePrice := 999.0
		future := observation
		future.ID = "future-" + id
		future.ObservedAt = now.Add(time.Minute)
		future.TotalPrice = &futurePrice
		if err := db.Create(&future).Error; err != nil {
			t.Fatal(err)
		}
		state := models.QueryListingState{QueryId: "target", ListingId: id, Source: "ebay", Status: models.QueryListingStateStatusRejected, LastEvaluatedAt: now, LastRejectedReason: &reason}
		if n >= 6 {
			state.Status = models.QueryListingStateStatusMatched
			state.LastRejectedReason = nil
		}
		if n == 10 {
			state.QueryId = "other"
		}
		if n == 11 {
			state.LastEvaluatedAt = now.Add(-48 * time.Hour)
		}
		if err := db.Create(&state).Error; err != nil {
			t.Fatal(err)
		}
	}
	q := Use(db)
	if err := q.RecordScannerInvocation(context.Background(), "Ebay", now.Add(-time.Minute), now, false); err != nil {
		t.Fatal(err)
	}
	if err := q.RecordScannerInvocation(context.Background(), "Ebay", now, now, true); err != nil {
		t.Fatal(err)
	}
	max := 100.0
	evidence, err := q.AgentQueryEvidenceFor(context.Background(), []QueryItem{{QueryId: "target", Type: "ebay", MaxPrice: &max}}, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence) != 1 {
		t.Fatalf("evidence=%+v", evidence)
	}
	got := evidence[0]
	if got.Evaluated != 10 || got.AboveMax != 6 || got.EvaluationDays != 1 {
		t.Fatalf("incorrect aggregates: %+v", got)
	}
	if len(got.Examples) != 6 {
		t.Fatalf("expected 3 per category, got %d", len(got.Examples))
	}
	above := 0
	for _, example := range got.Examples {
		if example.QueryID != "target" || example.TotalPrice == nil || *example.TotalPrice == 999 || example.ObservedAt == nil || example.ObservedAt.After(now) {
			t.Fatalf("incorrect observation: %+v", example)
		}
		if example.DescriptionExcerpt == nil || len(*example.DescriptionExcerpt) != 1000 || !example.DescriptionTruncated {
			t.Fatalf("description bound not preserved: %+v", example)
		}
		if example.Category == "above_max" {
			above++
			if !example.NearMiss {
				t.Fatalf("closest above-max not labeled: %+v", example)
			}
		}
	}
	if above != 3 {
		t.Fatalf("above-max examples=%d", above)
	}
	if len(got.ScannerCoverage) != 1 || got.ScannerCoverage[0].Invocations != 2 || got.ScannerCoverage[0].ReturnedErrors != 1 {
		t.Fatalf("coverage=%+v", got.ScannerCoverage)
	}
	empty, err := q.AgentQueryEvidenceFor(context.Background(), []QueryItem{{QueryId: "unknown", Type: "ebay"}}, now.Add(-24*time.Hour))
	if err != nil || len(empty) != 1 || empty[0].Evaluated != 0 || len(empty[0].Examples) != 0 {
		t.Fatalf("unknown coverage handling: %+v %v", empty, err)
	}
}
