package ozbargain

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func seedMomentum(t *testing.T, s *Store, now time.Time, category string, count, net int, age time.Duration, recentNet int, recentDuration time.Duration) {
	t.Helper()
	var samples []momentumSample
	for i := 0; i < count; i++ {
		samples = append(samples, momentumSample{DealID: fmt.Sprintf("%s-%d", category, i), Bucket: int(age / (5 * time.Minute)), Category: category, AgeSeconds: age.Seconds(), At: now, Net: net, RecentNet: recentNet, RecentSeconds: recentDuration.Seconds()})
	}
	if err := s.db.Create(&samples).Error; err != nil {
		t.Fatal(err)
	}
}

func TestDefaultMomentumCanAlertWithFewVotesAndRejectSamePaceInBusyCohort(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name    string
		peerNet int
		want    bool
	}{{"quiet cohort", 0, true}, {"busy cohort", 5, false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			options := DefaultOptions()
			seedMomentum(t, s, now, "Computing", options.MinSamples, tc.peerNet, 3*time.Minute, 0, 0)
			deal := Deal{ID: "candidate", Category: "Computing", Positive: 3, PublishedAt: now.Add(-2 * time.Minute)}
			matches, err := evaluate(s.db, deal, now, options)
			if err != nil || (len(matches) > 0) != tc.want {
				t.Fatalf("three-vote decision: %v %v", matches, err)
			}
			if tc.want && !strings.Contains(matches[0].Reason, "votes/min") {
				t.Fatalf("missing momentum explanation: %+v", matches)
			}
		})
	}
}

func TestMomentumRejectsOneVoteNoiseEvenWithHighEmpiricalRank(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	seedMomentum(t, s, now, "Computing", options.MinSamples, 0, 2*time.Minute, 0, 0)
	deal := Deal{ID: "candidate", Category: "Computing", Positive: 1, PublishedAt: now.Add(-time.Minute)}
	assessment, err := momentum(s.db, deal, now, options, 90)
	if err != nil || !assessment.Ready || assessment.Qualifies || assessment.TailProbability <= 0.05 {
		t.Fatalf("weak evidence: %+v %v", assessment, err)
	}
}

func TestRecentMomentumRejectsPopularStalledDealAndDetectsAcceleration(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name        string
		total, gain int
		want        bool
	}{{"old high total stalled", 500, 0, false}, {"slow high total", 500, 1, false}, {"young accelerating", 8, 6, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			options := DefaultOptions()
			seedMomentum(t, s, now, "Computing", options.MinSamples, 5, 10*time.Minute, 1, time.Minute)
			deal := Deal{ID: "candidate", Category: "Computing", Positive: tc.total, PublishedAt: now.Add(-10 * time.Minute), RecentNet: tc.gain, RecentSeconds: 60}
			matches, err := evaluate(s.db, deal, now, options)
			if err != nil || (len(matches) > 0) != tc.want {
				t.Fatalf("recent decision: %v %v", matches, err)
			}
			if tc.want && !strings.Contains(matches[0].Reason, "recent interval") {
				t.Fatalf("not using recent rate: %v", matches)
			}
		})
	}
}

func TestRecentMomentumWaitsForComparableIntervals(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	seedMomentum(t, s, now, "Computing", options.MinSamples, 0, 10*time.Minute, 0, 0)
	deal := Deal{ID: "candidate", Category: "Computing", Positive: 500, PublishedAt: now.Add(-10 * time.Minute), RecentNet: 1, RecentSeconds: 60}
	result, err := momentum(s.db, deal, now, options, 90)
	if err != nil || result.Ready || result.Qualifies {
		t.Fatalf("lifetime totals rescued sparse recent cohort: %+v %v", result, err)
	}
}

