-- Run against the compact destination with the read-only legacy DB as original.
-- Cache the narrow ownership projection; avoid millions of random lookups into
-- the original wide Listing table on a small VM.
CREATE TEMP TABLE CompactParents(id TEXT PRIMARY KEY,lastDetailAt DATETIME) WITHOUT ROWID;
INSERT INTO CompactParents SELECT id,lastDetailAt FROM original.Listing NOT INDEXED;
CREATE TEMP TABLE CompactJobHistory AS
SELECT listingId,MAX(priority) AS priority,
 SUM(CASE WHEN completedAt IS NOT NULL THEN CASE stage WHEN 'initial' THEN 1 WHEN 'plus_5m' THEN 2 WHEN 'plus_10m' THEN 4 WHEN 'plus_60m' THEN 8 WHEN 'plus_300m' THEN 16 ELSE 0 END ELSE 0 END) AS resolved
FROM original.CashConvertersDetailJob NOT INDEXED GROUP BY listingId;
CREATE UNIQUE INDEX temp.compact_history_id ON CompactJobHistory(listingId);
CREATE TEMP TABLE CompactPendingIds AS
SELECT id FROM (
 SELECT j.id,j.priority,j.createdAt,j.stage,
 ROW_NUMBER() OVER (PARTITION BY j.listingId ORDER BY CASE WHEN j.stage='initial' THEN 0 ELSE 1 END,j.dueAt,j.id) AS position
 FROM original.CashConvertersDetailJob j NOT INDEXED JOIN CompactParents l ON l.id=j.listingId
 WHERE j.completedAt IS NULL AND ((j.stage='initial' AND l.lastDetailAt IS NULL) OR (j.stage IN ('plus_5m','plus_10m','plus_60m','plus_300m') AND j.dueAt>CURRENT_TIMESTAMP))
) WHERE position=1 ORDER BY CASE WHEN stage='initial' THEN 0 ELSE 1 END,priority DESC,createdAt DESC LIMIT 2000;
CREATE UNIQUE INDEX temp.compact_pending_id ON CompactPendingIds(id);
