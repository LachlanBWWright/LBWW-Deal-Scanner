package query

import (
	"context"
	"time"
)

// RecordScannerInvocation counts calls, including empty or disabled scanner
// returns. It deliberately does not call them complete scans of every query.
func (q *Query) RecordScannerInvocation(ctx context.Context, scanner string, started, finished time.Time, returnedError bool) error {
	errors := 0
	if returnedError {
		errors = 1
	}
	return q.db.WithContext(ctx).Exec(`INSERT INTO scanner_daily_coverages
 (scanner,day,invocations,returned_errors,last_started_at,last_finished_at) VALUES (?,?,1,?,?,?)
 ON CONFLICT(scanner,day) DO UPDATE SET invocations=invocations+1,
 returned_errors=returned_errors+excluded.returned_errors,
 last_started_at=MAX(last_started_at,excluded.last_started_at),last_finished_at=MAX(last_finished_at,excluded.last_finished_at)`, scanner, started.UTC().Format("2006-01-02"), errors, started.UTC(), finished.UTC()).Error
}

type AgentScannerCoverage struct {
	Scanner        string `json:"scanner"`
	Invocations    int    `json:"invocationsInUTCDayBuckets"`
	ReturnedErrors int    `json:"returnedErrorsInUTCDayBuckets"`
	DaysObserved   int    `json:"daysWithInvocations"`
	FirstDay       string `json:"firstRecordedDayInPeriod"`
	LastStartedAt  string `json:"lastStartedAt"`
	LastFinishedAt string `json:"lastFinishedAt"`
}

func scannerNamesForQueryType(site string) []string {
	switch site {
	case "ebay":
		return []string{"Ebay"}
	case "gumtree":
		return []string{"Gumtree"}
	case "salvos":
		return []string{"Salvos"}
	case "cashConverters":
		return []string{"Cash Converters"}
	case "steamMarket":
		return []string{"Steam Market"}
	case "csMarket":
		return []string{"CS Market"}
	case "csTradeBot":
		return []string{"CS Trade", "Loot Farm", "Trade It"}
	}
	return nil
}
