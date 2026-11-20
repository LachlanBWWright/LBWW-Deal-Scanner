# Database Code Generation (GORM Gen)

This Go project uses [GORM Gen](https://github.com/go-gorm/gen) to generate type-safe, reflection-free query builders for database models.

---

## 🛠️ How to Run Codegen

To regenerate the query builders after model updates:

1. Navigate to the `goserver/` directory:
   ```bash
   cd goserver
   ```
2. Run the generator script:
   ```bash
   go run cmd/gen/main.go
   ```

This updates all generated query builders located in [internal/db/query/](file:///home/lachl/documents/dealscanner/goserver/internal/db/query/).

---

## ➕ Adding or Updating Database Models

Follow these steps when you need to introduce new tables/models or change existing columns:

### 1. Define the Model Struct
Add or edit the model struct in [internal/models/models.go](file:///home/lachl/documents/dealscanner/goserver/internal/models/models.go). Make sure to include GORM tags specifying column mappings and database constraints:

```go
type MyNewModel struct {
    ID        string    `gorm:"primaryKey;column:id"`
    Name      string    `gorm:"column:name"`
    CreatedAt time.Time `gorm:"column:createdAt"`
}

func (MyNewModel) TableName() string {
    return "MyNewModel"
}
```

### 2. Register with GORM Auto-Migration
To ensure GORM automatically creates/modifies the table in SQLite at startup, add the model to the `AutoMigrate` function in [internal/models/db.go](file:///home/lachl/documents/dealscanner/goserver/internal/models/db.go):

```go
// internal/models/db.go
err = db.AutoMigrate(
    ...
    &MyNewModel{},
)
```

### 3. Register with GORM Gen Builder
Add the model to the generator list in [cmd/gen/main.go](file:///home/lachl/documents/dealscanner/goserver/cmd/gen/main.go):

```go
// cmd/gen/main.go
g.ApplyBasic(
    ...
    &models.MyNewModel{},
)
```

### 4. Run Code Generation
Execute the generator to create the helper files:
```bash
go run cmd/gen/main.go
```

---

## 💻 Usage Example

Using the generated query builder ensures compile-time check verification without manual SQL strings or empty interface assertions:

```go
import (
    "context"
    qry "dealscanner/internal/db/query"
)

func FindActiveListings(ctx context.Context) ([]*models.Listing, error) {
    // Access the database using the generated default query manager
    l := qry.Listing
    
    return l.WithContext(ctx).
        Where(l.Price.Lte(100.0)).
        Order(l.CreatedAt.Desc()).
        Find()
}
```


## AI query review commands

The Discord workflow is:

1. `/agentprompt` prepares a research prompt; `/agentexport` exports context only.
   Both accept a site filter and a 1–365 day lookback. `/querysummary` gives a
   short activity summary with the same context attachment.
2. Have your AI return a `dealscanner.query-changes` version 1 object. Each
   exported query has an `editable` object ready to copy into a change's `query`;
   keep its outer `queryId` and `revision` for updates. Export-only IDs, observed
   prices, legacy fields, and settings for another site are rejected inside
   imported query objects.
3. `/agentimport json:...` or `/agentimport file:changes.json` validates and
   previews changes without writing them. Provide exactly one input. Files must
   be `.json` attachments hosted by Discord, with a maximum size of 256 KiB.
   Downloads have a timeout, a streamed size limit, and no redirects. Pasted JSON
   has the same size limit; batches contain 1–50 creates or updates.
4. Read the attached text review: query identities, each before/after field,
   rationale, and notification-routing warnings. `/agentapply token:...`
   approves the entire batch within 15 minutes. Tokens belong to the importing
   user. Normal imports cannot delete queries.

Imports require an explicit boolean `dmOnly`; null is rejected. String settings
such as scan mode and phrase-match modes cannot be null. Optional price bounds
may be null where the site's schema permits it. Updates are full replacements,
not patches. Cash Converters imports support site-wide matching only.

Command authorization reads fresh role settings from the database. A failed
read or missing settings denies commands. An explicitly configured empty command
role retains the existing unrestricted mode; a configured role requires a guild
member with that role. Agent replies and attached exports are ephemeral.

Approval rechecks revisions against uncached database reads inside a write
transaction. A stale query or failed write rolls back the entire batch. Failed
approvals retain their preview until its original expiry; export and preview
again if revisions are stale. Scanner-observed `lastPrice` does not affect a
query's revision. Successful batches commit user-bound receipts with before/after
snapshots and rationale in `applied_query_batches`. Retrying the same apply token
returns its committed result without applying again, even after a lost reply or
restart. Unapplied previews are held in memory and are lost on restart.

Use `/agentaudit receipt:...` to download your batch's settings and application
metadata. `/agentundo receipt:...` prepares an undo preview, requiring a separate
`/agentapply` approval. Undo restores updated settings and removes AI-created
queries **including their dependent query history**; shared catalog observations
are retained. Undo checks that every query still matches the original batch's
committed settings, both at preview and at approval. A changed or deleted query
blocks the entire undo. Undo and the original receipt's reversal marker commit
atomically. Each original receipt can be reversed once; undo receipts cannot
be undone. Older receipts without before/after snapshots cannot be reversed.
Retain receipts to preserve retry protection and audit history.

### Evidence and coverage

Activity is filtered and aggregated in SQL for the selected queries and period.
Examples are selected from the latest 90 listing states per query, then limited to three per query in each category: matched, above maximum
price, and other rejections. Examples include title, a bounded description excerpt, URL, rejection reason,
observation/evaluation times, currency where known, and an observed asking price
at or before evaluation. Titles are capped at 500 characters and descriptions at
1,000, with truncation flags. They are not sold-price evidence. An above-max sample
within 10% of the current query maximum is labeled a near miss; this is a sampled
indicator, not a historical near-miss count or exhaustive search for near misses.
Agent commands read an independent, immutable reporting database. Grouped
activity preserves exact counts and cutoffs while examples are projected once.
`evidenceAsOf` records its generation time; saved query settings remain live.
The projection refreshes between scan passes, at most every fifteen minutes.
Requests never trigger a refresh or fall back to scanning operational history.

Latest-state counts and days represented by latest evaluations are not historical
scan totals. Scanner invocation/error telemetry begins with this release and is
stored in UTC-day buckets in `scanner_daily_coverages`. A scanner call may be
disabled, empty, or conceal individual query failures, so it does not prove a
query was completely scanned. Cash Converters additionally reports global
catalog request/sweep progress. Missing evidence means unknown coverage, not
proof that the query has no opportunities. Listing metadata is untrusted input
to the research prompt. All AI recommendations still require manual review.

Exports are limited to 500 queries and 8 MiB; narrow the site/lookback when needed.
The normal startup migration creates the telemetry table and adds audit/reversal
columns to the receipt table. Discord delivery failures are logged without
silently rerunning writes.

### Local SQLite concurrency

The application reserves two read-only WAL connections for scanners and a
separate two for interactive commands/API reads. All mutations and complete
transactions share a single writer connection. Reads inside transactions remain
on that writer, preserving read-your-writes and revision checks. Source settings
apply foreign keys, a five-second busy timeout and normal synchronous mode; write
transactions reserve the writer with `BEGIN IMMEDIATE`.
Agent reporting uses a different immutable file and pool. Only compact grouped
activity and the latest 90 example candidates per query are projected, never the
full observations database. Generations publish atomically; a failed refresh
leaves the last complete generation available. Before the first generation,
commands report that reporting is preparing rather than reading live history.

Regression commands:

```bash
go -C goserver test ./internal/db/query -run TestCashConvertersSightingsWithConcurrentWriter
go -C goserver test ./internal/models -run TestLocalSQLite
```

### Database work scheduling

Reporting refresh and retention run under the scanner's pass lock, between
scheduled/manual scan passes. They cannot race a scan. Interactive WAL reads and
reporting reads use their reserved pools throughout.
Missing detection processes up to 1,000 queued candidates per scan pass, in atomic
100-item metadata/document transactions. Retention processes up to 2,000 rows per
table per maintenance pass in 200-row statements. Pending cleanup resumes on the
next pass, while completed cleanup follows the configured retention interval.
Small transactions release the writer for interactive mutations between batches.
There are no added wall-clock database budgets or partial-evidence timeout fallbacks.
Caller cancellation still propagates through pool acquisition, transactions and
searches. Discord delivery and the pre-existing external-scanner safety deadline
remain separate from database scheduling.

### OzBargain trending RSS scanner

A separate, optional worker learns age/category vote baselines and sends trending
deals to Discord. Start with `OZBARGAIN=true` and `OZBARGAIN_NOTIFY=false` to collect
history. Delivery needs `OZBARGAIN_CHANNEL_ID`; `OZBARGAIN_ROLE_ID` is optional.
See [configuration, scoring and delivery guarantees](internal/ozbargain/README.md).

### Compact storage policy

Cash Converters schedules at most **2,000 pending detail tasks**, with one task
per listing. Completing a task advances to the next future refresh slot; overdue
historical refresh slots are skipped. Finished stages are a five-bit receipt in
listing metadata, not permanent job rows. Deferred initial work is reconstructed
from indexed metadata, so a full queue does not lose newly discovered listings.
Completion is transactional and idempotent; failed fetches have bounded retries.

Never-matched, never-notified rejections are not retained as one state row per
listing/query. SQLite triggers record UTC-day totals (28 days including the
cutoff day), five reason buckets and up to 32 examples per query. These totals
are **recorded evaluation attempts**, not distinct listings or scan coverage.
Matched/notified state and notification receipts remain durable. Agent evidence
and its immutable snapshot include the compact totals and bounded examples.

Legacy multi-stage queues require the explicit compact-storage migration before
running this version. Startup refuses an unconverted queue immediately instead
of starting a large migration. See `scripts/compact-sqlite-catalog.py`; apply the
new runtime and converted database together, with both originals available for
rollback. Do not run the previous binary against the converted database.

### CS2 marketplace watches

Skinport, CSFloat, DMarket and SkinBaron have independent read-only workers and a
separate bounded state database. See [configuration and supported filters](internal/skinmarkets/README.md).
