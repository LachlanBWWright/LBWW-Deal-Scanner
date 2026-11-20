package query

import (
	"context"
	"fmt"
	"strings"
	"time"

	"dealscanner/internal/models"
	"gorm.io/plugin/dbresolver"
)

// AgentListingExample describes an observed asking price, never a sold price.
// Prices are selected at or before the state evaluation, not from future data.
type AgentListingExample struct {
	QueryID              string     `json:"-"`
	ListingID            string     `json:"listingId"`
	Category             string     `json:"category"`
	Title                string     `json:"title"`
	TitleTruncated       bool       `json:"titleTruncated"`
	DescriptionExcerpt   *string    `json:"descriptionExcerpt"`
	DescriptionTruncated bool       `json:"descriptionTruncated"`
	URL                  string     `json:"url"`
	TotalPrice           *float64   `json:"totalPrice"`
	Currency             *string    `json:"currency"`
	ObservedAt           *time.Time `json:"observedAt"`
	EvaluatedAt          time.Time  `json:"evaluatedAt"`
	RejectedReason       *string    `json:"rejectedReason"`
	NearMiss             bool       `json:"nearMissWithinTenPercentOfCurrentMax"`
}

type AgentCatalogCoverage struct {
	LastSuccessfulRequest *time.Time `json:"lastSuccessfulRequestAt"`
	LastCompletedSweep    *time.Time `json:"lastCompletedSweepAt"`
	LastErrorAt           *time.Time `json:"lastErrorAt"`
	Scope                 string     `json:"scope"`
}

type AgentQueryEvidence struct {
	RejectedAttempts      int64                  `json:"rejectedEvaluationAttemptsInPeriod"`
	AboveMaxAttempts      int64                  `json:"aboveMaxEvaluationAttemptsInPeriod"`
	RejectionHistoryScope string                 `json:"rejectionHistoryScope"`
	ScannerCoverage       []AgentScannerCoverage `json:"scannerInvocations"`
	CoverageScope         string                 `json:"coverageScope"`
	QueryID               string                 `json:"queryId"`
	Evaluated             int                    `json:"distinctListingsLastEvaluatedInPeriod"`
	LastNotified          int                    `json:"distinctListingsLastNotifiedInPeriod"`
	AboveMax              int                    `json:"currentlyRejectedAboveMaxLastEvaluatedInPeriod"`
	EvaluationDays        int                    `json:"daysRepresentedByLatestEvaluations"`
	LastEvaluated         string                 `json:"lastEvaluatedAt,omitempty"`
	Coverage              string                 `json:"coverage"`
	Catalog               *AgentCatalogCoverage  `json:"catalogCoverage,omitempty"`
	Examples              []AgentListingExample  `json:"examples"`
}

