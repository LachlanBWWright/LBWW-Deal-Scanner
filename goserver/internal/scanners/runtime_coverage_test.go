package scanners

import (
	"context"
	"errors"
	"testing"
	"time"

	"dealscanner/internal/db/query"
	"dealscanner/internal/models"
	"dealscanner/internal/notifications"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type coverageScanner struct{ err error }

func (scanner coverageScanner) Name() string { return "Ebay" }
func (scanner coverageScanner) Scan(context.Context) ([]notifications.AppNotification, error) {
	return nil, scanner.err
}

func TestTimedScannerPersistsSuccessAndErrorInvocationCounts(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	connection.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := db.AutoMigrate(&models.ScannerDailyCoverage{}); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{dbClient: query.Use(db), scanTimeout: time.Second}
	if _, err := runner.scanWithTimedStatus(context.Background(), coverageScanner{}); err != nil {
		t.Fatal(err)
	}
	expected := errors.New("scanner failed")
	if _, err := runner.scanWithTimedStatus(context.Background(), coverageScanner{err: expected}); !errors.Is(err, expected) {
		t.Fatalf("scanner error lost: %v", err)
	}
	var rows []models.ScannerDailyCoverage
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Invocations != 2 || rows[0].ReturnedErrors != 1 {
		t.Fatalf("coverage=%+v", rows)
	}
}
