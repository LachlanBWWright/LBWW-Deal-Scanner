package discord

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"dealscanner/internal/db/query"
	"dealscanner/internal/models"
	"gorm.io/gorm"
)

func TestAgentPromptUsesReportingSnapshotWhileScannerOwnsWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "isolation.db")
	db, err := models.Open("file:"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	client := query.Use(db)
	if _, err := client.CreateEbayQuery(context.Background(), true, &models.Ebay{Url: "https://www.ebay.com.au/test", MaxPrice: 42}); err != nil {
		t.Fatal(err)
	}
	lanes, err := models.IsolateLocalDatabase(db, "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer lanes.Close()
	snapshot, err := query.NewEvidenceSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	if err := snapshot.RefreshIfDue(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	bot := &Bot{dbClient: query.Use(lanes.Interactive), evidenceSnapshot: snapshot}
	// Any accidental evidence read against the operational DB is a failure.
	if err := lanes.Interactive.Callback().Row().Before("gorm:row").Register("test:no_live_analytics", func(tx *gorm.DB) {
		t.Error("agent request performed live analytics")
	}); err != nil {
		t.Fatal(err)
	}
	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- lanes.Scanner.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("UPDATE Ebay SET maxPrice=99").Error; err != nil {
				close(held)
				return err
			}
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	bundle, readErr := bot.makeAgentBundle(ctx, "ebay", 30)
	cancel()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if readErr != nil {
		t.Fatalf("agent prompt waited for scanner: %v", readErr)
	}
	if len(bundle.Queries) != 1 || bundle.Queries[0].MaxPrice == nil || *bundle.Queries[0].MaxPrice != 42 || bundle.EvidenceAsOf == nil {
		t.Fatalf("inconsistent command snapshot: %+v", bundle)
	}
}
