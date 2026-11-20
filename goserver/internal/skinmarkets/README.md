# CS2 marketplace watches

Read-only support for **Skinport, CSFloat, DMarket, and SkinBaron**. No other
market identifier is accepted. The worker does not buy/sell items, manage inventory,
confirm trades, or request Steam cookies/access tokens.

## Configure

Copy `config/skinmarkets-rules.example.json` to a persistent, owner-edited file.
The example prices demonstrate the format; they are not current valuations.
Set these in the VM's existing `.env`:

```dotenv
SKIN_MARKETS=skinport,csfloat,dmarket,skinbaron
SKIN_MARKETS_RULES_FILE=/home/ubuntu/dealscanner/config/skinmarkets-rules.json
SKIN_MARKETS_NOTIFY=true
SKIN_MARKETS_CHANNEL_ID=your_discord_channel
SKIN_MARKETS_ROLE_ID=optional_role
CSFLOAT_API_KEY=private_key_from_csfloat
DMARKET_PUBLIC_KEY=public_hex_key_from_dmarket
DMARKET_PRIVATE_KEY=private_hex_seed_or_key_from_dmarket
SKINBARON_API_KEY=private_approved_key_from_skinbaron
```

Skinport requires no credentials. SkinBaron requires API approval. DMarket uses
Ed25519 request signing (32-byte hex seed or 64-byte hex private key; matching
32-byte public key). CSFloat uses the marketplace API key, not a Steam API key.
Supply keys privately in the environment, never in a watch file or command line.
Missing credentials disable that market with a startup diagnostic; other configured
markets continue. Notification routing falls back to the existing CS Market
channel/role, then CS channel/role. Missing Discord configuration pauses delivery.
No feed is enabled by default. This code does not modify the VM environment.

## Watch rules

Each rule has a unique `id`, exact `marketHashName`, explicit `markets`, and
`currency`. Names include wear, StatTrak, and Souvenir distinctions. Supported
currencies: Skinport USD/EUR/AUD; CSFloat and DMarket USD; SkinBaron EUR. There is
no automatic currency conversion and Steam wallet value is not treated as cash.

Prices are **integer minor units** (`maxPriceMinor: 2000` means USD/EUR/AUD 20.00).
Use `maxPriceMinor`, `minDiscountPercent`, or both. Purchase costs include configured
`purchaseFeeBps` (100 basis points = 1%) plus `purchaseFixedFeeMinor`, rounded up.
Set these from your actual Australian checkout costs, including applicable taxes,
card/payment fees and FX costs. Currency support alone does not verify Australian
account eligibility, visible inventory, checkout or payout support.

Optional exact filters: `minFloat`, `maxFloat`, `paintSeeds`, `phase`,
`requiredStickers`, `maxTradeLockHours`. Missing attributes fail the requested
filter. Recognised Doppler/Gamma phases come from paint indices. Unknown finishes
are not guessed. SkinBaron's Search response cannot reliably supply seeds,
phases, structured sticker data or trade-lock duration; rules requesting those
fields on SkinBaron are rejected at startup. Exact float filters use its Search
`wear` field. A listing which only appears in a broad provider substring search
still must pass the local exact-name match.

Relative pricing uses Skinport's same-currency, same-name **seven-day completed
sale median and volume**, not the site's suggested discount or another listing's
asking price. `minSales7Days` must be at least five. Pattern-sensitive Doppler,
Case Hardened and Fade items, explicit phases/seeds/sticker crafts require price
caps rather than an aggregate median comparison. Relative alerts warm up until
fresh reference data is available; explicit-cap watches continue independently.
These are listing/value watches; no resale profit or instant arbitrage is promised.

## Transport and freshness

- Skinport: official Socket.IO/MessagePack feed, filtered to CS2 `listed` events;
  `sold` events never become purchase alerts. One connection per used currency,
  heartbeat handling, cancellation, reconnect and resubscribe. Price-change and
  cancellation events are not supported by the upstream feed. Disconnect gaps
  cannot be replayed through this feed.
- CSFloat: authenticated `GET /api/v1/listings`, most-recent buy-now items, cursor
  pagination. Handles the documented array and current `data` envelope.
- DMarket: signed `GET /marketplace-api/v2/offers`, game `a8db`, created-at order;
  never uses the retired `/exchange/v1/market/items` endpoint.
- SkinBaron: authenticated **read-only** `POST /Search`, with its required AJAX
  header and `after_saleid` pagination. No trading endpoints are called.

Polling markets rotate one configured rule each interval (default 60 seconds,
minimum 30), at most three pages per rule. This bounds API load but is not a
complete market archive: more watches or heavy listing volume increase the chance
of missing an offer between polls. HTTP 429 honors Retry-After; rate-limit reset
headers prevent another request before reset. Authentication failures back off
and are reported without logging keys or response bodies. Redirects are refused.
Reference names are batched and refreshed in a separate task every five minutes;
reference fetches cannot hold up live-feed heartbeats or catalogue scans.

Initial successful polling snapshots suppress existing stock unless
`notifyExisting: true`. A later matching arrival or qualifying price drop can
alert. Skinport's live new listings can alert immediately. Successful delivery
receipts survive restarts: one successful notification per listing and rule
version within retention. Editing a rule resets that rule's initial snapshot.
A durable outbox retries Discord delivery; candidates expire after two minutes
and are not guaranteed still available at click time. Discord send and SQLite
commit cannot be atomic, so a crash between them can duplicate a delivery.

## Storage and isolation

The worker owns `skinmarkets.db`, separate from both the main catalogue and
OzBargain. Each market has its own task, so failures on one do not stop the others.
The store retains receipt metadata for 14 days, at most 24,000 non-pending receipts
plus 1,000 pending alerts, and enforces a 64 MiB SQLite page limit. It does not
persist every market event or raw response. Pending payloads are removed after
successful delivery or expiration. No schema change or catalogue rebuild is needed.

## Validation

```bash
go -C goserver test ./internal/skinmarkets ./internal/config ./internal/notifications
go -C goserver test -race ./internal/skinmarkets
SKIN_MARKETS_LIVE_TEST=1 go -C goserver test ./internal/skinmarkets -run TestLiveSkinport -v
```

The opt-in live test reads public AUD sales history and the real live listing
feed without sending notifications or mutating an account. Other providers have
contract/signature/pagination tests against local HTTP fixtures. Live authenticated
access requires the owner's approved keys and is not claimed by fixture tests.

Official contracts:
- https://docs.skinport.com/websocket/sale-feed
- https://docs.skinport.com/sales/history
- https://docs.csfloat.com/ (availability has been intermittent)
- https://docs.dmarket.com/v1/swagger.html
- https://skinbaron.de/misc/apidoc/
