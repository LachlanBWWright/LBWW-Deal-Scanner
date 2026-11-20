# OzBargain momentum scanner

The scanner looks for young deals gaining votes unusually quickly relative to
other deals of a similar age. Default alerts have **no fixed vote minimum** and
no “30 votes early / 100 votes overall” fallback. It can alert on a few early
votes when that pace is exceptional, while rejecting the same pace when ordinary.

## Enable and configure

```dotenv
OZBARGAIN=true
OZBARGAIN_NOTIFY=true
OZBARGAIN_CHANNEL_ID=YOUR_DISCORD_CHANNEL_ID
OZBARGAIN_ROLE_ID=OPTIONAL_DISCORD_ROLE_ID
OZBARGAIN_POLL_SECONDS=60
OZBARGAIN_MIN_SAMPLES=20
OZBARGAIN_PERCENTILE=90
```

Reuses the existing Discord bot credentials. Give it View Channel, Send Messages
and permission to mention the selected role. Blank role means no role mention.
Feature and delivery are disabled by default. `OZBARGAIN=true` with notifications
disabled collects history without messages. Missing Discord configuration also
pauses delivery. Restart after changing configuration.

No rules file is required: the application now defaults to:

- **Promising deals everywhere:** compare with the 90th percentile of peer pace.
- **Computing and gaming momentum:** a more sensitive 80th-percentile comparison.

Both consider deals aged 1–120 minutes. Percentiles describe comparison rates,
not a required total vote count. Different matches/categories can use different
percentiles. `OZBARGAIN_PERCENTILE` controls the built-in universal rule.
`OZBARGAIN_CATEGORIES=Computing,Gaming` replaces the built-in pair with one rule
for those categories using that percentile. Global excluded stores still apply.
`OZBARGAIN_MAX_AGE_MINUTES` caps the built-in windows (default global cap: 24h).

For named custom rules, copy [the example](../../../config/ozbargain-rules.example.json)
to persistent configuration outside a release directory and set:

```dotenv
OZBARGAIN_RULES_FILE=/absolute/path/to/ozbargain-rules.json
```

A rules file replaces the built-in rules and category selection. The deployment
helper does not copy this file automatically. Invalid configuration disables the
worker with a logged error; it never silently broadens notification criteria.

## How momentum is measured

1. Poll the front-page RSS and three pages of the unfiltered new-deals feed once
   per minute by default. Cached validators, Retry-After and error backoff remain
   respected. A failed feed does not discard healthy feeds.
2. On a first sighting, use net votes divided by exact age. After consecutive
   observations, use the increase in net votes divided by actual elapsed time.
   Recent and lifetime rates are compared separately. A high old total cannot
   rescue a deal that has stopped gaining votes or whose recent pace is ordinary.
3. Compare with unfiltered new-feed deals at broadly similar ages: from half the
   candidate's age minus two minutes to twice its age plus two minutes, bounded
   below by 30 seconds. Rates use exact exposure, not age-band boundaries. Recent
   comparisons also require exposure between half and twice the current interval.
4. Use category peers if there are enough, otherwise all categories. Select one
   nearest-age observation per other deal; repeated samples and the candidate's
   own history cannot inflate the cohort. Include the current new-feed batch
   before scoring, so map/feed ordering cannot change decisions.
5. Find the configured percentile of peer arrival rates. Apply weak smoothing to
   peers: `(net gain + 0.5) / (minutes + 1)`. This avoids treating an all-zero cohort
   as proof that a single vote is impossible. It is not a fixed vote minimum.
6. Require the candidate's rate to exceed that peer rate, with an upper-tail
   Poisson count probability at most 0.05 for the candidate's actual exposure.
   The required evidence therefore changes with age, interval and peer activity.
   This is a noise filter, **not** a calibrated probability that a deal is good:
   voting is bursty, correlated and affected by site exposure.

If the cohort is sparse, collect more history and wait. There is no fixed-count
cold-start fallback. First startup suppresses already-qualifying deals to avoid
a flood. Only genuinely new sightings use publication-to-now pace. After missed
observations, a changed publication time or an invalid interval, wait for another
consecutive observation rather than inventing a burst from old votes.

Deals under a minute old wait for evidence. Skip expired, unavailable, upcoming,
future-starting and future-published deals. Reject negative votes exceeding 10%
of positive votes. These are status/quality gates, not popularity thresholds.

