package query

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dealscanner/internal/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Reproduce a competing API/background writer committing between the catalogue
// read and its first sighting update. WAL readers must not upgrade stale snapshots.
func TestCashConvertersSightingsWithConcurrentWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contention.db")
	database, err := models.Open("file:"+path+"?_busy_timeout=5000", "")
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Error(err)
		}
	})
	peer, err := gorm.Open(sqlite.Open("file:"+path+"?_busy_timeout=0"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	peerSQL, err := peer.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := peerSQL.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := peer.Exec("CREATE TABLE contention_probe (value INTEGER NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	if err := peer.Exec("INSERT INTO contention_probe VALUES (0)").Error; err != nil {
		t.Fatal(err)
	}
	q := Use(database)
	now := time.Now().UTC()
	summaries := []CashConvertersDiscoveredSummary{{CanonicalURL: "https://www.cashconverters.com.au/item", Title: "Console", Price: 25, TotalPrice: 25}}
	if _, err := q.UpsertCashConvertersSummaries(context.Background(), summaries, 1, 1, now); err != nil {
		t.Fatal(err)
	}
	var injected atomic.Bool
	var peerError error
	if err := database.Callback().Query().After("gorm:query").Register("test:interleave-catalog-writer", func(tx *gorm.DB) {
		if tx.Statement.Table == "CashConvertersSearchDoc" && injected.CompareAndSwap(false, true) {
			peerError = peer.Exec("UPDATE contention_probe SET value=value+1").Error
			if peerError != nil && !strings.Contains(peerError.Error(), "database is locked") {
				tx.AddError(peerError)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	_, err = q.UpsertCashConvertersSummaries(context.Background(), summaries, 2, 2, now.Add(time.Minute))
	if !injected.Load() {
		t.Fatal("concurrent-writer probe did not execute")
	}
	if err != nil {
		t.Fatalf("catalogue sighting refresh failed under concurrent write: %v", err)
	}
	if peerError != nil {
		// With an immediate transaction the competing writer waits until the
		// catalogue transaction ends; its retry must now succeed.
		if err := peer.Exec("UPDATE contention_probe SET value=value+1").Error; err != nil {
			t.Fatal(err)
		}
	}
	var value int
	if err := peer.Raw("SELECT value FROM contention_probe").Scan(&value).Error; err != nil {
		t.Fatal(err)
	}
	if value != 1 {
		t.Fatalf("competing write lost or duplicated: %d", value)
	}
}
