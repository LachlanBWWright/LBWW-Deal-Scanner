package models

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyQueueRequiresExplicitMigrationWithoutBulkStartupWork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE CashConvertersDetailJob(id TEXT PRIMARY KEY,listingId TEXT,stage TEXT); INSERT INTO CashConvertersDetailJob VALUES('1','same','initial'),('2','same','plus_5m')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	opened, err := Open("file:"+path, "")
	if err == nil || !strings.Contains(err.Error(), "explicit compact-storage migration") {
		t.Fatalf("legacy startup: %v %v", opened, err)
	}
	db, err = sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var jobs, created int
	if err := db.QueryRow("SELECT COUNT(*) FROM CashConvertersDetailJob").Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name='QueryEvaluationDaily'").Scan(&created); err != nil {
		t.Fatal(err)
	}
	if jobs != 2 || created != 0 {
		t.Fatalf("startup altered legacy data: jobs=%d new tables=%d", jobs, created)
	}
}
