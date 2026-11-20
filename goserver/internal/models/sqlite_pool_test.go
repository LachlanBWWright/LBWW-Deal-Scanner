package models

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"
)

func TestLocalSQLiteSettingsApplyToEveryPooledConnection(t *testing.T) {
	db, err := Open("file:"+filepath.Join(t.TempDir(), "pool.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	})
	connections := make([]*sql.Conn, 0, 4)
	defer func() {
		for _, connection := range connections {
			if err := connection.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	for n := range 4 {
		connection, err := pool.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		connections = append(connections, connection)
		for _, setting := range []struct {
			name string
			want int
		}{{"foreign_keys", 1}, {"busy_timeout", 5000}, {"synchronous", 1}} {
			var got int
			if err := connection.QueryRowContext(context.Background(), "PRAGMA "+setting.name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != setting.want {
				t.Errorf("connection %d %s=%d want=%d", n, setting.name, got, setting.want)
			}
		}
	}
}

func TestLocalSQLiteDSNPreservesFileOptionsAndEnforcesPoolSafety(t *testing.T) {
	dsn, err := localSQLiteDSN("file:./deals.db?mode=rwc&cache=private&_fk=off&_timeout=0&_journal=DELETE&_sync=OFF&_txlock=deferred")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	parameters, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"mode": "rwc", "cache": "private", "_foreign_keys": "on", "_busy_timeout": "5000", "_journal_mode": "WAL", "_synchronous": "NORMAL", "_txlock": "immediate"} {
		if got := parameters.Get(key); got != want {
			t.Fatalf("%s=%q want=%q", key, got, want)
		}
	}
	for _, alias := range []string{"_fk", "_timeout", "_journal", "_sync"} {
		if parameters.Has(alias) {
			t.Fatalf("conflicting alias %s preserved", alias)
		}
	}
	if _, err := localSQLiteDSN("file:test.db?bad=%zz"); err == nil {
		t.Fatal("malformed URI parameters accepted")
	}
}
