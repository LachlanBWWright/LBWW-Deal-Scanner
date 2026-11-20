package ozbargain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRuleSelectorsUniversalAndThresholds(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	deal := Deal{ID: "1", Title: "Camera lens discount", Category: "Computing", Merchant: "shop.example.com", Positive: 12, PublishedAt: now.Add(-10 * time.Minute)}
	options := DefaultOptions()
	options.Categories = []string{"Gaming"} // Superseded by rule-specific selectors.
	options.Rules = []Rule{
		{Name: "camera", Trigger: "votes", MinVotes: 10, Categories: []string{"computing"}, Merchants: []string{"example.com"}, TitleContains: []string{"LENS"}, TitleExcludes: []string{"refurbished"}},
		{Name: "big everywhere", Trigger: "votes", MinVotes: 100},
		{Name: "watch everything", Trigger: "all"},
	}
	if err := options.Validate(); err != nil {
		t.Fatal(err)
	}
	check := func(want, unwanted string) {
		t.Helper()
		reason, err := qualify(s.db, deal, now, options)
		if err != nil || !strings.Contains(reason, want) || (unwanted != "" && strings.Contains(reason, unwanted)) {
			t.Fatalf("reason=%q err=%v", reason, err)
		}
	}
	check("camera:", "big everywhere:")
	deal.Category = "Travel"
	check("watch everything:", "camera:")
	deal.Positive = 120
	check("big everywhere:", "camera:")
	deal.Negative = 13
	reason, err := qualify(s.db, deal, now, options)
	if err != nil || reason != "" {
		t.Fatalf("negative quality gate: %q %v", reason, err)
	}
	deal.Negative = 0
	options.ExcludedStores = []string{"example.com"}
	reason, err = qualify(s.db, deal, now, options)
	if err != nil || reason != "" {
		t.Fatalf("global exclusion: %q %v", reason, err)
	}
}

