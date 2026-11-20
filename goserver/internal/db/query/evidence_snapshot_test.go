package query

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dealscanner/internal/models"
	"gorm.io/gorm"
)

func TestEvidenceSnapshotPreservesCountsAndDoesNotWaitForScanner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	db, err := models.Open("file:"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var plan []struct{ Detail string }
	if err := db.Raw("EXPLAIN QUERY PLAN "+strings.ReplaceAll(evidenceRecentStatesSQL, "live.", ""), "target").Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, row := range plan {
		details = append(details, row.Detail)
	}
	if joined := strings.Join(details, "\n"); !strings.Contains(joined, "idx_query_evidence") || strings.Contains(joined, "TEMP B-TREE") {
		t.Fatalf("recent snapshot samples must seek the ordered query index: %s", joined)
	}
	q := Use(db)
	seedMissingBacklog(t, q, 205)
	now := time.Now().UTC().Truncate(time.Second)
	for _, statement := range []string{
		`INSERT INTO "Query"(id) VALUES('target')`,
		`INSERT INTO QueryListingState(queryId,listingId,source,status,lastEvaluatedAt,lastRejectedReason) SELECT 'target',id,'cashConverters','rejected',?,'AboveMaxPrice' FROM Listing`,
		`INSERT INTO ListingObservation(id,listingId,source,title,description,totalPrice,observedAt) SELECT id,id,'cashConverters',title,'Description',110,? FROM Listing`,
	} {
		var args []interface{}
		if statement != `INSERT INTO "Query"(id) VALUES('target')` {
			args = append(args, now)
		}
		if err := db.Exec(statement, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec("UPDATE ListingObservation SET title=?,description=?", strings.Repeat("猫", 600), strings.Repeat("detail", 250)).Error; err != nil {
		t.Fatal(err)
	}

	snapshot, err := NewEvidenceSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	if err := snapshot.RefreshIfDue(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	max := 100.0
	queries := []QueryItem{{QueryId: "target", Type: "cashConverters", MaxPrice: &max}}
	want, err := q.AgentQueryEvidenceFor(context.Background(), queries, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got, at, err := snapshot.Evidence(context.Background(), queries, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if string(wantJSON) != string(gotJSON) {
		t.Fatalf("snapshot changed evidence\nwant %s\ngot %s", wantJSON, gotJSON)
	}
	if at.IsZero() || got[0].RejectedAttempts != 205 || got[0].Evaluated != 0 {
		t.Fatal("missing generation metadata or aggregate weights")
	}
	var groups int64
	if err := snapshot.reader.Table("AgentActivity").Count(&groups).Error; err != nil {
		t.Fatal(err)
	}
	if groups != 0 {
		t.Fatalf("activity was not compacted: %d groups", groups)
	}
	held := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("UPDATE QueryListingState SET lastRejectedReason='changed'").Error; err != nil {
				close(held)
				return err
			}
			close(held)
			<-release
			return fmt.Errorf("rollback test scan")
		})
	}()
	<-held
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	current, _, readErr := snapshot.Evidence(ctx, queries, now.Add(-time.Hour))
	cancel()
	close(release)
	<-finished
	if readErr != nil || len(current) != 1 || current[0].AboveMaxAttempts != 205 {
		t.Fatalf("snapshot command interfered with scan: %v %+v", readErr, current)
	}
	if err := snapshot.RefreshIfDue(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	// Multiple exact cutoffs must agree, including old evaluations with a recent
	// notification. The snapshot groups timestamps; it does not round into days.
	if err := db.Exec("INSERT INTO QueryListingState(queryId,listingId,source,status,lastEvaluatedAt,lastNotifiedAt) SELECT 'target',id,'cashConverters','notified',?,? FROM Listing WHERE id IN ('item-001','item-002')", now.Add(-48*time.Hour), now.Add(-30*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if err := snapshot.RefreshIfDue(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	for _, period := range []time.Duration{time.Hour, 24 * time.Hour, 72 * time.Hour} {
		expected, err := q.AgentQueryEvidenceFor(context.Background(), queries, now.Add(-period))
		if err != nil {
			t.Fatal(err)
		}
		actual, _, err := snapshot.Evidence(context.Background(), queries, now.Add(-period))
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(expected)
		b, _ := json.Marshal(actual)
		if string(a) != string(b) {
			t.Fatalf("snapshot changed cutoff %s", period)
		}
	}

	// Failed publication must retain a usable previous generation.
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if err := snapshot.RefreshIfDue(cancelled, 0); err == nil {
		t.Fatal("expected cancelled refresh")
	}
	if _, _, err := snapshot.Evidence(context.Background(), queries, now.Add(-time.Hour)); err != nil {
		t.Fatalf("failed refresh lost last good generation: %v", err)
	}
	reloaded, err := NewEvidenceSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	if _, _, err := reloaded.Evidence(context.Background(), queries, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
}
