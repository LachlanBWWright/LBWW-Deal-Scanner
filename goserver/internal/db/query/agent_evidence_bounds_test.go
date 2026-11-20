package query

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"dealscanner/internal/models"
	"github.com/mattn/go-sqlite3"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestAgentEvidenceBoundsObservationReadsBeforeRanking(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "bounded.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := db.AutoMigrate(&models.SearchQuery{}, &models.Listing{}, &models.ListingObservation{}, &models.QueryListingState{}, &models.ScannerDailyCoverage{}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(driver interface{}) error {
		sqliteConn, ok := driver.(*sqlite3.SQLiteConn)
		if !ok {
			t.Fatal("unexpected SQLite driver")
			return nil
		}
		return sqliteConn.RegisterFunc("count_evidence_read", func(title string) string { reads++; return title }, false)
	})
	if closeErr := conn.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	statements := []string{
		`INSERT INTO "Query" (id) VALUES ('target')`,
		`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000) INSERT INTO Listing (id,source,title,canonicalUrl) SELECT printf('listing-%04d',x),'ebay','Listing','https://example.com' FROM n`,
		`INSERT INTO ListingObservation (id,listingId,source,title,observedAt,totalPrice) SELECT id,id,'ebay',title,?,100 FROM Listing`,
		`INSERT INTO QueryListingState (queryId,listingId,source,status,lastEvaluatedAt) SELECT 'target',id,'ebay','matched',? FROM Listing`,
		`ALTER TABLE ListingObservation RENAME TO observation_store`,
		`CREATE VIEW ListingObservation AS SELECT id,listingId,source,count_evidence_read(title) AS title,description,observedAt,totalPrice,currency FROM observation_store`,
	}
	for _, statement := range statements {
		var args []interface{}
		if statement == statements[2] || statement == statements[3] {
			args = append(args, now)
		}
		if err := db.Exec(statement, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	evidence, err := Use(db).AgentQueryEvidenceFor(context.Background(), []QueryItem{{QueryId: "target", Type: "ebay"}}, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence) != 1 || evidence[0].Evaluated != 1000 || len(evidence[0].Examples) != 3 {
		t.Fatalf("incorrect evidence: %+v", evidence)
	}
	if reads > 360 {
		t.Fatalf("unbounded observation hydration: %d title reads for three examples", reads)
	}
}
