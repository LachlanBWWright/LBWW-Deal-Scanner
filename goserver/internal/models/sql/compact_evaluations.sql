CREATE TRIGGER IF NOT EXISTS compact_rejected_insert BEFORE INSERT ON QueryListingState
WHEN new.status = 'rejected' AND new.lastNotifiedAt IS NULL AND new.firstMatchedAt IS NULL AND new.lastMatchedAt IS NULL
BEGIN
 INSERT INTO QueryEvaluationDaily(queryId,day,reason,attempts,lastEvaluatedAt)
 VALUES(new.queryId,date(new.lastEvaluatedAt),CASE WHEN new.lastRejectedReason IN ('AboveMaxPrice','BelowMinPrice','MissingRequiredPhrase','ExcludedPhrase') THEN new.lastRejectedReason ELSE 'Other' END,1,new.lastEvaluatedAt)
 ON CONFLICT(queryId,day,reason) DO UPDATE SET attempts=attempts+1,lastEvaluatedAt=MAX(lastEvaluatedAt,excluded.lastEvaluatedAt);
 INSERT INTO QueryEvaluationSample(queryId,slot,listingId,lastEvaluatedAt,reason)
 VALUES(new.queryId,(length(new.listingId)+7*COALESCE(unicode(substr(new.listingId,-1)),0)+13*COALESCE(unicode(substr(new.listingId,-2)),0))%32,new.listingId,new.lastEvaluatedAt,substr(new.lastRejectedReason,1,160))
 ON CONFLICT(queryId,slot) DO UPDATE SET listingId=excluded.listingId,lastEvaluatedAt=excluded.lastEvaluatedAt,reason=excluded.reason WHERE excluded.lastEvaluatedAt>=lastEvaluatedAt;
 DELETE FROM QueryEvaluationDaily WHERE queryId=new.queryId AND day<date(new.lastEvaluatedAt,'-28 days');
 DELETE FROM QueryListingState WHERE queryId=new.queryId AND listingId=new.listingId AND lastNotifiedAt IS NULL AND firstMatchedAt IS NULL AND lastMatchedAt IS NULL;
 SELECT RAISE(IGNORE);
END;
CREATE TRIGGER IF NOT EXISTS compact_rejected_update BEFORE UPDATE ON QueryListingState
WHEN new.status = 'rejected' AND new.lastNotifiedAt IS NULL AND new.firstMatchedAt IS NULL AND new.lastMatchedAt IS NULL
BEGIN
 INSERT INTO QueryEvaluationDaily(queryId,day,reason,attempts,lastEvaluatedAt)
 VALUES(new.queryId,date(new.lastEvaluatedAt),CASE WHEN new.lastRejectedReason IN ('AboveMaxPrice','BelowMinPrice','MissingRequiredPhrase','ExcludedPhrase') THEN new.lastRejectedReason ELSE 'Other' END,1,new.lastEvaluatedAt)
 ON CONFLICT(queryId,day,reason) DO UPDATE SET attempts=attempts+1,lastEvaluatedAt=MAX(lastEvaluatedAt,excluded.lastEvaluatedAt);
 INSERT INTO QueryEvaluationSample(queryId,slot,listingId,lastEvaluatedAt,reason)
 VALUES(new.queryId,(length(new.listingId)+7*COALESCE(unicode(substr(new.listingId,-1)),0)+13*COALESCE(unicode(substr(new.listingId,-2)),0))%32,new.listingId,new.lastEvaluatedAt,substr(new.lastRejectedReason,1,160))
 ON CONFLICT(queryId,slot) DO UPDATE SET listingId=excluded.listingId,lastEvaluatedAt=excluded.lastEvaluatedAt,reason=excluded.reason WHERE excluded.lastEvaluatedAt>=lastEvaluatedAt;
 DELETE FROM QueryEvaluationDaily WHERE queryId=new.queryId AND day<date(new.lastEvaluatedAt,'-28 days');
 DELETE FROM QueryListingState WHERE queryId=old.queryId AND listingId=old.listingId;
 SELECT RAISE(IGNORE);
END;
CREATE TRIGGER IF NOT EXISTS compact_sample_matched_insert AFTER INSERT ON QueryListingState
WHEN new.status <> 'rejected'
BEGIN
 DELETE FROM QueryEvaluationSample WHERE queryId=new.queryId AND listingId=new.listingId;
END;
CREATE TRIGGER IF NOT EXISTS compact_sample_matched_update AFTER UPDATE ON QueryListingState
WHEN new.status <> 'rejected'
BEGIN
 DELETE FROM QueryEvaluationSample WHERE queryId=new.queryId AND listingId=new.listingId;
END;
