package query

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dealscanner/internal/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const evidenceProjectionKey = "dealscanner:evidence-projection"

// EvidenceSnapshot publishes immutable, compact reporting generations. Refresh is
// called BETWEEN scan passes; Evidence only reads an already-published generation.
// A request can never start an analytics query against the operational database.
type EvidenceSnapshot struct {
	sourcePath  string
	linkPath    string
	refreshMu   sync.Mutex
	mu          sync.RWMutex
	reader      *gorm.DB
	pool        *sql.DB
	generation  string
	generatedAt time.Time
	closed      bool
}

func NewEvidenceSnapshot(sourcePath string) (*EvidenceSnapshot, error) {
	sourcePath, err := filepath.Abs(sourcePath)
	if err != nil {
		return nil, err
	}
	s := &EvidenceSnapshot{sourcePath: sourcePath, linkPath: sourcePath + ".evidence-current"}
	path, err := filepath.EvalSymlinks(s.linkPath)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if filepath.Dir(path) != filepath.Dir(sourcePath) || !strings.HasPrefix(filepath.Base(path), ".agent-evidence-") {
		return nil, fmt.Errorf("invalid evidence generation path")
	}
	reader, pool, at, err := openEvidenceGeneration(path)
	if err != nil {
		return nil, fmt.Errorf("open saved evidence snapshot: %w", err)
	}
	s.reader, s.pool, s.generatedAt, s.generation = reader, pool, at, path
	return s, nil
}

func (s *EvidenceSnapshot) Close() error {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.pool != nil {
		return s.pool.Close()
	}
	return nil
}

func (s *EvidenceSnapshot) Evidence(ctx context.Context, queries []QueryItem, cutoff time.Time) ([]AgentQueryEvidence, time.Time, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, time.Time{}, fmt.Errorf("evidence snapshot is closed")
	}
	if s.reader == nil {
		return nil, time.Time{}, fmt.Errorf("the first evidence snapshot is being prepared; retry shortly")
	}
	evidence, err := Use(s.reader).AgentQueryEvidenceFor(ctx, queries, cutoff)
	return evidence, s.generatedAt, err
}

