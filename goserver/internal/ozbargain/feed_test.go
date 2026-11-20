package ozbargain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFeedNamespacesCategoriesAndUpcomingStatus(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, body   string
		wantError    bool
		wantUpcoming bool
	}{
		{name: "proper ozbargain namespace", body: rss("1", 0, now, `<ozb:title-msg type="upcoming">Starts later</ozb:title-msg>`), wantUpcoming: true},
		{name: "foreign meta rejected", body: strings.ReplaceAll(rss("1", 5, now, ""), "https://www.ozbargain.com.au\"", "https://foreign.example\""), wantError: true},
		{name: "missing channel rejected", body: `<rss/>`, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deals, err := parseFeed(strings.NewReader(tc.body))
			if (err != nil) != tc.wantError {
				t.Fatalf("err=%v", err)
			}
			if tc.wantError {
				return
			}
			if len(deals) != 1 || deals[0].Upcoming != tc.wantUpcoming {
				t.Fatalf("deals=%+v", deals)
			}
		})
	}
}

func TestCapturedRSSMetadataEndToEnd(t *testing.T) {
	body, err := os.ReadFile("testdata/rss-metadata.xml")
	if err != nil {
		t.Fatal(err)
	}
	deals, err := parseFeed(strings.NewReader(string(body)))
	if err != nil || len(deals) != 3 {
		t.Fatalf("captured fixture: %d %v", len(deals), err)
	}
	if deals[0].Category != "Books & Magazines" || deals[0].ExpiresAt == nil || deals[0].Merchant != "fixture-1.example" || deals[0].Positive != 2 || !deals[1].Upcoming || deals[1].StartsAt == nil || !deals[2].Unavailable {
		t.Fatalf("incorrect live metadata: %+v", deals)
	}
	var updated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contents := string(body)
		if updated.Load() {
			contents = strings.ReplaceAll(contents, "/node/1001", "/node/2001")
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(contents))
	}))
	defer server.Close()
	store := testStore(t)
	options := DefaultOptions()
	options.Notify = true
	options.Rules = []Rule{{Name: "all fixture matches", Trigger: "all", TitleContains: []string{"fixture"}}, {Name: "books", Trigger: "votes", MinVotes: 1, Categories: []string{"Books & Magazines"}}}
	sender := &fakeSender{}
	worker := testWorker(t, store, options, sender)
	worker.baseURL = server.URL
	now := time.Date(2026, 11, 6, 14, 14, 11, 0, time.UTC)
	if err := worker.Poll(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 0 {
		t.Fatal("bootstrap notification flood")
	}
	before, err := worker.Preview(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	matches := 0
	for _, deal := range before {
		matches += len(deal.Matches)
	}
	if matches != 2 {
		t.Fatalf("expected only active book deal to match two rules, got %d", matches)
	}
	updated.Store(true)
	if err := worker.Poll(context.Background(), now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 || !strings.Contains(sender.last.Title, "all fixture matches") || !strings.Contains(sender.last.Title, "books:") || !strings.Contains(sender.last.Url, "/2001") {
		t.Fatalf("overlap/metadata delivery: %d %+v", sender.calls, sender.last)
	}
	if err := worker.Poll(context.Background(), now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 {
		t.Fatal("duplicate delivery from overlapping feeds/rules")
	}
}