// AgentQueryEvidenceFor aggregates selected queries and hydrates at most 90 recent
// listings per query, returning three per category from that bounded sample.
// Latest-state counts are not scan-run totals.
func (q *Query) AgentQueryEvidenceFor(ctx context.Context, queries []QueryItem, cutoff time.Time) ([]AgentQueryEvidence, error) {
	if len(queries) > 500 {
		return nil, fmt.Errorf("too many queries for one export; filter by site (maximum 500)")
	}
	evidence := make([]AgentQueryEvidence, 0, len(queries))
	if len(queries) == 0 {
		return evidence, nil
	}
	ids := make([]string, 0, len(queries))
	index := make(map[string]int, len(queries))
	hasCash := false
	for _, item := range queries {
		index[item.QueryId] = len(evidence)
		ids = append(ids, item.QueryId)
		evidence = append(evidence, AgentQueryEvidence{QueryID: item.QueryId, Coverage: "No retained evaluation evidence in this period; scan coverage is unknown.", Examples: []AgentListingExample{}})
		hasCash = hasCash || item.Type == "cashConverters"
	}
	var aggregates []struct {
		QueryID        string
		Evaluated      int
		LastNotified   int
		AboveMax       int
		EvaluationDays int
		LastEvaluated  string
	}
	weight, table := "1", "QueryListingState"
	if _, projected := q.db.Get(evidenceProjectionKey); projected {
		weight, table = "sampleCount", "AgentActivity"
	}
	aggregateSQL := fmt.Sprintf(`SELECT "queryId" AS query_id,
 SUM(CASE WHEN "lastEvaluatedAt" >= ? THEN %s ELSE 0 END) AS evaluated,
 SUM(CASE WHEN "lastNotifiedAt" >= ? THEN %s ELSE 0 END) AS last_notified,
 SUM(CASE WHEN "lastEvaluatedAt" >= ? AND "lastRejectedReason" = 'AboveMaxPrice' THEN %s ELSE 0 END) AS above_max,
 COUNT(DISTINCT CASE WHEN "lastEvaluatedAt" >= ? THEN date("lastEvaluatedAt") END) AS evaluation_days,
 MAX("lastEvaluatedAt") AS last_evaluated
 FROM "%s" WHERE "queryId" IN ? AND ("lastEvaluatedAt" >= ? OR "lastNotifiedAt" >= ?)
 GROUP BY "queryId"`, weight, weight, weight, table)
	err := q.db.WithContext(ctx).Raw(aggregateSQL, cutoff, cutoff, cutoff, cutoff, ids, cutoff, cutoff).Scan(&aggregates).Error
	if err != nil {
		return nil, err
	}
	for _, aggregate := range aggregates {
		n, ok := index[aggregate.QueryID]
		if !ok {
			continue
		}
		e := &evidence[n]
		e.Evaluated = aggregate.Evaluated
		e.LastNotified = aggregate.LastNotified
		e.AboveMax = aggregate.AboveMax
		e.EvaluationDays = aggregate.EvaluationDays
		e.LastEvaluated = aggregate.LastEvaluated
		if e.Evaluated > 0 {
			e.Coverage = "Retained listing evaluations observed; days count reflects latest states only, not completed scans or historical daily coverage."
		}
	}
	compactHistory := q.db.Migrator().HasTable(&models.QueryEvaluationDaily{})
	if compactHistory {
		var daily []struct {
			QueryID  string
			Attempts int64
			AboveMax int64
		}
		if err := q.db.WithContext(ctx).Raw(`SELECT queryId AS query_id,SUM(attempts) AS attempts,SUM(CASE WHEN reason='AboveMaxPrice' THEN attempts ELSE 0 END) AS above_max FROM QueryEvaluationDaily WHERE queryId IN ? AND day>=date(?) GROUP BY queryId`, ids, cutoff).Scan(&daily).Error; err != nil {
			return nil, err
		}
		for i := range evidence {
			evidence[i].RejectionHistoryScope = "UTC-day recorded rejection attempts for never-matched/non-notified listings, with at most 32 examples per query; these are not distinct-listing totals. Durable distinct-state counts cover retained match/notification history."
		}
		for _, row := range daily {
			if i, ok := index[row.QueryID]; ok {
				evidence[i].RejectedAttempts = row.Attempts
				evidence[i].AboveMaxAttempts = row.AboveMax
				if row.Attempts > 0 && evidence[i].Evaluated == 0 {
					evidence[i].Coverage = "Compact rejection evidence is available; counts are recorded attempts, not distinct listings or completed scans."
				}
			}
		}
	}
	// Fetch a bounded recent sample before touching wide listing/observation rows.
	// The supporting query/evaluation index avoids sorting a query's entire history.
	samples := make([]string, 0, len(ids))
	sampleArgs := make([]interface{}, 0, len(ids)*2)
	for _, id := range ids {
		samples = append(samples, `SELECT * FROM (SELECT "queryId","listingId",status,"lastEvaluatedAt","lastRejectedReason" FROM "QueryListingState" WHERE "queryId"=? AND "lastEvaluatedAt">=? ORDER BY "lastEvaluatedAt" DESC,"listingId" LIMIT 90)`)
		sampleArgs = append(sampleArgs, id, cutoff)
	}
	if q.db.Migrator().HasTable(&models.QueryEvaluationSample{}) {
		for _, id := range ids {
			samples = append(samples, `SELECT queryId,listingId,'rejected' AS status,lastEvaluatedAt,reason AS lastRejectedReason FROM QueryEvaluationSample WHERE queryId=? AND lastEvaluatedAt>=?`)
			sampleArgs = append(sampleArgs, id, cutoff)
		}
	}
	var examples []AgentListingExample
	err = q.db.WithContext(ctx).Clauses(dbresolver.Read).Raw(`WITH sample_states AS (`+strings.Join(samples, " UNION ALL ")+` ), candidates AS (
 SELECT s."queryId" AS query_id,s."listingId" AS listing_id,substr(CASE WHEN o.id IS NOT NULL THEN o.title ELSE l.title END,1,500) AS title,
 CASE WHEN length(CASE WHEN o.id IS NOT NULL THEN o.title ELSE l.title END)>500 THEN 1 ELSE 0 END AS title_truncated,
 substr(o.description,1,1000) AS description_excerpt,CASE WHEN length(o.description)>1000 THEN 1 ELSE 0 END AS description_truncated,l."canonicalUrl" AS url,
 o."totalPrice" AS total_price,o.currency,o."observedAt" AS observed_at,
 s."lastEvaluatedAt" AS evaluated_at,s."lastRejectedReason" AS rejected_reason,
 CASE WHEN s."lastRejectedReason" = 'AboveMaxPrice' THEN 'above_max'
 WHEN s.status IN ('matched','notified') THEN 'matched' ELSE 'rejected' END AS category
 FROM sample_states s JOIN "Listing" l ON l.id=s."listingId"
 LEFT JOIN "ListingObservation" o ON o.id=(SELECT recent.id FROM "ListingObservation" recent
 WHERE recent."listingId"=s."listingId" AND recent."observedAt"<=s."lastEvaluatedAt"
 ORDER BY recent."observedAt" DESC,recent.id DESC LIMIT 1)

 ), ranked AS (
 SELECT *,ROW_NUMBER() OVER (PARTITION BY query_id,category ORDER BY
 CASE WHEN category='above_max' THEN COALESCE(total_price,1e30) END ASC,evaluated_at DESC,listing_id) AS rank
 FROM candidates)
 SELECT query_id,listing_id,title,title_truncated,description_excerpt,description_truncated,url,total_price,currency,observed_at,evaluated_at,rejected_reason,category
 FROM ranked WHERE rank<=3 ORDER BY query_id,category,rank`, sampleArgs...).Scan(&examples).Error
	if err != nil {
		return nil, err
	}
	for _, example := range examples {
		n, ok := index[example.QueryID]
		if !ok {
			continue
		}
		max := queries[n].MaxPrice
		example.NearMiss = example.Category == "above_max" && max != nil && *max > 0 && example.TotalPrice != nil && *example.TotalPrice > *max && *example.TotalPrice <= *max*1.1
		evidence[n].Examples = append(evidence[n].Examples, example)
	}
	var scannerCoverage []AgentScannerCoverage
	names := []string{}
	seen := make(map[string]bool)
	for _, item := range queries {
		for _, name := range scannerNamesForQueryType(item.Type) {
			if !seen[name] {
				names = append(names, name)
				seen[name] = true
			}
		}
	}
	if len(names) > 0 {
		if err := q.db.WithContext(ctx).Raw(`SELECT scanner,SUM(invocations) AS invocations,SUM(returned_errors) AS returned_errors,COUNT(*) AS days_observed,MIN(day) AS first_day,MAX(last_started_at) AS last_started_at,MAX(last_finished_at) AS last_finished_at FROM scanner_daily_coverages WHERE scanner IN ? AND day>=? GROUP BY scanner`, names, cutoff.UTC().Format("2006-01-02")).Scan(&scannerCoverage).Error; err != nil {
			return nil, err
		}
	}
	for n, item := range queries {
		evidence[n].ScannerCoverage = []AgentScannerCoverage{}
		evidence[n].CoverageScope = "Scanner-level invocation telemetry begins with this release, in UTC-day buckets including the cutoff day. A call may be disabled, empty, or hide query-level errors; it is not proof this query was fully scanned. Missing records mean unknown coverage."
		for _, coverage := range scannerCoverage {
			for _, name := range scannerNamesForQueryType(item.Type) {
				if coverage.Scanner == name {
					evidence[n].ScannerCoverage = append(evidence[n].ScannerCoverage, coverage)
				}
			}
		}
	}
	if hasCash {
		var states []models.CashConvertersScanState
		if err := q.db.WithContext(ctx).Order("updatedAt DESC").Limit(1).Find(&states).Error; err != nil {
			return nil, err
		}
		if len(states) > 0 {
			state := states[0]
			coverage := &AgentCatalogCoverage{LastSuccessfulRequest: state.LastSuccessfulRequestAt, LastCompletedSweep: state.LastSweepCompletedAt, LastErrorAt: state.LastErrorAt, Scope: "Global Cash Converters catalog discovery; not per-query or a guarantee of complete detail evaluation."}
			for n, item := range queries {
				if item.Type == "cashConverters" {
					evidence[n].Catalog = coverage
				}
			}
		}
	}
	return evidence, nil
}
