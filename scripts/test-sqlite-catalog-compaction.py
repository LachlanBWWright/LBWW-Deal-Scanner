#!/usr/bin/env python3
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import unittest

ROOT=Path(__file__).resolve().parent.parent

class CompactionTest(unittest.TestCase):
    def test_rebuild_keeps_queries_receipts_live_jobs_and_fts(self):
        with tempfile.TemporaryDirectory() as directory:
            path=Path(directory)/'test.db'
            c=sqlite3.connect(path)
            c.executescript('''
                CREATE TABLE Listing(id TEXT PRIMARY KEY, title TEXT,lastDetailAt DATETIME);
                CREATE TABLE Query(id TEXT PRIMARY KEY, config TEXT);
                INSERT INTO Query VALUES ('saved-query','unchanged');
                INSERT INTO Listing(id,title) VALUES ('live','active');
                CREATE TABLE QueryListingState(queryId TEXT, listingId TEXT, lastNotifiedAt TEXT,status TEXT,firstMatchedAt DATETIME,lastEvaluatedAt DATETIME,lastRejectedReason TEXT,lastMatchedAt DATETIME,PRIMARY KEY(queryId,listingId));
                INSERT INTO QueryListingState VALUES ('saved-query','live','notification-receipt','notified',NULL,CURRENT_TIMESTAMP,NULL,NULL);
                CREATE TABLE CashConvertersDetailJob(id TEXT PRIMARY KEY, listingId TEXT, completedAt TEXT,stage TEXT DEFAULT 'initial',dueAt DATETIME DEFAULT CURRENT_TIMESTAMP,createdAt DATETIME DEFAULT '2026-01-01',priority INTEGER DEFAULT 10);
                CREATE TABLE CashConvertersListingMeta(listingId TEXT PRIMARY KEY,createdAt DATETIME DEFAULT '2026-01-01',sourceStatus TEXT DEFAULT 'available',lastSeenSweepId INTEGER DEFAULT 1);
                CREATE TABLE CashConvertersSearchDoc(listingId TEXT PRIMARY KEY, title TEXT, description TEXT);
                CREATE VIRTUAL TABLE CashConvertersSearchFts USING fts5(title,description,content='CashConvertersSearchDoc',content_rowid='rowid');
            ''')
            for i in range(200):
                ident='live' if i==0 else 'orphan-'+str(i)
                c.execute('INSERT INTO CashConvertersDetailJob(id,listingId,completedAt) VALUES (?,?,?)',(str(i),ident,'receipt'))
                c.execute('INSERT INTO CashConvertersListingMeta(listingId) VALUES (?)',(ident,))
                c.execute('INSERT INTO CashConvertersSearchDoc VALUES (?,?,?)',(ident,'retained' if i==0 else 'discarded','metadata '*200))
            c.execute("INSERT INTO CashConvertersSearchFts(CashConvertersSearchFts) VALUES ('rebuild')")
            c.commit();c.close()
            result=subprocess.run(['python3',str(ROOT/'scripts/compact-sqlite-catalog.py'),'--database',str(path),'--cleanup-trigger',str(ROOT/'goserver/internal/models/sql/listing_catalog_cleanup.sql'),'--offline'],capture_output=True,text=True)
            self.assertEqual(result.returncode,0,result.stdout+result.stderr)
            c=sqlite3.connect(path)
            self.assertEqual(c.execute('SELECT * FROM Query').fetchall(),[('saved-query','unchanged')])
            self.assertEqual(c.execute('SELECT COUNT(*) FROM CashConvertersDetailJob').fetchone()[0],0)
            self.assertEqual(c.execute('SELECT detailStagesDone FROM CashConvertersListingMeta').fetchone()[0],31)
            self.assertEqual(c.execute('SELECT queryId,listingId,lastNotifiedAt FROM QueryListingState').fetchall(),[('saved-query','live','notification-receipt')])
            self.assertEqual(c.execute("SELECT COUNT(*) FROM CashConvertersSearchFts WHERE CashConvertersSearchFts MATCH 'discarded'").fetchone()[0],0)
            self.assertEqual(c.execute("SELECT COUNT(*) FROM CashConvertersSearchFts WHERE CashConvertersSearchFts MATCH 'retained'").fetchone()[0],1)
            self.assertEqual(len(list(Path(directory).glob('*.before-cleanup-*'))),1)
            failed_path=Path(directory)/'failed.db'
            original=next(Path(directory).glob('test.db.before-cleanup-*'))
            failed_path.write_bytes(original.read_bytes())
            invalid_trigger=Path(directory)/'invalid.sql'
            invalid_trigger.write_text('INVALID SQL;')
            failed=subprocess.run(['python3',str(ROOT/'scripts/compact-sqlite-catalog.py'),'--database',str(failed_path),'--cleanup-trigger',str(invalid_trigger),'--offline'],capture_output=True,text=True)
            self.assertNotEqual(failed.returncode,0)
            untouched=sqlite3.connect(failed_path)
            self.assertEqual(untouched.execute('SELECT COUNT(*) FROM CashConvertersDetailJob').fetchone()[0],200)
            untouched.close()
            self.assertEqual(list(Path(directory).glob('failed.db.compact-*')),[])
            c.execute("DELETE FROM Listing WHERE id='live'");c.commit()
            self.assertEqual(c.execute('SELECT COUNT(*) FROM CashConvertersDetailJob').fetchone()[0],0)
            c.close()

if __name__=='__main__':unittest.main()