History defaults to 28 days. Store one sample per deal per five-minute age band,
retaining exact age and exposure. A one-minute polling interval can discover a
promising new deal on the next RSS refresh; RSS refresh delays, missed pages and
baseline warm-up still limit detection speed. Feed availability is not guaranteed.
Training represents observed deals, not complete site-wide history. RSS status
can be incomplete, so notifications are not stock or price verification.

## Rule selectors and sensitivity

The rules file is a JSON array of up to 32 rules. Each supports:

- `name`: unique nonempty label included in alerts.
- `trigger: "momentum"`: relative velocity; **do not set `min_votes`**.
- `percentile`: 1–99, defaults to the global percentile. Lower means more sensitive.
- `categories`: exact case-insensitive RSS category names; omit for all categories.
- `merchants`: hostnames including subdomains, without schemes, ports or paths.
- `title_contains`: literal case-insensitive substrings; any one must match.
- `title_excludes`: any matching substring excludes the deal from that rule.
- `min_age_minutes`: defaults to zero; momentum itself needs at least one minute.
- `max_age_minutes`: defaults to the global maximum and must fit within it.

Fields combine with AND; values within a selector combine with OR. Rules combine
with OR. A universal rule omits selectors and runs independently of specific rules.
For a narrower interest, add a more sensitive momentum rule with its own selectors.

`trigger: "all"` remains available for explicit every-match product watches; it
bypasses popularity scoring while retaining quality/status checks. The explicit
`votes` and cumulative `percentile` trigger types remain supported for old custom
files, but are never added automatically. They require a positive per-rule
`min_votes`. To migrate an old file, replace them with `momentum` rules, remove
`min_votes` and select the desired relative percentile. Former environment settings
`OZBARGAIN_MIN_VOTES` and `OZBARGAIN_COLD_START_ALERTS` are no longer used.

## Delivery and isolation

The worker owns a separate persistent SQLite database (`ozbargain.db` beside the
local main DB, or `data/ozbargain.db` otherwise). It never acquires catalogue/query
DB connections. Include its file in backups; deployment currently backs up only
the main database. Momentum tables are added automatically to an existing store;
old cumulative observations do not invent recent vote trajectories.

All matched rules share the configured channel/role and produce one message per
node ID, with the vote gain, interval, own rate, comparison rate and cohort size.
Before every send/retry, refresh eligibility and momentum. Stale feed data defers
delivery. Unsent deals that stop qualifying leave the queue and may requalify
later. Sent, suppressed and observation-only receipts are never replayed. Changing
rules does not reset those receipts. Distinct reposts are distinct node IDs.

Up to ten alerts are attempted per poll, ordered by next attempt. Failed sends
retry with increasing delay. Delivery is at least once: a crash after Discord
accepts a message but before its receipt is committed can cause a duplicate.
Committed receipts survive restarts and pruning. Pruning is bounded to 1,000 rows
per table per poll, with no vacuum. Confirmed sends appear in recent results.

## Preview and tests

From the repository root:

```bash
# One live snapshot, disposable database, no bot credentials or notifications.
go -C goserver run ./cmd/ozbargain-preview

# Two real polls a minute apart to inspect recent vote gains.
go -C goserver run ./cmd/ozbargain-preview -polls 2

# Custom rules; go -C makes paths relative to goserver.
go -C goserver run ./cmd/ozbargain-preview -rules ../config/ozbargain-rules.example.json

# Network-free behavioural tests, including captured RSS metadata.
go -C goserver test ./internal/ozbargain

# Explicit opt-in validation of the four real public RSS feed URLs.
OZBARGAIN_LIVE_TEST=1 go -C goserver test ./internal/ozbargain -run '^TestLiveRSS$' -count=1 -v
```

Preview returns JSON with matches and momentum assessments: cohort size, signal,
rate, percentile comparison and status (`warming_up`, `no_gain`, `observation_gap`,
`not_enough_evidence`, `too_young` or `promising`). It never queues messages. A
snapshot can use the current unfiltered feed as a baseline when enough similar-age
peers exist; otherwise history is needed. Two polls expose recent velocity, though
there may be no vote changes during that minute. Preview ignores sent receipts
when explaining matches and does not claim matching messages would be delivered.

Tests cover young low-vote winners, the same pace in quiet versus busy cohorts,
noise rejection, recent acceleration, stalled high-total deals, history gaps,
category fallback/sensitivity, unique peers, batch order, startup suppression,
retry revalidation, deduplication, RSS parsing/status, HTTP caching and retention.
Normal tests make no network requests. T3 includes preview and live-test actions.
