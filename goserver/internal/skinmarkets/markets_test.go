package skinmarkets

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dealscanner/internal/notifications"
	"github.com/andybalholm/brotli"
	"github.com/gorilla/websocket"
	"github.com/vmihailenco/msgpack/v5"
)

func ptr[T interface{}](v T) *T { return &v }
func rule() Rule {
	return Rule{ID: "redline", Markets: []Market{CSFloat}, Name: "AK-47 | Redline (Field-Tested)", Currency: "USD", MaxPriceMinor: ptr(int64(2000))}
}
func listing() Listing {
	return Listing{Market: CSFloat, ID: "123", Name: rule().Name, Currency: "USD", PriceMinor: 1500, URL: "https://csfloat.com/item/123", Float: ptr(0.2)}
}
func TestRuleValidationAndMatching(t *testing.T) {
	r := rule()
	if err := ValidateRules([]Rule{r}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []Market{"bitskins", "waxpeer", "unknown"} {
		bad := r
		bad.Markets = []Market{m}
		if ValidateRules([]Rule{bad}) == nil {
			t.Fatalf("accepted unsupported market %s", m)
		}
	}
	for _, mutate := range []func(*Rule){func(r *Rule) { r.Currency = "AUD" }, func(r *Rule) { r.MaxFloat = ptr(-1.0) }, func(r *Rule) { r.MinFloat = ptr(0.5); r.MaxFloat = ptr(0.1) }, func(r *Rule) { r.MaxPriceMinor = ptr(int64(-1)) }, func(r *Rule) { r.MinDiscountPercent = ptr(10.0); r.MinSales7Days = 1 }, func(r *Rule) { r.Markets = []Market{SkinBaron}; r.Currency = "EUR"; r.Phase = "Phase 2" }} {
		bad := r
		mutate(&bad)
		if ValidateRules([]Rule{bad}) == nil {
			t.Fatalf("accepted invalid rule %+v", bad)
		}
	}
	l := listing()
	r.MaxFloat = ptr(0.3)
	r.MinFloat = ptr(0.15)
	if !Match(r, l, Baseline{}) {
		t.Fatal("valid float match rejected")
	}
	l.Float = nil
	if Match(r, l, Baseline{}) {
		t.Fatal("unknown float treated as zero")
	}
	l = listing()
	l.Currency = "EUR"
	if Match(r, l, Baseline{}) {
		t.Fatal("mixed currencies")
	}
	l = listing()
	r.PurchaseFeeBPS = 4000
	if Match(r, l, Baseline{}) {
		t.Fatal("fees omitted from price cap")
	}
	r = rule()
	r.Phase = "Phase 2"
	if Match(r, listing(), Baseline{}) {
		t.Fatal("unknown phase matched")
	}
	r = rule()
	r.MinDiscountPercent = ptr(10.0)
	r.MinSales7Days = 20
	if Match(r, listing(), Baseline{2000, 19}) || !Match(r, listing(), Baseline{2000, 20}) {
		t.Fatal("liquidity/discount gate")
	}
	if Match(r, listing(), Baseline{}) {
		t.Fatal("missing sales baseline matched")
	}
}
func TestAdaptersAgainstProviderContracts(t *testing.T) {
	seed := bytes.Repeat([]byte{3}, 32)
	private := ed25519.NewKeyFromSeed(seed)
	public := private[32:]
	c := NewClient(Credentials{CSFloatKey: "test-csfloat-secret", SkinBaronKey: "test-skinbaron-secret", DMarketPublicKey: hex.EncodeToString(public), DMarketPrivateKey: hex.EncodeToString(seed)})
	now := time.Unix(1800000000, 0)
	c.now = func() time.Time { return now }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/listings":
			if r.Header.Get("Authorization") != "test-csfloat-secret" || r.URL.Query().Get("market_hash_name") != rule().Name {
				t.Error("CSFloat auth/filter missing")
			}
			fmt.Fprint(w, `{"data":[{"id":"123","type":"buy_now","state":"listed","price":1599,"item":{"market_hash_name":"AK-47 | Redline (Field-Tested)","float_value":0.21,"paint_seed":0,"paint_index":416}},{"id":"auction","type":"auction","price":1,"item":{"market_hash_name":"wrong"}}],"cursor":""}`)
		case "/marketplace-api/v2/offers":
			if r.URL.Query().Get("gameId") != "a8db" {
				t.Error("wrong DMarket game field")
			}
			signature, err := hex.DecodeString(strings.TrimPrefix(r.Header.Get("X-Request-Sign"), "dmar ed25519 "))
			if err != nil || !ed25519.Verify(ed25519.PublicKey(public), []byte(r.Method+r.URL.RequestURI()+r.Header.Get("X-Sign-Date")), signature) {
				t.Error("DMarket request signature failed")
			}
			fmt.Fprint(w, `{"items":[{"offerId":"offer","priceCents":"1599","attributes":{"title":"AK-47 | Redline (Field-Tested)","gameId":"a8db","tradeLockDays":0,"cs2":{"float":"0.21","paintSeed":0,"paintIndex":416}}}],"cursor":""}`)
		case "/Search":
			if r.Method != "POST" || r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
				t.Error("SkinBaron read-only search request missing header")
			}
			var body struct {
				Key  string `json:"apikey"`
				App  int    `json:"appid"`
				Name string `json:"search_item"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Key != "test-skinbaron-secret" || body.App != 730 || body.Name != rule().Name {
				t.Error("SkinBaron search payload")
			}
			fmt.Fprint(w, `{"sales":[{"id":"sale","price":15.99,"market_name":"AK-47 | Redline (Field-Tested)","wear":0.21,"appid":730,"sbinspect":"https://evil.invalid/"}]}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	for _, m := range []Market{CSFloat, DMarket, SkinBaron} {
		c.base[m] = server.URL
		r := rule()
		r.Markets = []Market{m}
		if m == SkinBaron {
			r.Currency = "EUR"
		}
		rows, err := c.Listings(context.Background(), m, r)
		if err != nil {
			t.Fatal(m, err)
		}
		if len(rows) != 1 || rows[0].PriceMinor != 1599 || rows[0].Float == nil || *rows[0].Float != 0.21 {
			t.Fatalf("%s units/shape: %+v", m, rows)
		}
		if strings.Contains(rows[0].URL, "evil") {
			t.Fatal("untrusted listing URL")
		}
	}
}
func TestHTTPBackoffMalformedAndSecretRedaction(t *testing.T) {
	status := 429
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(status)
		fmt.Fprint(w, `API secret: never-log-me`)
	}))
	defer server.Close()
	c := NewClient(Credentials{CSFloatKey: "never-log-me"})
	c.base[CSFloat] = server.URL
	_, err := c.Listings(context.Background(), CSFloat, rule())
	if err == nil || errorBackoff(err) != 2*time.Minute || strings.Contains(err.Error(), "never-log-me") {
		t.Fatal("unsafe HTTP error/backoff", err)
	}
	c.cooldown = map[Market]time.Time{}
	status = 200
	_, err = c.Listings(context.Background(), CSFloat, rule())
	if err == nil || strings.Contains(err.Error(), "never-log-me") {
		t.Fatal("malformed body handling", err)
	}
	c.base[CSFloat] = "http://127.0.0.1:1"
	_, err = c.Listings(context.Background(), CSFloat, rule())
	if err == nil || strings.Contains(err.Error(), "never-log-me") {
		t.Fatal("transport handling", err)
	}
}
func encodedTime(t *testing.T, at time.Time) msgpack.RawMessage {
	t.Helper()
	data, err := msgpack.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	return msgpack.RawMessage(data)
}
func TestSkinportBrotliHistoryAndPacket(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "br" || r.URL.Query().Get("market_hash_name") != "Glove Case" {
			t.Error("history encoding/filter")
		}
		w.Header().Set("Content-Encoding", "br")
		writer := brotli.NewWriter(w)
		defer writer.Close()
		fmt.Fprint(writer, `[{"market_hash_name":"Glove Case","currency":"AUD","last_7_days":{"median":11.4,"volume":353}}]`)
	}))
	defer server.Close()
	c := NewClient(Credentials{})
	c.skinportAPI = server.URL
	rows, err := c.Baselines(context.Background(), "AUD", []string{"Glove Case"})
	if err != nil || rows["Glove Case"].MedianMinor != 1140 || rows["Glove Case"].Volume != 353 {
		t.Fatal(rows, err)
	}
	var data bytes.Buffer
	e := msgpack.NewEncoder(&data)
	e.EncodeArrayLen(2)
	e.EncodeString("saleFeed")
	e.Encode(saleEvent{Type: "listed", Sales: []sale{{ProductID: 42, AppID: 730, Name: rule().Name, Price: 1599, Currency: "USD", Wear: ptr(0.21), Pattern: ptr(0), Finish: 416, Lock: encodedTime(t, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))}}})
	packet, err := msgpack.Marshal(socketPacket{Type: 2, Namespace: "/", Data: msgpack.RawMessage(data.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	kind, event, err := decodeSalePacket(packet)
	if err != nil || kind != 2 {
		t.Fatal(kind, event, err)
	}
	listings := saleListings(event, "USD", time.Now())
	if len(listings) != 1 || listings[0].ID != "42" || listings[0].Phase != "Phase 2" || *listings[0].Seed != 0 || *listings[0].TradeLockHours != 0 {
		t.Fatal(listings)
	}
	event.Type = "sold"
	if len(saleListings(event, "USD", time.Now())) != 0 {
		t.Fatal("sold item queued as listing")
	}
	if _, _, err = decodeSalePacket([]byte("bad")); err == nil {
		t.Fatal("accepted malformed socket event")
	}
}
func TestSocketHandshakeAndCancellation(t *testing.T) {
	subscribed := make(chan string, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.WriteMessage(websocket.TextMessage, []byte(`0{"sid":"test","pingInterval":25000,"pingTimeout":20000}`))
		kind, raw, err := conn.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage {
			t.Error("missing connect packet")
			return
		}
		var packet socketPacket
		if msgpack.Unmarshal(raw, &packet) != nil || packet.Type != 0 {
			t.Error("wrong connect packet")
			return
		}
		ack, _ := msgpack.Marshal(socketPacket{Type: 0, Namespace: "/"})
		conn.WriteMessage(websocket.BinaryMessage, ack)
		_, raw, err = conn.ReadMessage()
		if err != nil {
			return
		}
		if msgpack.Unmarshal(raw, &packet) != nil {
			t.Error("wrong join")
			return
		}
		d := msgpack.NewDecoder(bytes.NewReader(packet.Data))
		d.DecodeArrayLen()
		event, _ := d.DecodeString()
		var args struct {
			Currency string `msgpack:"currency"`
		}
		d.Decode(&args)
		subscription := event + ":" + args.Currency
		conn.WriteMessage(websocket.TextMessage, []byte("2"))
		_, pong, err := conn.ReadMessage()
		if err != nil || string(pong) != "3" {
			t.Error("missing heartbeat response")
			return
		}
		subscribed <- subscription
		conn.ReadMessage()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	c := NewClient(Credentials{})
	go func() {
		finished <- c.stream(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), "AUD", func([]Listing) error { return nil })
	}()
	select {
	case value := <-subscribed:
		if value != "saleFeedJoin:AUD" {
			t.Fatal(value)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subscription timeout")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("socket did not stop on cancellation")
	}
}

type fakeSender struct {
	fail bool
	sent []notifications.AppNotification
}

func (f *fakeSender) Send(_ context.Context, n notifications.AppNotification) error {
	if f.fail {
		return fmt.Errorf("offline")
	}
	f.sent = append(f.sent, n)
	return nil
}
func TestPersistentSuppressionRetryAndLaterPriceDrop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skinmarkets.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	r := rule()
	sender := &fakeSender{}
	makeWorker := func(s *Store) *Worker {
		w, err := NewWorker(s, NewClient(Credentials{CSFloatKey: "test"}), Options{Enabled: []Market{CSFloat}, Rules: []Rule{r}, Notify: true, Interval: time.Minute}, sender, nil)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := makeWorker(s)
	ctx := context.Background()
	l := listing()
	if err = w.Observe(ctx, r, []Listing{l}, false); err != nil {
		t.Fatal(err)
	}
	w.Deliver(ctx, time.Now())
	if len(sender.sent) != 0 {
		t.Fatal("initial snapshot flooded")
	}
	s.Close()
	s, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w = makeWorker(s)
	if err = w.Observe(ctx, r, []Listing{l}, false); err != nil {
		t.Fatal(err)
	}
	w.Deliver(ctx, time.Now())
	if len(sender.sent) != 0 {
		t.Fatal("restart duplicated")
	}
	// A drop long after first sighting must receive a fresh outbox expiry.
	s.db.Exec("UPDATE skin_receipts SET expires=1")
	l.PriceMinor = 1400
	sender.fail = true
	if err = w.Observe(ctx, r, []Listing{l}, false); err != nil {
		t.Fatal(err)
	}
	if err = w.Deliver(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 0 {
		t.Fatal("failed delivery counted as sent")
	}
	sender.fail = false
	if err = w.Deliver(ctx, time.Now().Add(15*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 {
		t.Fatal("missing retry")
	}
	l.PriceMinor = 1000
	w.Observe(ctx, r, []Listing{l}, false)
	w.Deliver(ctx, time.Now().Add(time.Minute))
	if len(sender.sent) != 1 {
		t.Fatal("duplicate listing alert")
	}
	if err = s.Prune(ctx, time.Now().Add(15*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var count int
	s.db.QueryRow("SELECT COUNT(*) FROM skin_receipts").Scan(&count)
	if count != 0 {
		t.Fatal("history not pruned")
	}
}
func TestFailedOrEmptySnapshotAndNewArrival(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sender := &fakeSender{}
	r := rule()
	w, err := NewWorker(s, NewClient(Credentials{CSFloatKey: "test"}), Options{Enabled: []Market{CSFloat}, Rules: []Rule{r}, Notify: true, Interval: time.Minute}, sender, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":[],"cursor":""}`) }))
	defer server.Close()
	w.client.base[CSFloat] = server.URL
	if err = w.pollRule(context.Background(), CSFloat, r); err != nil {
		t.Fatal(err)
	}
	if err = w.Observe(context.Background(), r, []Listing{listing()}, false); err != nil {
		t.Fatal(err)
	}
	if err = w.Deliver(context.Background(), time.Now()); err != nil || len(sender.sent) != 1 {
		t.Fatal("new arrival after empty snapshot", err)
	}
}
func TestLiveSkinport(t *testing.T) {
	if os.Getenv("SKIN_MARKETS_LIVE_TEST") != "1" {
		t.Skip("set SKIN_MARKETS_LIVE_TEST=1 for read-only live checks")
	}
	c := NewClient(Credentials{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events := 0
	c.onSaleEvent = func(event saleEvent) {
		if event.Type != "" {
			events++
			t.Logf("live event %s: %d sales", event.Type, len(event.Sales))
			cancel()
		}
	}
	rows, err := c.Baselines(ctx, "AUD", []string{"Glove Case"})
	if err != nil || rows["Glove Case"].MedianMinor <= 0 {
		t.Fatal("live AUD history", err)
	}
	stop := errors.New("received live listing")
	count := 0
	err = c.stream(ctx, "wss://skinport.com/socket.io/?EIO=4&transport=websocket", "USD", func(listings []Listing) error { count += len(listings); return stop })
	if (!errors.Is(err, stop) && ctx.Err() == nil) || events == 0 {
		t.Fatalf("live stream: %d listings: %v", count, err)
	}
	t.Logf("Live Skinport AUD history and feed verified: %d events, %d new USD listings", events, count)
}

func TestStoreBoundsAndCancelNoLongerEligible(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	now := time.Now()
	l := listing()
	notification := notifications.AppNotification{Source: "csfloat", Title: "test"}
	if err = s.Observe(ctx, "cancel", l, notification, true, true, true, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Observe(ctx, "cancel", l, notification, false, true, true, now); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Pending(ctx, now)
	if err != nil || len(rows) != 0 {
		t.Fatal("ineligible listing remained pending", err)
	}
	_, err = s.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1000)
 INSERT INTO skin_receipts(key,market,price,state,payload,seen,expires) SELECT 'pending-'||i,'csfloat',1,'pending',X'7B7D',?,? FROM n`, now.Unix(), now.Add(time.Minute).Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Observe(ctx, "overflow", l, notification, true, true, true, now); err == nil {
		t.Fatal("unbounded outbox")
	}
	_, err = s.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<25000)
 INSERT INTO skin_receipts(key,market,price,state,payload,seen,expires) SELECT 'idle-'||i,'csfloat',1,'idle',X'',?,? FROM n`, now.Unix(), now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	var idle int
	if err = s.db.QueryRow("SELECT COUNT(*) FROM skin_receipts WHERE state<>'pending'").Scan(&idle); err != nil || idle != 24000 {
		t.Fatal("unbounded receipt history", idle, err)
	}
	var pages int
	if err = s.db.QueryRow("PRAGMA max_page_count").Scan(&pages); err != nil || pages != 16384 {
		t.Fatal("database page cap", pages, err)
	}
}
func TestRuleFileAndRateLimitReset(t *testing.T) {
	rules, err := LoadRules("../../../config/skinmarkets-rules.example.json")
	if err != nil || len(rules) != 3 {
		t.Fatal("example rules invalid", err)
	}
	file := filepath.Join(t.TempDir(), "rules.json")
	if err = os.WriteFile(file, []byte(`[{"id":"test","marketHashName":"item","currency":"USD","markets":["csfloat"],"maxPriceMinor":5,"typo":true}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadRules(file); err == nil {
		t.Fatal("unknown rule field silently ignored")
	}
	calls := 0
	now := time.Unix(1800000000, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(now.Add(time.Hour).Unix()))
		fmt.Fprint(w, `{"data":[],"cursor":""}`)
	}))
	defer server.Close()
	c := NewClient(Credentials{CSFloatKey: "test"})
	c.now = func() time.Time { return now }
	c.base[CSFloat] = server.URL
	if _, err = c.Listings(context.Background(), CSFloat, rule()); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Listings(context.Background(), CSFloat, rule()); err == nil || calls != 1 {
		t.Fatal("rate limit reset was ignored", calls, err)
	}
}

func TestStoreRejectsUnrelatedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unrelated.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE owner_data(value TEXT);INSERT INTO owner_data VALUES('preserve')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if store, err := OpenStore(path); err == nil {
		store.Close()
		t.Fatal("accepted unrelated database")
	}
	db, err = sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err = db.QueryRow("SELECT value FROM owner_data").Scan(&value); err != nil || value != "preserve" {
		t.Fatal("unrelated data altered", err)
	}
}
