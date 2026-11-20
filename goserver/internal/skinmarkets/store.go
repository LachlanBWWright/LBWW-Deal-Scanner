package skinmarkets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"dealscanner/internal/notifications"
	_ "github.com/mattn/go-sqlite3"
)

type Store struct{ db *sql.DB }

func OpenStore(path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: absolute, RawQuery: "_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=5000"}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	var applicationID, pageSize, pageCount int
	if err = db.QueryRow("PRAGMA application_id").Scan(&applicationID); err != nil {
		db.Close()
		return nil, err
	}
	if applicationID == 0 {
		var tables int
		if err = db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
			db.Close()
			return nil, err
		}
		if tables != 0 {
			db.Close()
			return nil, fmt.Errorf("skin market database path contains an unrelated database")
		}
	} else if applicationID != 1397442894 {
		db.Close()
		return nil, fmt.Errorf("skin market database belongs to another application")
	}
	if err = db.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
		db.Close()
		return nil, err
	}
	if err = db.QueryRow("PRAGMA page_count").Scan(&pageCount); err != nil {
		db.Close()
		return nil, err
	}
	if pageSize <= 0 || int64(pageSize)*int64(pageCount) > 64<<20 {
		db.Close()
		return nil, fmt.Errorf("skin market database exceeds its 64 MiB limit")
	}
	if _, err = db.Exec(fmt.Sprintf("PRAGMA max_page_count=%d", (64<<20)/pageSize)); err != nil {
		db.Close()
		return nil, err
	}
	_, err = db.Exec(`PRAGMA application_id=1397442894;
 CREATE TABLE IF NOT EXISTS skin_receipts(key TEXT PRIMARY KEY, market TEXT NOT NULL, price INTEGER NOT NULL, state TEXT NOT NULL, payload BLOB NOT NULL, seen INTEGER NOT NULL, expires INTEGER NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, next_attempt INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS skin_pending ON skin_receipts(state,next_attempt);
 CREATE INDEX IF NOT EXISTS skin_seen ON skin_receipts(seen);
 CREATE TABLE IF NOT EXISTS skin_warm(key TEXT PRIMARY KEY);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Warm(ctx context.Context, key string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM skin_warm WHERE key=?)", key).Scan(&n)
	return n == 1, err
}
func (s *Store) SetWarm(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO skin_warm(key) VALUES(?)", key)
	return err
}
func (s *Store) Observe(ctx context.Context, key string, l Listing, n notifications.AppNotification, eligible, allowNew, notify bool, now time.Time) error {
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if len(payload) > 8192 {
		return fmt.Errorf("skin notification exceeds size limit")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var oldPrice int64
	var state string
	err = tx.QueryRowContext(ctx, "SELECT price,state FROM skin_receipts WHERE key=?", key).Scan(&oldPrice, &state)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return err
	}
	if missing {
		state = "idle"
	}
	// Suppressed initial stock can alert on a later price drop. A successfully
	// delivered listing never alerts again for this version of the rule.
	queue := notify && eligible && state != "sent" && state != "pending" && ((missing && allowNew) || (!missing && (state == "rejected" || l.PriceMinor < oldPrice)))
	if state != "sent" && state != "pending" && !eligible {
		state = "rejected"
	}
	if state == "pending" && !eligible {
		state = "rejected"
	}
	if !notify && eligible && state == "rejected" {
		state = "idle"
	}
	if queue {
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM skin_receipts WHERE state='pending'").Scan(&count); err != nil {
			return err
		}
		if count >= 1000 {
			return fmt.Errorf("skin market notification outbox is full")
		}
		state = "pending"
	}
	if state != "pending" {
		payload = []byte{}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO skin_receipts(key,market,price,state,payload,seen,expires) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(key) DO UPDATE SET price=excluded.price,seen=excluded.seen,
 state=excluded.state,payload=excluded.payload,expires=CASE WHEN ? THEN excluded.expires ELSE skin_receipts.expires END,attempts=CASE WHEN ? THEN 0 ELSE skin_receipts.attempts END,next_attempt=CASE WHEN ? THEN 0 ELSE skin_receipts.next_attempt END`, key, l.Market, l.PriceMinor, state, payload, now.Unix(), now.Add(2*time.Minute).Unix(), queue, queue, queue)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Prune(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE skin_receipts SET state='idle',payload=X'' WHERE state='pending' AND expires<?", now.Unix()); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM skin_receipts WHERE seen<?", now.Add(-14*24*time.Hour).Unix()); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM skin_receipts WHERE key IN (SELECT key FROM skin_receipts WHERE state<>'pending' ORDER BY seen DESC LIMIT -1 OFFSET 24000)"); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM skin_warm WHERE rowid NOT IN (SELECT rowid FROM skin_warm ORDER BY rowid DESC LIMIT 2000)")
	return err
}

type pending struct {
	Key      string
	Payload  []byte
	Attempts int
}

func (s *Store) Pending(ctx context.Context, now time.Time) ([]pending, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key,payload,attempts FROM skin_receipts WHERE state='pending' AND next_attempt<=? AND expires>=? ORDER BY seen,key LIMIT 10", now.Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []pending
	for rows.Next() {
		var p pending
		if err = rows.Scan(&p.Key, &p.Payload, &p.Attempts); err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}
func (s *Store) Delivered(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE skin_receipts SET state='sent',payload=X'' WHERE key=?", key)
	return err
}
func (s *Store) Retry(ctx context.Context, p pending, now time.Time) error {
	state := "pending"
	if p.Attempts >= 3 {
		state = "idle"
	}
	_, err := s.db.ExecContext(ctx, "UPDATE skin_receipts SET state=?,attempts=attempts+1,next_attempt=?,payload=CASE WHEN ? THEN payload ELSE X'' END WHERE key=?", state, now.Add(time.Duration(1<<p.Attempts)*10*time.Second).Unix(), state == "pending", p.Key)
	return err
}
