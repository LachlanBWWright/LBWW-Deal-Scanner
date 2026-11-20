package ozbargain

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type observation struct {
	DealID   string `gorm:"primaryKey"`
	Bucket   int    `gorm:"primaryKey;index:oz_baseline,priority:1"`
	Category string `gorm:"index:oz_baseline,priority:2"`
	Net      int
	At       time.Time `gorm:"index;index:oz_baseline,priority:3"`
}
type feedCache struct {
	URL         string `gorm:"primaryKey"`
	ETag        string
	Modified    string
	Body        []byte
	NextAttempt time.Time
}
type alert struct {
	DealID      string `gorm:"primaryKey"`
	Title       string
	URL         string
	Reason      string
	State       string `gorm:"index:oz_pending,priority:1"`
	CreatedAt   time.Time
	NextAttempt time.Time `gorm:"index:oz_pending,priority:2"`
	Attempts    int
}
type metadata struct {
	Key   string `gorm:"primaryKey"`
	Value bool
}

type Store struct{ db *gorm.DB }

func OpenStore(path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
		return nil, err
	}
	// Create with private permissions before SQLite opens the file.
	file, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: absolute, RawQuery: "_journal_mode=WAL&_busy_timeout=5000&_synchronous=NORMAL&_txlock=immediate"}
	db, err := gorm.Open(sqlite.Open(uri.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	if err := db.AutoMigrate(&Deal{}, &observation{}, &momentumSample{}, &feedCache{}, &alert{}, &metadata{}); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}
func (s *Store) Close() error {
	pool, err := s.db.DB()
	if err != nil {
		return err
	}
	return pool.Close()
}

func (s *Store) cache(ctx context.Context, address string) (feedCache, error) {
	cache := feedCache{URL: address}
	err := s.db.WithContext(ctx).Where("url = ?", address).Find(&cache).Error
	return cache, err
}

// record commits observations and validators together: a failed DB write cannot
// advance an ETag and lose observations behind a subsequent HTTP 304.
func (s *Store) record(ctx context.Context, deals []Deal, caches []feedCache, now time.Time, options Options) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var primed metadata
		if err := tx.Where("key = ?", "primed").Find(&primed).Error; err != nil {
			return err
		}
		var currentDeals []Deal
		var snapshots []observation
		var momentumSnapshots []momentumSample
		for _, current := range deals {
			var previous Deal
			if err := tx.Where("id = ?", current.ID).Find(&previous).Error; err != nil {
				return err
			}
			current = observeMomentum(current, previous, now, options)
			current.FromNew = current.FromNew || previous.FromNew
			current.UpdatedAt = now
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&current).Error; err != nil {
				return err
			}
			age := now.Sub(current.PublishedAt)
			if age < 0 || age > options.MaxAge {
				continue
			}
			currentDeals = append(currentDeals, current)
			if current.FromNew {
				snapshots = append(snapshots, observation{DealID: current.ID, Bucket: int(age / (15 * time.Minute)), Category: current.Category, Net: current.Positive - current.Negative, At: now})
				momentumSnapshots = append(momentumSnapshots, momentumSample{DealID: current.ID, Bucket: int(age / (5 * time.Minute)), Category: current.Category, AgeSeconds: age.Seconds(), At: now, Net: current.Positive - current.Negative, RecentNet: current.RecentNet, RecentSeconds: current.RecentSeconds})
			}
		}
		// Include the current unfiltered feed in the momentum comparison, including
		// during warm-up. Every candidate sees the same cohort, excluding itself.
		if len(momentumSnapshots) > 0 {
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(&momentumSnapshots, 100).Error; err != nil {
				return err
			}
		}
		for _, current := range currentDeals {
			reason, err := qualify(tx, current, now, options)
			if err != nil {
				return err
			}
			if reason == "" {
				continue
			}
			state := "observed"
			if options.Notify {
				state = "queued"
			}
			if !primed.Value {
				state = "suppressed"
			}
			candidate := alert{DealID: current.ID, Title: current.Title, URL: current.URL, Reason: reason, State: state, CreatedAt: now, NextAttempt: now}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "deal_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"title", "url", "reason", "state", "created_at", "next_attempt", "attempts"}),
				Where:     clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Table: "alerts", Name: "state"}, Value: "expired"}}},
			}).Create(&candidate).Error; err != nil {
				return err
			}
		}
		// Preserve the legacy percentile model's previous-poll-only baseline.
		if len(snapshots) > 0 {
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(&snapshots, 100).Error; err != nil {
				return err
			}
		}
		if len(deals) > 0 {
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&metadata{Key: "primed", Value: true}).Error; err != nil {
				return err
			}
		}
		for _, cache := range caches {
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&cache).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func score(db *gorm.DB, deal Deal, bucket int, now time.Time, options Options) (string, error) {
	if !supportedVotes(deal, options) {
		return "", nil
	}
	for _, category := range []string{deal.Category, ""} {
		var stats struct {
			Total int
			Lower int
		}
		query := db.Model(&observation{}).Select("COUNT(*) AS total, COALESCE(SUM(CASE WHEN net < ? THEN 1 ELSE 0 END),0) AS lower", deal.Positive-deal.Negative).
			Where("bucket = ? AND at >= ? AND deal_id <> ?", bucket, now.Add(-options.History), deal.ID)
		scope := "all categories"
		if category != "" {
			query = query.Where("category = ?", category)
			scope = category
		}
		if err := query.Scan(&stats).Error; err != nil {
			return "", err
		}
		if stats.Total < options.MinSamples {
			continue
		}
		percentile := 100 * float64(stats.Lower) / float64(stats.Total)
		if percentile < float64(options.Percentile) {
			return "", nil
		}
		return fmt.Sprintf("+%d / −%d · %s old · above %.0f%% of %d %s deals in the same 15-minute age band", deal.Positive, deal.Negative, now.Sub(deal.PublishedAt).Round(time.Minute), percentile, stats.Total, scope), nil
	}

	return "", nil
}

func (s *Store) prune(ctx context.Context, before time.Time) error {
	// Bounded row counts, never a database deadline or full-table vacuum.
	for _, table := range []string{"observations", "momentum_samples", "deals"} {
		column := "at"
		if table == "deals" {
			column = "updated_at"
		}
		if err := s.db.WithContext(ctx).Exec("DELETE FROM "+table+" WHERE rowid IN (SELECT rowid FROM "+table+" WHERE "+column+" < ? LIMIT 1000)", before).Error; err != nil {
			return err
		}
	}
	// Alert IDs are intentionally retained to deduplicate reposted feed entries.
	return nil
}