func TestRulesOverlapBootstrapAndFreshRetry(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	options := DefaultOptions()
	options.Notify = true
	options.Rules = []Rule{{Name: "computing", Trigger: "votes", MinVotes: 10, Categories: []string{"Computing"}}, {Name: "universal", Trigger: "votes", MinVotes: 30}}
	deal := Deal{ID: "123", Title: "Camera", URL: "https://www.ozbargain.com.au/node/123", Category: "Computing", PublishedAt: now.Add(-10 * time.Minute), Positive: 5, FromNew: true}
	if err := s.record(ctx, []Deal{deal}, nil, now, options); err != nil {
		t.Fatal(err)
	}
	deal.Positive = 35
	if err := s.record(ctx, []Deal{deal}, nil, now.Add(3*time.Minute), options); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	worker := testWorker(t, s, options, sender)
	// Simulate a feed outage before the queued alert can be delivered.
	if err := worker.deliver(ctx, now.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 0 {
		t.Fatal("sent stale counts")
	}
	// Only the category rule still qualifies; retry must not use old universal reason.
	deal.Positive = 15
	if err := s.record(ctx, []Deal{deal}, nil, now.Add(15*time.Minute), options); err != nil {
		t.Fatal(err)
	}
	if err := worker.deliver(ctx, now.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 || !strings.Contains(sender.last.Title, "computing:") || strings.Contains(sender.last.Title, "universal:") {
		t.Fatalf("wrong retry: %d %q", sender.calls, sender.last.Title)
	}
	deal.Positive = 120
	if err := s.record(ctx, []Deal{deal}, nil, now.Add(18*time.Minute), options); err != nil {
		t.Fatal(err)
	}
	if err := worker.deliver(ctx, now.Add(18*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 {
		t.Fatal("overlapping rules duplicated notification")
	}
}

func TestRuleConfigRejectsMistakes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	for _, body := range []string{`[]`, `null`, `[{"name":"watch","trigger":"all","typo":1}]`, `[] []`, `{}`} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadRules(path); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
	body := `[{"name":"watch","trigger":"all","title_contains":["camera"]}]`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadRules(path)
	if err != nil {
		t.Fatal(err)
	}
	options := DefaultOptions()
	options.Rules = rules
	if err := options.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []Rule{
		{Name: "bad", Trigger: "typo"}, {Name: "bad", Trigger: "votes"},
		{Name: "bad", Trigger: "all", Categories: []string{" "}},
		{Name: "bad", Trigger: "votes", MinVotes: 10, Percentile: 90},
		{Name: "bad", Trigger: "all", MaxAgeMinutes: 3000},
		{Name: "bad", Trigger: "all", Merchants: []string{"https://example.com"}},
		{Name: "bad", Trigger: "all", Merchants: []string{"example.com:443"}},
		{Name: "bad", Trigger: "all", Merchants: []string{"example.com/path"}},
	} {
		options.Rules = []Rule{rule}
		if err := options.Validate(); err == nil {
			t.Fatalf("accepted %+v", rule)
		}
	}
	options.Rules = []Rule{{Name: "same", Trigger: "all"}, {Name: "SAME", Trigger: "all"}}
	if err := options.Validate(); err == nil {
		t.Fatal("accepted duplicate rule names")
	}
}

func TestRulePercentileAndAgeWindow(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	options.MinSamples = 10
	options.Rules = []Rule{{Name: "category p90", Trigger: "percentile", MinVotes: 10, Percentile: 90, MinAgeMinutes: 5, MaxAgeMinutes: 30}}
	for i := 0; i < 10; i++ {
		if err := s.db.Create(&observation{DealID: time.Duration(i).String(), Bucket: 1, Category: "Computing", Net: 20, At: now.Add(-time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	deal := Deal{ID: "test", Category: "Computing", Positive: 21, PublishedAt: now.Add(-20 * time.Minute)}
	reason, err := qualify(s.db, deal, now, options)
	if err != nil || !strings.Contains(reason, "category p90:") {
		t.Fatalf("percentile: %q %v", reason, err)
	}
	deal.Positive = 20
	reason, err = qualify(s.db, deal, now, options)
	if err != nil || reason != "" {
		t.Fatalf("ties: %q %v", reason, err)
	}
	deal.Positive = 100
	deal.PublishedAt = now.Add(-31 * time.Minute)
	reason, err = qualify(s.db, deal, now, options)
	if err != nil || reason != "" {
		t.Fatalf("age: %q %v", reason, err)
	}
}

func TestRetryDropsFreshDealThatNoLongerMeetsTrigger(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	options.Notify = true
	options.Rules = []Rule{{Name: "hot", Trigger: "votes", MinVotes: 100}}
	deal := Deal{ID: "1", PublishedAt: now.Add(-time.Hour), UpdatedAt: now, Positive: 99}
	if err := s.db.Create(&deal).Error; err != nil {
		t.Fatal(err)
	}
	candidate := alert{DealID: deal.ID, State: "queued", NextAttempt: now, Reason: "old qualification"}
	if err := s.db.Create(&candidate).Error; err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	worker := testWorker(t, s, options, sender)
	if err := worker.deliver(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 0 {
		t.Fatal("sent a deal below its rule threshold")
	}
	var saved alert
	if err := s.db.First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if saved.State != "expired" {
		t.Fatalf("state=%s", saved.State)
	}
}

func TestNamedPercentileNeedsHistoryAndDoesNotReplaceUniversalVotes(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	options.Rules = []Rule{{Name: "Exceptional deals everywhere", Trigger: "votes", MinVotes: 100}, {Name: "Computing percentile", Trigger: "percentile", Categories: []string{"Computing"}, MinVotes: 20, Percentile: 90}}
	deal := Deal{ID: "winner", Title: "Popular computer", Category: "Computing", Positive: 120, PublishedAt: now.Add(-time.Hour)}
	matches, err := evaluate(s.db, deal, now, options)
	if err != nil || len(matches) != 1 || matches[0].Name != "Exceptional deals everywhere" {
		t.Fatalf("cold baseline: %v %v", matches, err)
	}
	// Even when the category's normal vote count is much higher, a universal
	// fixed-vote rule must remain independent of the percentile decision.
	for i := 0; i < options.MinSamples; i++ {
		row := observation{DealID: time.Duration(i).String(), Category: "Computing", Bucket: 4, Net: 200, At: now.Add(-24 * time.Hour)}
		if err := s.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	matches, err = evaluate(s.db, deal, now, options)
	if err != nil || len(matches) != 1 || matches[0].Name != "Exceptional deals everywhere" {
		t.Fatalf("mature baseline: %v %v", matches, err)
	}
	deal.Positive = 250
	matches, err = evaluate(s.db, deal, now, options)
	if err != nil || len(matches) != 2 {
		t.Fatalf("overlapping mature rules: %v %v", matches, err)
	}
}

func TestUnsentDealCanRequalifyWithoutReplayingSentOrSuppressed(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	options := DefaultOptions()
	options.Notify = true
	options.Rules = []Rule{{Name: "votes", Trigger: "votes", MinVotes: 100}}
	deal := Deal{ID: "1", Title: "Recovering deal", URL: "https://www.ozbargain.com.au/node/1", Positive: 99, PublishedAt: now.Add(-time.Hour)}
	if err := s.record(ctx, []Deal{deal}, nil, now, options); err != nil {
		t.Fatal(err)
	}
	deal.Positive = 110
	if err := s.record(ctx, []Deal{deal}, nil, now.Add(time.Minute), options); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{fail: true}
	worker := testWorker(t, s, options, sender)
	if err := worker.deliver(ctx, now.Add(time.Minute)); err == nil {
		t.Fatal("expected send failure")
	}
	deal.Positive = 99
	if err := s.record(ctx, []Deal{deal}, nil, now.Add(4*time.Minute), options); err != nil {
		t.Fatal(err)
	}
	if err := worker.deliver(ctx, now.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 {
		t.Fatal("sent after falling below threshold")
	}
	deal.Positive = 130
	sender.fail = false
	if err := s.record(ctx, []Deal{deal}, nil, now.Add(7*time.Minute), options); err != nil {
		t.Fatal(err)
	}
	if err := worker.deliver(ctx, now.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 2 {
		t.Fatalf("never requalified after temporary drop: %d calls", sender.calls)
	}
	for _, state := range []string{"sent", "suppressed", "observed"} {
		if err := s.db.Model(&alert{}).Where("deal_id = ?", deal.ID).Update("state", state).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.record(ctx, []Deal{deal}, nil, now.Add(10*time.Minute), options); err != nil {
			t.Fatal(err)
		}
		if err := worker.deliver(ctx, now.Add(10*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if sender.calls != 2 {
			t.Fatalf("replayed %s receipt", state)
		}
	}
}

func TestAllTriggerStatusGatesAndZeroVoteMatch(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	options.Rules = []Rule{{Name: "watch", Trigger: "all"}}
	original := Deal{ID: "1", Title: "Brand new product", PublishedAt: now}
	past, future := now.Add(-time.Minute), now.Add(time.Minute)
	unavailable := original
	unavailable.Unavailable = true
	upcoming := original
	upcoming.Upcoming = true
	starts := original
	starts.StartsAt = &future
	expired := original
	expired.ExpiresAt = &past
	futurePost := original
	futurePost.PublishedAt = future
	negative := original
	negative.Negative = 1
	cases := []struct {
		name string
		deal Deal
		want bool
	}{
		{"zero votes immediately", original, true},
		{"unavailable", unavailable, false},
		{"upcoming", upcoming, false},
		{"future start", starts, false},
		{"expired", expired, false},
		{"future publication", futurePost, false},
		{"negative quality", negative, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matches, err := evaluate(s.db, tc.deal, now, options)
			if err != nil || (len(matches) > 0) != tc.want {
				t.Fatalf("matches=%v err=%v", matches, err)
			}
		})
	}
}

func TestPreviewIsReadOnlyAndDoesNotShowStaleMatches(t *testing.T) {
	store := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	options.Rules = []Rule{{Name: "watch", Trigger: "all"}}
	sender := &fakeSender{}
	worker := testWorker(t, store, options, sender)
	for _, deal := range []Deal{
		{ID: "fresh", PublishedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "stale", PublishedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
	} {
		if err := store.db.Create(&deal).Error; err != nil {
			t.Fatal(err)
		}
	}
	previews, err := worker.Preview(context.Background(), now)
	if err != nil || len(previews) != 2 {
		t.Fatalf("preview: %v %v", previews, err)
	}
	for _, deal := range previews {
		if (deal.ID == "fresh") != (len(deal.Matches) == 1) {
			t.Fatalf("wrong freshness decision: %+v", deal)
		}
	}
	var receipts int64
	if err := store.db.Model(&alert{}).Count(&receipts).Error; err != nil {
		t.Fatal(err)
	}
	if receipts != 0 || sender.calls != 0 {
		t.Fatal("preview mutated delivery state")
	}
}

func TestRecommendedRulesMatchShippedExample(t *testing.T) {
	rules, err := LoadRules("../../../config/ozbargain-rules.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rules, RecommendedRules()) {
		t.Fatal("shipped example has diverged from recommended preview rules")
	}
	options := DefaultOptions()
	options.Rules = rules
	if err := options.Validate(); err != nil {
		t.Fatal(err)
	}
}
