package query

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestDetailQueueDoesNotSortEntireBacklog(t *testing.T) {
	q := setupCcCatalogTestDB(t)
	checked := 0
	if err := q.db.Callback().Query().After("gorm:query").Register("test:queue_plan", func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if !strings.Contains(sql, "FROM CashConvertersDetailJob INDEXED BY") {
			return
		}
		var plan []struct{ Detail string }
		if err := tx.Session(&gorm.Session{NewDB: true}).Raw("EXPLAIN QUERY PLAN "+sql, tx.Statement.Vars...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		for _, step := range plan {
			if strings.Contains(step.Detail, "TEMP B-TREE") {
				t.Errorf("detail queue sorts the backlog before applying LIMIT: %s", step.Detail)
			}
		}
		checked++
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ListDueCashConvertersDetailJobs(context.Background(), 20, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("expected plans for initial and follow-up queues, got %d", checked)
	}
}
