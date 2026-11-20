#!/usr/bin/env python3
"""Offline SQLite rebuild: remove orphan catalogue derivatives, preserve source data.

Stop every writer first. Original is checkpointed and retained as a timestamped
rollback file; no source rows are deleted in place. Never run on an active app.
"""
import argparse
import datetime
import json
import os
from pathlib import Path
import sqlite3
import sys

DERIVED = {'CashConvertersDetailJob', 'CashConvertersListingMeta', 'CashConvertersSearchDoc'}
FTS = 'CashConvertersSearchFts'
RETIRED_JOB_INDEXES = {
 'idx_CashConvertersSearchDoc_last_seen_at','idx_CashConvertersSearchDoc_availability','idx_ListingObservation_listing_id',
 'idx_CashConvertersListingMeta_last_seen_sweep_id','idx_CashConvertersListingMeta_last_listed_at',
 'idx_CashConvertersListingMeta_source_status','idx_CashConvertersListingMeta_missing_suspected_at',
 'idx_CashConvertersListingMeta_missing_verified_at','idx_CashConvertersListingMeta_deleted_at',
 'idx_CashConvertersListingMeta_external_item_id','idx_CashConvertersSearchDoc_source_status',
 'idx_cc_detail_stage','idx_CashConvertersDetailJob_listing_id',
 'idx_CashConvertersDetailJob_due_at','idx_CashConvertersDetailJob_completed_at',
 'idx_cc_detail_due','idx_cc_detail_queue','idx_cc_detail_queue_priority',
 'idx_cc_detail_initial_queue','idx_cc_detail_followup_queue',
}
HERE = Path(__file__).resolve().parent


def quoted(name):
    return '"' + name.replace('"', '""') + '"'