func TestMomentumCategoryFallbackUniquePeersAndHistory(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	options.MinSamples = 10
	seedMomentum(t, s, now, "Other", 10, 0, 3*time.Minute, 0, 0)
	deal := Deal{ID: "candidate", Category: "Computing", Positive: 3, PublishedAt: now.Add(-2 * time.Minute)}
	result, err := momentum(s.db, deal, now, options, 90)
	if err != nil || !result.Qualifies || result.Scope != "all categories" || result.Peers != 10 {
		t.Fatalf("global fallback: %+v %v", result, err)
	}
	// Multiple age samples for a single deal must never masquerade as more peers.
	for i := 0; i < 10; i++ {
		row := momentumSample{DealID: "single-computing", Bucket: 100 + i, Category: "Computing", AgeSeconds: 180 + float64(i), At: now, Net: 100}
		if err := s.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	peers, err := momentumPeers(s.db, deal, now, options, false, "Computing")
	if err != nil || len(peers) != 1 {
		t.Fatalf("repeated samples counted as peers: %d %v", len(peers), err)
	}
	// Enough computing history changes the baseline; the global quiet cohort must
	// not override a category where this pace is ordinary.
	seedMomentum(t, s, now, "Computing", 10, 10, 3*time.Minute, 0, 0)
	result, err = momentum(s.db, deal, now, options, 90)
	if err != nil || result.Qualifies || result.Scope != "Computing" {
		t.Fatalf("category baseline ignored: %+v %v", result, err)
	}
	if err := s.db.Model(&momentumSample{}).Where("1 = 1").Update("at", now.Add(-options.History-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	result, err = momentum(s.db, deal, now, options, 90)
	if err != nil || result.Ready || result.Qualifies {
		t.Fatalf("stale history used: %+v %v", result, err)
	}
}

func TestMomentumNoSelfComparisonOrFirstPollOrderBias(t *testing.T) {
	now := time.Now().UTC()
	options := DefaultOptions()
	options.MinSamples = 10
	var deals []Deal
	for i := 0; i < 10; i++ {
		deals = append(deals, Deal{ID: fmt.Sprint(i), Category: "Computing", PublishedAt: now.Add(-3 * time.Minute), FromNew: true})
	}
	winner := Deal{ID: "winner", Category: "Computing", PublishedAt: now.Add(-2 * time.Minute), Positive: 3, FromNew: true}
	for _, first := range []bool{true, false} {
		s := testStore(t)
		batch := append([]Deal{}, deals...)
		if first {
			batch = append([]Deal{winner}, batch...)
		} else {
			batch = append(batch, winner)
		}
		if err := s.record(context.Background(), batch, nil, now, options); err != nil {
			t.Fatal(err)
		}
		assessment, err := momentum(s.db, winner, now, options, 90)
		if err != nil || !assessment.Qualifies || assessment.Peers != 10 {
			t.Fatalf("batch order: %+v %v", assessment, err)
		}
		var receipt alert
		if err := s.db.Where("deal_id = ?", winner.ID).First(&receipt).Error; err != nil {
			t.Fatal(err)
		}
		if receipt.State != "suppressed" {
			t.Fatal("bootstrap flooded momentum alerts")
		}
	}
}

func TestMomentumPollingAlertsYoungLowVoteDealAndDeduplicates(t *testing.T) {
	now := time.Now().UTC()
	var phase atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		var feed strings.Builder
		feed.WriteString(`<rss xmlns:ozb="https://www.ozbargain.com.au"><channel>`)
		for i := 0; i < 20; i++ {
			body := rss(fmt.Sprint(i+1), 0, now.Add(-4*time.Minute), "")
			feed.WriteString(strings.Split(strings.Split(body, "<channel>")[1], "</channel>")[0])
		}
		if phase.Load() > 0 {
			body := rss("999", 3, now.Add(-time.Minute), "")
			feed.WriteString(strings.Split(strings.Split(body, "<channel>")[1], "</channel>")[0])
		}
		feed.WriteString(`</channel></rss>`)
		fmt.Fprint(w, feed.String())
	}))
	defer server.Close()
	s := testStore(t)
	options := DefaultOptions()
	options.Notify = true
	sender := &fakeSender{}
	worker := testWorker(t, s, options, sender)
	worker.baseURL = server.URL
	if err := worker.Poll(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	phase.Store(1)
	if err := worker.Poll(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 || !strings.Contains(sender.last.Title, "+3 net") || !strings.Contains(sender.last.Title, "votes/min") {
		t.Fatalf("young deal not alerted quickly: %d %s", sender.calls, sender.last.Title)
	}
	if err := worker.Poll(context.Background(), now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 {
		t.Fatal("duplicate momentum alert")
	}
}

func TestMomentumObservationUsesElapsedTimeAndRejectsGaps(t *testing.T) {
	now := time.Now().UTC()
	options := DefaultOptions()
	previous := Deal{ID: "1", Positive: 5, PublishedAt: now.Add(-5 * time.Minute), UpdatedAt: now.Add(-time.Minute)}
	current := previous
	current.Positive = 8
	got := observeMomentum(current, previous, now, options)
	if got.RecentNet != 3 || got.RecentSeconds != 60 {
		t.Fatalf("elapsed gain: %+v", got)
	}
	current.Positive = 4
	got = observeMomentum(current, previous, now, options)
	if got.RecentNet != 0 || got.RecentSeconds != 60 {
		t.Fatalf("decline counted as momentum: %+v", got)
	}
	previous.UpdatedAt = now.Add(-time.Hour)
	got = observeMomentum(current, previous, now, options)
	if got.RecentSeconds != 0 || !got.MomentumGap {
		t.Fatal("gap manufactured recent velocity")
	}
}

func TestPoissonTail(t *testing.T) {
	for _, tc := range []struct {
		n          int
		mean, want float64
	}{
		{0, 1, 1}, {1, 0.5, 0.3934693402873666}, {3, 1, 0.0803013970713942}, {4, 1, 0.01898815687615381}, {10, 5, 0.03182805730620481}, {1, 0.1, 0.09516258196404043}, {100000, 0.5, 0},
	} {
		got := poissonUpperTail(tc.n, tc.mean)
		if math.Abs(got-tc.want) > 1e-10 {
			t.Fatalf("P(X>=%d|%g)=%g want %g", tc.n, tc.mean, got, tc.want)
		}
	}
	if got := poissonUpperTail(1100, 1000); got <= 0 || got >= 0.05 {
		t.Fatalf("large-mean approximation: %g", got)
	}
}

func TestMomentumRuleSensitivityIsRelativeNotAVoteFloor(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	for i := 0; i < 20; i++ {
		net := 0
		if i >= 16 {
			net = 4
		}
		row := momentumSample{DealID: fmt.Sprint(i), Category: "Computing", AgeSeconds: 300, At: now, Net: net}
		if err := s.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	deal := Deal{ID: "candidate", Category: "Computing", PublishedAt: now.Add(-2 * time.Minute), Positive: 3}
	matches, err := evaluate(s.db, deal, now, options)
	if err != nil || len(matches) != 1 || matches[0].Name != "Computing and gaming momentum" {
		t.Fatalf("p80 vs p90: %v %v", matches, err)
	}
}

func TestMomentumRulesRejectFixedVoteFloors(t *testing.T) {
	options := DefaultOptions()
	options.Rules[0].MinVotes = 20
	if err := options.Validate(); err == nil {
		t.Fatal("accepted a hard floor on a momentum rule")
	}
}

func TestMomentumGapCannotRequalifyUsingOldTotal(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	options := DefaultOptions()
	seedMomentum(t, s, now, "Computing", options.MinSamples, 0, 10*time.Minute, 0, 0)
	deal := Deal{ID: "candidate", Category: "Computing", Positive: 500, PublishedAt: now.Add(-10 * time.Minute), MomentumGap: true}
	matches, err := evaluate(s.db, deal, now, options)
	if err != nil || len(matches) != 0 {
		t.Fatalf("old total used after observation gap: %v %v", matches, err)
	}
}