// RefreshIfDue never runs on a command path. Failed refreshes retain the last
// complete generation. Publishing waits for existing readers, not for scanners.
func (s *EvidenceSnapshot) RefreshIfDue(ctx context.Context, interval time.Duration) error {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	s.mu.RLock()
	at, closed := s.generatedAt, s.closed
	s.mu.RUnlock()
	if closed {
		return fmt.Errorf("evidence snapshot is closed")
	}
	if !at.IsZero() && time.Since(at) < interval {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(s.sourcePath), ".agent-evidence-*.db")
	if err != nil {
		return err
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		os.Remove(path)
		return err
	}
	keep := false
	defer func() {
		if !keep {
			os.Remove(path)
		}
	}()
	generated := time.Now().UTC()
	if err := buildEvidenceGeneration(ctx, s.sourcePath, path, generated); err != nil {
		return err
	}
	reader, pool, at, err := openEvidenceGeneration(path)
	if err != nil {
		return err
	}
	link := path + ".link"
	if err := os.Symlink(filepath.Base(path), link); err != nil {
		pool.Close()
		return err
	}
	defer os.Remove(link)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Rename(link, s.linkPath); err != nil {
		pool.Close()
		return err
	}
	oldPool, oldPath := s.pool, s.generation
	s.reader, s.pool, s.generatedAt, s.generation = reader, pool, at, path
	keep = true
	if oldPool != nil {
		if err := oldPool.Close(); err != nil {
			return err
		}
	}
	if oldPath != "" && oldPath != path {
		if err := os.Remove(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if info, err := os.Stat(path); err == nil {
		log.Printf("Evidence snapshot published: %d bytes, built in %s", info.Size(), time.Since(generated).Round(time.Millisecond))
	}

	return nil
}

func openEvidenceGeneration(path string) (*gorm.DB, *sql.DB, time.Time, error) {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_query_only=on&_txlock=deferred"}
	pool, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	pool.SetMaxOpenConns(2)
	pool.SetMaxIdleConns(2)
	db, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{Logger: logger.Default.LogMode(logger.Warn)})
	if err != nil {
		pool.Close()
		return nil, nil, time.Time{}, err
	}
	var metadata struct{ GeneratedAt time.Time }
	if err := db.Raw("SELECT generated_at FROM evidence_metadata LIMIT 1").Scan(&metadata).Error; err != nil {
		pool.Close()
		return nil, nil, time.Time{}, err
	}
	if metadata.GeneratedAt.IsZero() {
		pool.Close()
		return nil, nil, time.Time{}, fmt.Errorf("evidence snapshot has no generation time")
	}
	return db.Set(evidenceProjectionKey, true).Session(&gorm.Session{}), pool, metadata.GeneratedAt, nil
}

func buildEvidenceGeneration(ctx context.Context, source, path string, at time.Time) error {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_txlock=deferred&_journal_mode=DELETE&_synchronous=NORMAL"}
	db, err := gorm.Open(sqlite.Open(uri.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Warn)})
	if err != nil {
		return err
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	if err := db.AutoMigrate(&models.CashConvertersScanState{}, &models.ScannerDailyCoverage{}); err != nil {
		return err
	}
	sourceURI := url.URL{Scheme: "file", Path: source, RawQuery: "mode=ro"}
	// The destination uses a deferred transaction: BEGIN IMMEDIATE would attempt
	// to reserve a writer on the attached, deliberately read-only live database.
	return db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		if err := conn.Exec("ATTACH DATABASE ? AS live", sourceURI.String()).Error; err != nil {
			return err
		}
		return conn.Transaction(func(tx *gorm.DB) error {
			for _, statement := range evidenceProjectionSQL {
				if statement == evidenceRecentStatesSQL {
					var ids []string
					if err := tx.Raw(`SELECT id FROM live."Query"`).Scan(&ids).Error; err != nil {
						return err
					}
					for _, id := range ids {
						if err := tx.Exec(statement, id).Error; err != nil {
							return fmt.Errorf("copy recent evidence: %w", err)
						}
					}
					continue
				}
				if err := tx.Exec(statement).Error; err != nil {
					return fmt.Errorf("build evidence projection: %w", err)
				}
			}
			var hasDaily, hasSamples int
			if err := tx.Raw("SELECT COUNT(*) FROM live.sqlite_master WHERE type='table' AND name='QueryEvaluationDaily'").Scan(&hasDaily).Error; err != nil {
				return err
			}
			if err := tx.Raw("SELECT COUNT(*) FROM live.sqlite_master WHERE type='table' AND name='QueryEvaluationSample'").Scan(&hasSamples).Error; err != nil {
				return err
			}
			if hasDaily > 0 {
				if err := tx.Exec(`CREATE TABLE QueryEvaluationDaily(queryId TEXT,day TEXT,reason TEXT,attempts INTEGER,lastEvaluatedAt DATETIME,PRIMARY KEY(queryId,day,reason))`).Error; err != nil {
					return err
				}
				if err := tx.Exec("INSERT INTO QueryEvaluationDaily(queryId,day,reason,attempts,lastEvaluatedAt) SELECT queryId,day,reason,attempts,lastEvaluatedAt FROM live.QueryEvaluationDaily").Error; err != nil {
					return err
				}
			}
			if hasSamples > 0 {
				if err := tx.Exec(`CREATE TABLE QueryEvaluationSample(queryId TEXT,slot INTEGER,listingId TEXT,lastEvaluatedAt DATETIME,reason TEXT,PRIMARY KEY(queryId,slot))`).Error; err != nil {
					return err
				}
				if err := tx.Exec("INSERT INTO QueryEvaluationSample(queryId,slot,listingId,lastEvaluatedAt,reason) SELECT queryId,slot,listingId,lastEvaluatedAt,reason FROM live.QueryEvaluationSample").Error; err != nil {
					return err
				}
				// Hydrate bounded negative examples without scanning wide history.
				if err := tx.Exec(`INSERT OR IGNORE INTO Listing SELECT l.id,substr(l.title,1,501),l.canonicalUrl FROM live.Listing l JOIN QueryEvaluationSample s ON s.listingId=l.id`).Error; err != nil {
					return err
				}
				if err := tx.Exec(`INSERT OR IGNORE INTO ListingObservation SELECT o.id,o.listingId,substr(o.title,1,501),substr(o.description,1,1001),o.totalPrice,o.currency,o.observedAt FROM QueryEvaluationSample s JOIN live.ListingObservation o ON o.id=(SELECT recent.id FROM live.ListingObservation recent WHERE recent.listingId=s.listingId AND recent.observedAt<=s.lastEvaluatedAt ORDER BY recent.observedAt DESC,recent.id DESC LIMIT 1)`).Error; err != nil {
					return err
				}
			}
			var state []models.CashConvertersScanState
			if err := tx.Table("live.CashConvertersScanState").Find(&state).Error; err != nil {
				return err
			}
			if len(state) > 0 {
				if err := tx.Table("CashConvertersScanState").Create(&state).Error; err != nil {
					return err
				}
			}
			if err := tx.Exec("INSERT INTO scanner_daily_coverages(scanner,day,invocations,returned_errors,last_started_at,last_finished_at) SELECT scanner,day,invocations,returned_errors,last_started_at,last_finished_at FROM live.scanner_daily_coverages").Error; err != nil {
				return err
			}
			return tx.Exec("INSERT INTO evidence_metadata(generated_at) VALUES(?)", at).Error
		})
	})
}