def compact(path, trigger_path, rollback_path=None):
    path = Path(path).resolve(strict=True)
    trigger_sql = Path(trigger_path).read_text()
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%SZ')
    target = path.with_name(path.name + '.compact-' + stamp)
    backup = Path(rollback_path) if rollback_path else path.with_name(path.name + '.before-cleanup-' + stamp)
    if target.exists() or backup.exists():
        return 'Output or backup already exists'
    original_size = path.stat().st_size
    if os.statvfs(path.parent).f_bavail * os.statvfs(path.parent).f_frsize < original_size * 0.75:
        return 'Insufficient free space for a compact copy plus index sorting'
    source = sqlite3.connect(str(path), timeout=5)
    if source.execute("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_cc_pending_listing')").fetchone()[0]:
        source.close()
        return 'Database already uses compact storage; no migration was performed'
    checkpoint = source.execute('PRAGMA wal_checkpoint(TRUNCATE)').fetchone()
    if checkpoint[0] != 0:
        source.close()
        return 'Database has active readers/writers; checkpoint failed'
    # Caller has stopped the service. Hold its writer reservation throughout the
    # rebuild so an accidental second writer cannot create an inconsistent copy.
    source.execute('BEGIN IMMEDIATE')
    schema = source.execute("SELECT type,name,sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY rowid").fetchall()
    tables = [(name, sql) for kind, name, sql in schema if kind == 'table' and not name.startswith('sqlite_') and name != FTS and not name.startswith(FTS + '_')]
    unknown_virtual = [name for name, sql in tables if 'CREATE VIRTUAL TABLE' in sql.upper()]
    if unknown_virtual:
        source.rollback()
        source.close()
        return 'Unsupported additional virtual tables: ' + ', '.join(unknown_virtual)
    destination = None
    try:
        destination = sqlite3.connect(str(target))
        os.chmod(target, 0o600)
        destination.execute('PRAGMA foreign_keys=OFF')
        destination.execute('PRAGMA synchronous=FULL')
        destination.execute('PRAGMA cache_size=-131072')
        destination.execute('PRAGMA temp.cache_size=-98304')
        destination.execute('ATTACH DATABASE ? AS original', (path.as_uri() + '?mode=ro',))
        destination.execute('PRAGMA original.cache_size=-65536')
        print('Preparing compact ownership and pending-job projections', flush=True)
        destination.executescript((HERE/'sqlite-compact-state.sql').read_text())
        destination.execute('BEGIN')
        report = {}
        for name, sql in tables:
            print('Copying ' + name, flush=True)
            destination.execute(sql)
            fields = [r[1] for r in destination.execute('PRAGMA main.table_xinfo(' + quoted(name) + ')') if r[6] == 0]
            if 'WITHOUT ROWID' not in sql.upper() and 'rowid' not in fields:
                fields.insert(0, 'rowid')
            columns = ','.join(quoted(f) for f in fields)
            select_columns = ','.join('s.' + quoted(f) for f in fields)
            predicate = ''
            if name in DERIVED:
                predicate = ' WHERE EXISTS (SELECT 1 FROM CompactParents l WHERE l.id=s.listingId)'
            if name == 'QueryListingState':
                predicate = " WHERE NOT (s.status='rejected' AND s.lastNotifiedAt IS NULL AND s.firstMatchedAt IS NULL AND s.lastMatchedAt IS NULL)"
            if name == 'CashConvertersDetailJob':
                predicate += ' AND EXISTS(SELECT 1 FROM CompactPendingIds p WHERE p.id=s.id)'
            cursor = destination.execute('INSERT INTO main.' + quoted(name) + '(' + columns + ') SELECT ' + select_columns + ' FROM original.' + quoted(name) + ' s' + predicate)
            report[name] = cursor.rowcount
            print('Copied ' + name + ': ' + str(cursor.rowcount) + ' rows', flush=True)
        for kind, name, sql in schema:
            if kind == 'index' and not name.startswith(FTS + '_') and name not in RETIRED_JOB_INDEXES:
                print('Building index ' + name, flush=True)
                destination.execute(sql)
        metadata_columns={r[1] for r in destination.execute('PRAGMA table_info(CashConvertersListingMeta)')}
        for name in ['detailStagesDone','detailPriority']:
            if name not in metadata_columns:
                destination.execute('ALTER TABLE CashConvertersListingMeta ADD COLUMN '+name+' INTEGER NOT NULL DEFAULT 0')
        destination.execute("UPDATE CashConvertersListingMeta SET detailPriority=MAX(detailPriority,COALESCE((SELECT priority FROM CompactJobHistory h WHERE h.listingId=CashConvertersListingMeta.listingId),0)),detailStagesDone=detailStagesDone | COALESCE((SELECT resolved FROM CompactJobHistory h WHERE h.listingId=CashConvertersListingMeta.listingId),0)")
        destination.execute("UPDATE CashConvertersListingMeta SET detailStagesDone=detailStagesDone | 1 WHERE EXISTS(SELECT 1 FROM Listing l WHERE l.id=CashConvertersListingMeta.listingId AND l.lastDetailAt IS NOT NULL)")
        destination.execute("UPDATE CashConvertersListingMeta SET detailStagesDone=31 WHERE detailStagesDone>0 AND createdAt<datetime('now','-5 hours') AND NOT EXISTS(SELECT 1 FROM CashConvertersDetailJob j WHERE j.listingId=CashConvertersListingMeta.listingId)")
        destination.executescript((HERE/'sqlite-compact-evidence.sql').read_text())
        for sql in [
            'CREATE UNIQUE INDEX IF NOT EXISTS idx_cc_pending_listing ON CashConvertersDetailJob(listingId)',
            'CREATE INDEX IF NOT EXISTS idx_cc_missing_sweep ON CashConvertersListingMeta(sourceStatus,lastSeenSweepId,listingId)',
            "CREATE INDEX idx_cc_detail_initial_queue ON CashConvertersDetailJob(priority DESC,createdAt DESC,dueAt) WHERE stage='initial'",
            "CREATE INDEX idx_cc_detail_followup_queue ON CashConvertersDetailJob(priority DESC,dueAt) WHERE stage<>'initial'",
            'CREATE INDEX IF NOT EXISTS idx_cc_detail_backlog ON CashConvertersListingMeta(detailStagesDone,detailPriority DESC,createdAt DESC)',
        ]: destination.execute(sql)
        for kind, name, sql in schema:
            if kind == 'table' and name == FTS:
                print('Rebuilding full-text search from retained documents', flush=True)
                destination.execute(sql)
                destination.execute('INSERT INTO CashConvertersSearchFts(CashConvertersSearchFts) VALUES (\'rebuild\')')
        for kind, name, sql in schema:
            if kind in ('trigger', 'view'):
                destination.execute(sql)
        destination.executescript(trigger_sql)
        destination.executescript((Path(trigger_path).parent/'compact_evaluations.sql').read_text())
        destination.commit()
        print('Packing the compact database before validation', flush=True)
        destination.execute('VACUUM main')
        print('Checking compact database structure', flush=True)
        if destination.execute('PRAGMA main.quick_check').fetchall() != [('ok',)]:
            return 'Compact copy failed quick_check; original retained'
        # Existing historical violations must not be introduced or concealed. Abort
        # rather than replacing a DB if preserving its source tables violates FKs.
        print('Checking foreign-key references', flush=True)
        if destination.execute('PRAGMA main.foreign_key_check').fetchone() is not None:
            return 'Compact copy has foreign-key violations; original retained'
        print('Checking full-text index integrity', flush=True)
        if any(kind == 'table' and name == FTS for kind, name, _ in schema):
            destination.execute("INSERT INTO CashConvertersSearchFts(CashConvertersSearchFts, rank) VALUES ('integrity-check', 1)")
            destination.commit()
        print('Checking retained catalogue ownership and row counts', flush=True)
        for table in DERIVED:
            if destination.execute('SELECT EXISTS(SELECT 1 FROM ' + quoted(table) + ' d WHERE NOT EXISTS(SELECT 1 FROM Listing l WHERE l.id=d.listingId))').fetchone()[0]:
                return 'Orphan validation failed: ' + table
        for name, _ in tables:
            if name not in DERIVED and name not in ('QueryListingState','QueryEvaluationDaily','QueryEvaluationSample'):
                original_count = source.execute('SELECT COUNT(*) FROM ' + quoted(name)).fetchone()[0]
                if report[name] != original_count:
                    return 'Preserved row count changed: ' + name
        print('Checking preserved match and notification history', flush=True)
        expected_states=source.execute("SELECT COUNT(*) FROM QueryListingState WHERE NOT (status='rejected' AND lastNotifiedAt IS NULL AND firstMatchedAt IS NULL AND lastMatchedAt IS NULL)").fetchone()[0]
        if destination.execute('SELECT COUNT(*) FROM QueryListingState').fetchone()[0]!=expected_states:
            return 'Notification/match history changed; original retained'
        if destination.execute('SELECT COUNT(*) FROM CashConvertersDetailJob').fetchone()[0]>2000:
            return 'Pending queue exceeds its bound; original retained'
        projected=target.stat().st_size
        if projected>=1_073_741_824:
            return 'Compact database is still >= 1 GiB; original retained (no switch)'
        user_version = source.execute('PRAGMA user_version').fetchone()[0]
        destination.execute('PRAGMA user_version=' + str(user_version))
        destination.commit()
        destination.close()
        source.rollback()
        source.close()
        target_size = target.stat().st_size
        if target_size >= original_size:
            return 'Compact copy did not reduce size; original retained'
        # fsync before the rename; the original remains an independent rollback file.
        with target.open('rb') as handle:
            os.fsync(handle.fileno())
        path.rename(backup)
        try:
            target.rename(path)
        except OSError:
            backup.rename(path)
            raise
        os.chmod(backup, 0o600)
        directory = os.open(path.parent, os.O_DIRECTORY)
        os.fsync(directory)
        os.close(directory)
        print(json.dumps({'before_bytes': original_size, 'after_bytes': target_size, 'saved_bytes': original_size-target_size, 'rollback_database': str(backup), 'retained_rows': report}), flush=True)
        return None
    finally:
        if destination is not None:
            destination.close()
        source.close()
        # A failed validation must not accumulate another multi-GB copy.
        target.unlink(missing_ok=True)
        Path(str(target)+'-journal').unlink(missing_ok=True)



def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--database', required=True)
    parser.add_argument('--cleanup-trigger', required=True)
    parser.add_argument('--offline', required=True, action='store_true', help='Confirm that all writers are stopped')
    parser.add_argument('--rollback-path', help='Explicit rollback filename beside the database')
    args = parser.parse_args()
    if args.rollback_path and Path(args.rollback_path).resolve().parent != Path(args.database).resolve().parent:
        parser.error('Rollback file must be beside the database')
    try:
        error = compact(args.database, args.cleanup_trigger, args.rollback_path)
    except (sqlite3.Error, OSError, ValueError) as error:
        print('Repair failed; original/rollback database retained: ' + str(error), file=sys.stderr)
        return 1
    if error:
        print(error, file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
