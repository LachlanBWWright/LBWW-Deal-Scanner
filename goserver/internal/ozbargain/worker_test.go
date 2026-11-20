package ozbargain

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dealscanner/internal/notifications"
	"gorm.io/gorm"
)

func rss(id string, votes int, published time.Time, extra string) string {
	return fmt.Sprintf(`<rss xmlns:ozb="https://www.ozbargain.com.au"><channel><item><title>Camera &amp; lens</title><link>https://www.ozbargain.com.au/node/%s</link><pubDate>%s</pubDate><category domain="https://www.ozbargain.com.au/tag/camera">Camera</category><category domain="https://www.ozbargain.com.au/cat/computing">Computing</category><ozb:meta votes-pos="%d" votes-neg="0" url="https://www.example.com/camera"/>%s</item></channel></rss>`, id, published.Format(time.RFC1123Z), votes, extra)
}
func testStore(t *testing.T) *Store {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "oz.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}
func TestRSSMetadataAndInvalidItems(t *testing.T) {
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	deals, err := parseFeed(strings.NewReader(rss("123", 35, now, `<ozb:title-msg type="expired">expired</ozb:title-msg>`)))
	if err != nil || len(deals) != 1 {
		t.Fatalf("parse: %v %#v", err, deals)
	}
	got := deals[0]
	if got.ID != "123" || got.Title != "Camera & lens" || got.Positive != 35 || got.Category != "Computing" || got.Merchant != "example.com" || !got.Unavailable || !got.PublishedAt.Equal(now) {
		t.Fatalf("wrong metadata: %+v", got)
	}
	for _, value := range []string{"<html>challenge</html>", strings.Replace(rss("123", 1, now, ""), `votes-pos="1"`, `votes-pos="invalid"`, 1), strings.Replace(rss("123", 1, now, ""), "https://www.ozbargain.com.au/node/123", "https://untrusted.example/node/123", 1)} {
		if _, err := parseFeed(strings.NewReader(value)); err == nil {
			t.Fatalf("accepted invalid feed: %s", value)
		}
	}
}

func TestPercentileUsesAgeCategoryUniqueDealsAndVoteFloor(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	options := legacyOptions()
	options.MinSamples = 10
	var rows []observation
	for i := 0; i < 10; i++ {
		rows = append(rows, observation{DealID: fmt.Sprint(i), Bucket: 1, Category: "Computing", Net: i + 1, At: now.Add(-24 * time.Hour)})
	}
	// A different-age category must not skew this deal's baseline.
	for i := 0; i < 10; i++ {
		rows = append(rows, observation{DealID: fmt.Sprint(100 + i), Bucket: 20, Category: "Computing", Net: 1000, At: now.Add(-24 * time.Hour)})
	}
	if err := s.db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	deal := Deal{ID: "new", Title: "Test", Category: "Computing", Positive: 25, PublishedAt: now.Add(-20 * time.Minute)}
	reason, err := score(s.db, deal, 1, now, options)
	if err != nil || !strings.Contains(reason, "above 100% of 10 Computing") {
		t.Fatalf("score: %q %v", reason, err)
	}
	deal.Positive = 2
	if reason, err := score(s.db, deal, 1, now, options); err != nil || reason != "" {
		t.Fatalf("tiny sample votes alerted: %q %v", reason, err)
	}
	deal.Positive = 100
	deal.Negative = 20
	if reason, err := score(s.db, deal, 1, now, options); err != nil || reason != "" {
		t.Fatalf("controversial deal alerted: %q %v", reason, err)
	}
	// Sparse category falls back to an unfiltered, same-age global cohort.
	deal.Category = "Other"
	deal.Negative = 0
	deal.Positive = 25
	reason, err = score(s.db.WithContext(ctx), deal, 1, now, options)
	if err != nil || !strings.Contains(reason, "all categories") {
		t.Fatalf("no global fallback: %q %v", reason, err)
	}
}

type fakeSender struct {
	fail  bool
	calls int
	last  notifications.AppNotification
}

func (s *fakeSender) Send(_ context.Context, n notifications.AppNotification) error {
	s.calls++
	s.last = n
	if s.fail {
		return errors.New("Discord offline")
	}
	return nil
}

func TestRestartRetryDedupBootstrapAndConditionalRequests(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	published := now.Add(-10 * time.Minute)
	path := filepath.Join(t.TempDir(), "oz.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	options := legacyOptions()
	options.Rules = []Rule{{Name: "Explicit vote-rule retry test", Trigger: "votes", MinVotes: 30}}
	options.Pages = 1
	options.Notify = true
	var votes, revision, conditional atomic.Int64
	votes.Store(10)
	revision.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := fmt.Sprintf(`"%d"`, revision.Load())
		if r.Header.Get("If-None-Match") == tag {
			conditional.Add(1)
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", tag)
		if r.URL.Path == "/feed" {
			fmt.Fprint(w, `<rss><channel/></rss>`)
			return
		}
		// A hot existing deal is suppressed on bootstrap; another crosses later.
		a := rss("101", 150, published, "")
		b := rss("102", int(votes.Load()), published, "")
		fmt.Fprint(w, strings.Replace(a, "</channel></rss>", strings.Split(strings.Split(b, "<channel>")[1], "</channel>")[0]+"</channel></rss>", 1))
	}))
	defer server.Close()
	sender := &fakeSender{fail: true}
	worker := testWorker(t, s, options, sender)
	worker.baseURL = server.URL
	if err := worker.Poll(ctx, now); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 0 {
		t.Fatal("bootstrap sent existing hot deals")
	}
	votes.Store(35)
	revision.Add(1)
	if err := worker.Poll(ctx, now.Add(3*time.Minute)); err == nil {
		var alerts []alert
		s.db.Find(&alerts)
		var meta []metadata
		s.db.Find(&meta)
		var saved []Deal
		s.db.Find(&saved)
		t.Fatalf("missing delivery error; alerts=%+v metadata=%+v calls=%d deals=%+v", alerts, meta, sender.calls, saved)
	}
	if sender.calls != 1 {
		t.Fatalf("got %d delivery attempts", sender.calls)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sender.fail = false
	worker = testWorker(t, s, options, sender)
	worker.baseURL = server.URL
	if err := worker.Poll(ctx, now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := worker.Poll(ctx, now.Add(9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if conditional.Load() < 2 || sender.calls != 2 || !strings.Contains(sender.last.Title, "Explicit vote-rule retry test") || !strings.Contains(sender.last.Title, "/node/102") {
		t.Fatalf("restart/dedup/304 failed: requests=%d sends=%d title=%s", conditional.Load(), sender.calls, sender.last.Title)
	}
	var sent int64
	s.db.Model(&alert{}).Where("state = ?", "sent").Count(&sent)
	if sent != 1 {
		t.Fatalf("sent count %d", sent)
	}
	var snapshots int64
	s.db.Model(&observation{}).Where("deal_id = ? AND bucket = ?", "102", 1).Count(&snapshots)
	if snapshots != 1 {
		t.Fatalf("duplicate age observations: %d", snapshots)
	}
}

func TestRetryAfterAndFailedPersistenceDoNotAdvanceValidators(t *testing.T) {
	s := testStore(t)
	options := legacyOptions()
	worker := testWorker(t, s, options, nil)
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(429)
	}))
	defer server.Close()
	if _, _, err := worker.fetch(context.Background(), server.URL, now); err == nil {
		t.Fatal("expected HTTP 429")
	}
	if _, _, err := worker.fetch(context.Background(), server.URL, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("ignored Retry-After")
	}
	injected := errors.New("disk unavailable")
	s.db.Callback().Create().Before("gorm:create").Register("fail_write", func(tx *gorm.DB) { tx.AddError(injected) })
	err := s.record(context.Background(), []Deal{{ID: "1", PublishedAt: now, FromNew: true}}, []feedCache{{URL: "https://example.com/feed", ETag: "new"}}, now, options)
	s.db.Callback().Create().Remove("fail_write")
	if !errors.Is(err, injected) {
		t.Fatalf("record: %v", err)
	}
	cache, err := s.cache(context.Background(), "https://example.com/feed")
	if err != nil || cache.ETag != "" {
		t.Fatalf("advanced validator after rollback: %+v %v", cache, err)
	}
}

func TestExpiryFiltersAndNoCatchUpAfterObservationOnly(t *testing.T) {
	s := testStore(t)
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	options := legacyOptions()
	if err := s.record(ctx, []Deal{{ID: "warm", PublishedAt: now}}, nil, now, options); err != nil {
		t.Fatal(err)
	}
	deal := Deal{ID: "hot", Title: "Hot", URL: "https://www.ozbargain.com.au/node/1", Positive: 100, Category: "Computing", Merchant: "shop.example.com", PublishedAt: now.Add(-time.Hour), FromNew: true}
	if err := s.record(ctx, []Deal{deal}, nil, now, options); err != nil {
		t.Fatal(err)
	}
	options.Notify = true
	if err := s.record(ctx, []Deal{deal}, nil, now.Add(time.Minute), options); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	worker := testWorker(t, s, options, sender)
	if err := worker.deliver(ctx, now.Add(time.Minute)); err != nil || sender.calls != 0 {
		t.Fatal("enabling delivery replayed observation-only history")
	}
	expired := now.Add(-time.Minute)
	future := now.Add(time.Hour)
	deal.ExpiresAt = &expired
	if eligible(deal, now, options) {
		t.Fatal("expired deal eligible")
	}
	deal.ExpiresAt = nil
	deal.StartsAt = &future
	if eligible(deal, now, options) {
		t.Fatal("future deal eligible")
	}
	deal.StartsAt = nil
	options.ExcludedStores = []string{"example.com"}
	if eligible(deal, now, options) {
		t.Fatal("excluded merchant subdomain eligible")
	}
	options.ExcludedStores = nil
	options.Categories = []string{"Gaming"}
	if eligible(deal, now, options) {
		t.Fatal("wrong category eligible")
	}
}

func testWorker(t *testing.T, s *Store, o Options, sender Sender) *Worker {
	t.Helper()
	worker, err := NewWorker(s, o, sender, nil)
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

func TestPartialFeedFailureStillCollectsAndWaitsForHistory(t *testing.T) {
	s := testStore(t)
	options := legacyOptions()
	options.Pages = 1
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	deal := Deal{ID: "hot", Positive: 100, PublishedAt: now.Add(-time.Hour), Category: "Other"}
	if reason, err := score(s.db, deal, 4, now, options); err != nil || reason != "" {
		t.Fatalf("strict percentile mode used a fixed rule: %q %v", reason, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/feed" {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, rss("1", 10, now.Add(-10*time.Minute), ""))
	}))
	defer server.Close()
	worker := testWorker(t, s, options, nil)
	worker.baseURL = server.URL
	if err := worker.Poll(context.Background(), now); err == nil {
		t.Fatal("missing failed front-feed error")
	}
	var count int64
	if err := s.db.Model(&observation{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("healthy new feed was discarded: %d %v", count, err)
	}
}

func TestPruneKeepsDedupAndBoundsRows(t *testing.T) {
	s := testStore(t)
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	var rows []observation
	for i := 0; i < 1005; i++ {
		rows = append(rows, observation{DealID: fmt.Sprint(i), At: now.Add(-30 * 24 * time.Hour)})
	}
	if err := s.db.CreateInBatches(rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&alert{DealID: "old", State: "sent", CreatedAt: now.Add(-time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.prune(context.Background(), now.Add(-28*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var count int64
	s.db.Model(&observation{}).Count(&count)
	if count != 5 {
		t.Fatalf("prune did not stop after its work unit: %d", count)
	}
	s.db.Model(&alert{}).Count(&count)
	if count != 1 {
		t.Fatal("prune discarded deduplication receipt")
	}
}

func TestOptionsAndExpiredPendingDelivery(t *testing.T) {
	s := testStore(t)
	options := legacyOptions()
	options.Notify = true
	if _, err := NewWorker(s, options, nil, nil); err == nil {
		t.Fatal("accepted notifications without sender")
	}
	options.Pages = 11
	if err := options.Validate(); err == nil {
		t.Fatal("unbounded feed pages accepted")
	}
	options.Pages = 1
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	sender := &fakeSender{}
	worker := testWorker(t, s, options, sender)
	deal := Deal{ID: "expired", Title: "Expired", Positive: 200, PublishedAt: now.Add(-time.Hour), UpdatedAt: now, Unavailable: true}
	if err := s.db.Create(&deal).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&alert{DealID: deal.ID, State: "queued", NextAttempt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := worker.deliver(context.Background(), now); err != nil || sender.calls != 0 {
		t.Fatalf("expired deal sent: %v", err)
	}
	var row alert
	s.db.First(&row)
	if row.State != "expired" {
		t.Fatalf("pending expiry not persisted: %+v", row)
	}
}

func TestWorkerCancelsInFlightRSSRequest(t *testing.T) {
	s := testStore(t)
	options := legacyOptions()
	options.Pages = 1
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	worker := testWorker(t, s, options, nil)
	worker.baseURL = server.URL
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); worker.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("RSS request never started")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker ignored shutdown cancellation")
	}
}

func legacyOptions() Options {
	options := DefaultOptions()
	options.Rules = nil
	options.Interval = 3 * time.Minute
	options.MinSamples = 50
	return options
}
