CREATE TABLE IF NOT EXISTS QueryEvaluationDaily (
 queryId TEXT NOT NULL,day TEXT NOT NULL,reason TEXT NOT NULL,attempts INTEGER NOT NULL,lastEvaluatedAt DATETIME,
 PRIMARY KEY(queryId,day,reason),CONSTRAINT fk_QueryEvaluationDaily_Query FOREIGN KEY(queryId) REFERENCES "Query"(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS QueryEvaluationSample (
 queryId TEXT NOT NULL,slot INTEGER NOT NULL,listingId TEXT NOT NULL,lastEvaluatedAt DATETIME,reason TEXT,
 PRIMARY KEY(queryId,slot),CONSTRAINT fk_QueryEvaluationSample_Query FOREIGN KEY(queryId) REFERENCES "Query"(id) ON DELETE CASCADE,
 CONSTRAINT fk_QueryEvaluationSample_Listing FOREIGN KEY(listingId) REFERENCES Listing(id) ON DELETE CASCADE
);
INSERT INTO QueryEvaluationDaily(queryId,day,reason,attempts,lastEvaluatedAt)
SELECT queryId,date(lastEvaluatedAt),CASE WHEN lastRejectedReason IN ('AboveMaxPrice','BelowMinPrice','MissingRequiredPhrase','ExcludedPhrase') THEN lastRejectedReason ELSE 'Other' END,COUNT(*),MAX(lastEvaluatedAt)
FROM original.QueryListingState NOT INDEXED WHERE status='rejected' AND lastNotifiedAt IS NULL AND firstMatchedAt IS NULL AND lastMatchedAt IS NULL AND date(lastEvaluatedAt)>=date('now','-28 days')
GROUP BY queryId,date(lastEvaluatedAt),CASE WHEN lastRejectedReason IN ('AboveMaxPrice','BelowMinPrice','MissingRequiredPhrase','ExcludedPhrase') THEN lastRejectedReason ELSE 'Other' END
ON CONFLICT(queryId,day,reason) DO UPDATE SET attempts=attempts+excluded.attempts,lastEvaluatedAt=MAX(lastEvaluatedAt,excluded.lastEvaluatedAt);
INSERT OR REPLACE INTO QueryEvaluationSample(queryId,slot,listingId,lastEvaluatedAt,reason)
SELECT queryId,slot,listingId,lastEvaluatedAt,lastRejectedReason FROM (
 SELECT s.*, (length(listingId)+7*COALESCE(unicode(substr(listingId,-1)),0)+13*COALESCE(unicode(substr(listingId,-2)),0))%32 AS slot,
 ROW_NUMBER() OVER (PARTITION BY queryId,(length(listingId)+7*COALESCE(unicode(substr(listingId,-1)),0)+13*COALESCE(unicode(substr(listingId,-2)),0))%32 ORDER BY lastEvaluatedAt DESC,listingId) AS position
 FROM original.QueryListingState s NOT INDEXED WHERE status='rejected' AND lastNotifiedAt IS NULL AND firstMatchedAt IS NULL AND lastMatchedAt IS NULL AND EXISTS(SELECT 1 FROM Listing l WHERE l.id=s.listingId)
) WHERE position=1;
