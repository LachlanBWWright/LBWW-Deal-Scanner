package ozbargain

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

type liveTransport struct {
	base        http.RoundTripper
	statuses    map[int]int
	conditional int
}

func (r *liveTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Header.Get("If-None-Match") != "" || request.Header.Get("If-Modified-Since") != "" {
		r.conditional++
	}
	response, err := r.base.RoundTrip(request)
	if response != nil {
		r.statuses[response.StatusCode]++
	}
	return response, err
}

// Explicitly opt-in: normal tests never depend on OzBargain availability and
// never make network requests. The live run uses the production fetch and poll.
func TestLiveRSS(t *testing.T) {
	if os.Getenv("OZBARGAIN_LIVE_TEST") != "1" {
		t.Skip("set OZBARGAIN_LIVE_TEST=1 to validate real public RSS feeds")
	}
	ctx := context.Background()
	store := testStore(t)
	options := DefaultOptions()
	options.Rules = RecommendedRules()
	worker := testWorker(t, store, options, nil)
	recorder := &liveTransport{base: http.DefaultTransport, statuses: make(map[int]int)}
	worker.client.Transport = recorder
	now := time.Now().UTC()
	if err := worker.Poll(ctx, now); err != nil {
		t.Fatal(err)
	}
	var caches []feedCache
	if err := store.db.Find(&caches).Error; err != nil {
		t.Fatal(err)
	}
	if len(caches) != options.Pages+1 {
		t.Fatalf("expected all four production feeds, got %d", len(caches))
	}
	newIDs := make(map[string]bool)
	for _, cache := range caches {
		var raw struct {
			Channel struct {
				Items []struct {
					Link string `xml:"link"`
				} `xml:"item"`
			} `xml:"channel"`
		}
		if err := xml.Unmarshal(cache.Body, &raw); err != nil {
			t.Fatal(err)
		}
		deals, err := parseFeed(bytes.NewReader(cache.Body))
		if err != nil {
			t.Fatal(err)
		}
		if len(deals) == 0 || len(deals) != len(raw.Channel.Items) {
			t.Fatalf("%s: parsed %d of %d items (%v)", cache.URL, len(deals), len(raw.Channel.Items), err)
		}
		unique := 0
		if cache.URL != worker.baseURL+"/feed" {
			for _, deal := range deals {
				if !newIDs[deal.ID] {
					unique++
				}
				newIDs[deal.ID] = true
			}
			if unique == 0 {
				t.Fatalf("pagination repeated all deals: %s", cache.URL)
			}
		}
		t.Logf("%s: HTTP 200, parsed all %d items, %d new paginated IDs, validators present=%t", cache.URL, len(deals), unique, cache.ETag != "" || cache.Modified != "")
	}
	previews, err := worker.Preview(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int)
	for _, rule := range options.Rules {
		counts[rule.Name] = 0
	}
	for _, deal := range previews {
		if !deal.Fresh || deal.ID == "" || deal.Category == "" {
			t.Fatalf("incomplete live observation: %+v", deal)
		}
		for _, match := range deal.Matches {
			counts[match.Name]++
		}
	}
	t.Logf("%d recent unique deals; rule matches: %v", len(previews), counts)
	// Repeat with the actual returned validators, exercising real HTTP 304 caching
	// where supported. A changed feed is allowed to return 200 instead.
	if err := worker.Poll(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if recorder.conditional == 0 {
		t.Fatal("live feeds returned no cache validators")
	}
	var queued int64
	if err := store.db.Model(&alert{}).Where("state IN ?", []string{"queued", "sent"}).Count(&queued).Error; err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatal("read-only live test created delivery jobs")
	}
	t.Logf("conditional requests=%d; HTTP statuses=%v; notifications=0", recorder.conditional, recorder.statuses)
	// Every-match/category/merchant selectors must work with the real parsed fields,
	// even if today's votes happen not to reach the recommended thresholds.
	checked := 0
	for _, cache := range caches {
		deals, err := parseFeed(bytes.NewReader(cache.Body))
		if err != nil {
			t.Fatal(err)
		}
		for _, deal := range deals {
			if !available(deal, now, Options{MaxAge: options.MaxAge}, 0) || !supportedVotes(deal, Options{}) {
				continue
			}
			probe := options
			probe.Rules = []Rule{{Name: "actual category", Trigger: "all", Categories: []string{deal.Category}, TitleContains: []string{deal.Title}}}
			if deal.Merchant != "" {
				probe.Rules[0].Merchants = []string{deal.Merchant}
			}
			matches, err := evaluate(store.db, deal, now, probe)
			if err != nil || len(matches) != 1 {
				t.Fatalf("real-feed selector failed for %s: %v %v", deal.ID, matches, err)
			}
			probe.Rules[0].Categories = []string{fmt.Sprintf("not-a-category-%s", deal.ID)}
			matches, err = evaluate(store.db, deal, now, probe)
			if err != nil || len(matches) != 0 {
				t.Fatalf("real-feed category exclusion failed: %v %v", matches, err)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no currently available deal to validate category selectors")
	}
	t.Logf("validated category, merchant and literal-title matching/exclusion for %d real feed entries", checked)
}
