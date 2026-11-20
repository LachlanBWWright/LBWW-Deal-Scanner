package models

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/plugin/dbresolver"
)

// DatabaseLanes reserves independent read-only connections for scans and commands.
// Both route mutations and whole transactions through the same single writer.
// Readers use WAL snapshots; they never wait for a scanner to release its connection.
type DatabaseLanes struct {
	Scanner           *gorm.DB
	Interactive       *gorm.DB
	scannerReader     *sql.DB
	interactiveReader *sql.DB
}

func (l *DatabaseLanes) Close() error {
	return errors.Join(l.scannerReader.Close(), l.interactiveReader.Close())
}

func LocalSQLitePath(connStr string) (string, error) {
	parsed, err := url.Parse(connStr)
	if err != nil {
		return "", fmt.Errorf("parse database location: %w", err)
	}
	if parsed.Scheme != "file" {
		return "", fmt.Errorf("database is not local SQLite")
	}
	path := parsed.Path
	if path == "" {
		path = parsed.Opaque
	}
	if path == "" || path == ":memory:" || parsed.Query().Get("mode") == "memory" {
		return "", fmt.Errorf("database isolation requires a persistent SQLite file")
	}
	return filepath.Abs(path)
}

// IsolateLocalDatabase is called after migrations, before serving any traffic.
// The caller retains ownership of writer; Close releases only the reader pools.
func IsolateLocalDatabase(writer *gorm.DB, connStr string) (*DatabaseLanes, error) {
	path, err := LocalSQLitePath(connStr)
	if err != nil {
		return nil, err
	}
	pool, err := writer.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	scanner, scannerReader, err := newReadLane(pool, path)
	if err != nil {
		return nil, err
	}
	interactive, interactiveReader, err := newReadLane(pool, path)
	if err != nil {
		scannerReader.Close()
		return nil, err
	}
	return &DatabaseLanes{Scanner: scanner, Interactive: interactive, scannerReader: scannerReader, interactiveReader: interactiveReader}, nil
}

func newReadLane(writer *sql.DB, path string) (*gorm.DB, *sql.DB, error) {
	uri := url.URL{Scheme: "file", Path: path}
	values := url.Values{"mode": {"ro"}, "cache": {"private"}, "_query_only": {"on"}, "_txlock": {"deferred"}, "_foreign_keys": {"on"}, "_busy_timeout": {"5000"}}
	uri.RawQuery = values.Encode()
	reader, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return nil, nil, err
	}
	reader.SetMaxOpenConns(2)
	reader.SetMaxIdleConns(2)
	db, err := gorm.Open(sqlite.Dialector{Conn: writer}, &gorm.Config{Logger: logger.Default.LogMode(logger.Warn)})
	if err != nil {
		reader.Close()
		return nil, nil, err
	}
	if err := db.Use(dbresolver.Register(dbresolver.Config{Sources: []gorm.Dialector{sqlite.Dialector{Conn: writer}}, Replicas: []gorm.Dialector{sqlite.Dialector{Conn: reader}}})); err != nil {
		reader.Close()
		return nil, nil, fmt.Errorf("configure isolated database reads: %w", err)
	}
	return db, reader, nil
}
