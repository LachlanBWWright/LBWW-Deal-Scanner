package models

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"
)

func TestCommandReadsWhileScanOwnsWriterAndScannerReadPool(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "isolation.db")
	db, err := Open(dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	writer, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := db.Exec("CREATE TABLE lane_probe(value INTEGER)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO lane_probe VALUES(11)").Error; err != nil {
		t.Fatal(err)
	}
	lanes, err := IsolateLocalDatabase(db, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer lanes.Close()
	// Take every scanner read connection out of circulation as well.
	first, err := lanes.scannerReader.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := lanes.scannerReader.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	held := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- lanes.Scanner.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("UPDATE lane_probe SET value=22").Error; err != nil {
				close(held)
				return err
			}
			var value int
			if err := tx.Raw("SELECT value FROM lane_probe").Scan(&value).Error; err != nil {
				close(held)
				return err
			}
			if value != 22 {
				t.Error("transaction reads escaped onto a replica")
			}
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var value int
	err = lanes.Interactive.WithContext(ctx).Raw("SELECT value FROM lane_probe").Scan(&value).Error
	if err != nil || value != 11 {
		t.Errorf("command blocked behind scanner or saw uncommitted data: value=%d err=%v", value, err)
	}
	// CTE reads must explicitly select the read lane, never the occupied writer.
	err = lanes.Interactive.WithContext(ctx).Clauses(dbresolver.Read).Raw("WITH result AS (SELECT value FROM lane_probe) SELECT value FROM result").Scan(&value).Error
	if err != nil || value != 11 {
		t.Errorf("CTE read was not isolated: %d %v", value, err)
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if err := lanes.Interactive.Raw("SELECT value FROM lane_probe").Scan(&value).Error; err != nil || value != 22 {
		t.Fatalf("committed scanner state not visible: %d %v", value, err)
	}
	if _, err := lanes.interactiveReader.Exec("INSERT INTO lane_probe VALUES(33)"); err == nil {
		t.Fatal("interactive read pool permitted a write")
	}
	if writer.Stats().MaxOpenConnections != 1 {
		t.Fatal("writes are not serialized through one connection")
	}
}