// Seek the existing query/evaluation index once per query. A window over the
// entire source history would read every wide state row just to keep 90 of them.
const evidenceRecentStatesSQL = `INSERT INTO QueryListingState("queryId","listingId",status,"lastEvaluatedAt","lastNotifiedAt","lastRejectedReason") SELECT "queryId","listingId",status,"lastEvaluatedAt","lastNotifiedAt","lastRejectedReason" FROM live.QueryListingState WHERE "queryId"=? ORDER BY "lastEvaluatedAt" DESC,"listingId" LIMIT 90`

var evidenceProjectionSQL = []string{
	`CREATE TABLE evidence_metadata(generated_at DATETIME NOT NULL)`,
	`CREATE TABLE AgentActivity("queryId" TEXT,"lastEvaluatedAt" DATETIME,"lastNotifiedAt" DATETIME,"lastRejectedReason" TEXT,sampleCount INTEGER NOT NULL)`,
	`INSERT INTO AgentActivity SELECT "queryId","lastEvaluatedAt","lastNotifiedAt","lastRejectedReason",COUNT(*) FROM live.QueryListingState WHERE "queryId" IN (SELECT id FROM live."Query") GROUP BY "queryId","lastEvaluatedAt","lastNotifiedAt","lastRejectedReason"`,
	`CREATE INDEX activity_query ON AgentActivity("queryId","lastEvaluatedAt","lastNotifiedAt","lastRejectedReason",sampleCount)`,
	`CREATE TABLE QueryListingState("queryId" TEXT,"listingId" TEXT,status TEXT,"lastEvaluatedAt" DATETIME,"lastNotifiedAt" DATETIME,"lastRejectedReason" TEXT,PRIMARY KEY("queryId","listingId"))`,
	evidenceRecentStatesSQL,
	`CREATE INDEX recent_states ON QueryListingState("queryId","lastEvaluatedAt" DESC,"listingId")`,
	`CREATE TABLE Listing(id TEXT PRIMARY KEY,title TEXT,"canonicalUrl" TEXT)`,
	`INSERT INTO Listing SELECT id,substr(title,1,501),"canonicalUrl" FROM live.Listing WHERE id IN (SELECT "listingId" FROM QueryListingState)`,
	`CREATE TABLE ListingObservation(id TEXT PRIMARY KEY,"listingId" TEXT,title TEXT,description TEXT,"totalPrice" REAL,currency TEXT,"observedAt" DATETIME)`,
	`INSERT OR IGNORE INTO ListingObservation SELECT o.id,o."listingId",substr(o.title,1,501),substr(o.description,1,1001),o."totalPrice",o.currency,o."observedAt" FROM QueryListingState s JOIN live.ListingObservation o ON o.id=(SELECT recent.id FROM live.ListingObservation recent WHERE recent."listingId"=s."listingId" AND recent."observedAt"<=s."lastEvaluatedAt" ORDER BY recent."observedAt" DESC,recent.id DESC LIMIT 1)`,
	`CREATE INDEX sample_observations ON ListingObservation("listingId","observedAt" DESC,id DESC)`,
}
