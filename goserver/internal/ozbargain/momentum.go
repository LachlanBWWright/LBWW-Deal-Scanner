package ozbargain

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gorm.io/gorm"
)

// One point per deal per five-minute age band. Real elapsed exposure is retained;
// age bands only bound storage, and are never used as the rate denominator.
type momentumSample struct {
	DealID        string    `gorm:"primaryKey"`
	Bucket        int       `gorm:"primaryKey"`
	Category      string    `gorm:"index:oz_momentum_category,priority:1"`
	AgeSeconds    float64   `gorm:"index:oz_momentum_category,priority:2;index:oz_momentum_age,priority:1"`
	At            time.Time `gorm:"index;index:oz_momentum_category,priority:3;index:oz_momentum_age,priority:2"`
	Net           int
	RecentNet     int
	RecentSeconds float64
}

type Momentum struct {
	Status             string  `json:"status"`
	Signal             string  `json:"signal"`
	Scope              string  `json:"scope"`
	Peers              int     `json:"peers"`
	Percentile         int     `json:"percentile"`
	NetGain            int     `json:"net_gain"`
	Minutes            float64 `json:"minutes"`
	VotesPerMinute     float64 `json:"votes_per_minute"`
	PeerVotesPerMinute float64 `json:"peer_votes_per_minute"`
	TailProbability    float64 `json:"tail_probability"`
	Ready              bool    `json:"ready"`
	Qualifies          bool    `json:"qualifies"`
}

func observeMomentum(current, previous Deal, now time.Time, options Options) Deal {
	current.MomentumGap = previous.ID != ""
	current.RecentNet = 0
	current.RecentSeconds = 0
	elapsed := now.Sub(previous.UpdatedAt)
	// Do not manufacture a burst after a restart, missed feeds, changed publication
	// metadata, or two reads only seconds apart. A decline counts as zero momentum.
	if previous.ID != "" && previous.PublishedAt.Equal(current.PublishedAt) && elapsed >= 30*time.Second && elapsed <= 2*options.Interval {
		current.MomentumGap = false
		current.RecentSeconds = elapsed.Seconds()
		current.RecentNet = max(0, (current.Positive-current.Negative)-(previous.Positive-previous.Negative))
	}
	return current
}

func momentumPeers(db *gorm.DB, deal Deal, now time.Time, options Options, recent bool, category string) ([]momentumSample, error) {
	age := now.Sub(deal.PublishedAt).Seconds()
	// Similar ages, with a small tolerance for polling cadence in the first minutes.
	// Select ONE nearest-age sample per other deal, avoiding repeated-observation bias.
	query := db.Model(&momentumSample{}).Select("*, ROW_NUMBER() OVER (PARTITION BY deal_id ORDER BY ABS(age_seconds - ?), at DESC) AS position", age).
		Where("deal_id <> ? AND at >= ? AND at <= ? AND age_seconds BETWEEN ? AND ?", deal.ID, now.Add(-options.History), now, max(30, age*0.5-120), age*2+120)
	if category != "" {
		query = query.Where("category = ?", category)
	}
	if recent {
		query = query.Where("recent_seconds BETWEEN ? AND ?", deal.RecentSeconds*0.5, deal.RecentSeconds*2)
	}
	var peers []momentumSample
	err := db.Table("(?) AS peers", query).Where("position = 1").Find(&peers).Error
	return peers, err
}

// momentum compares observed vote arrivals with the chosen percentile of peer
// arrival rates. A Poisson upper-tail check rejects weak evidence without a fixed
// vote floor. It is an evidence heuristic, not a calibrated success probability.
func momentum(db *gorm.DB, deal Deal, now time.Time, options Options, percentile int) (Momentum, error) {
	result := Momentum{Percentile: percentile, Signal: "since publication", Status: "warming_up"}
	age := now.Sub(deal.PublishedAt)
	if deal.MomentumGap {
		result.Status = "observation_gap"
		return result, nil
	}
	if age < time.Minute {
		result.Status = "too_young"
		return result, nil
	}
	result.Minutes = age.Minutes()
	result.NetGain = max(0, deal.Positive-deal.Negative)
	hasRecent := deal.RecentSeconds >= 30
	// A high lifetime total must not rescue a deal which has stopped gaining votes.
	if hasRecent && deal.RecentNet == 0 {
		result.Status = "no_gain"
		result.Signal = "recent interval"
		result.Minutes = deal.RecentSeconds / 60
		result.NetGain = 0
		return result, nil
	}
	// First sightings can use lifetime pace. Once a recent interval exists,
	// require a comparable recent cohort; never rescue slowing deals with totals.
	if hasRecent {
		result.Signal = "recent interval"
		result.NetGain = deal.RecentNet
		result.Minutes = deal.RecentSeconds / 60
	}
	result.VotesPerMinute = float64(result.NetGain) / result.Minutes
	recent := hasRecent
	for _, category := range []string{deal.Category, ""} {
		peers, err := momentumPeers(db, deal, now, options, recent, category)
		if err != nil {
			return result, err
		}
		if len(peers) > result.Peers {
			result.Peers = len(peers)
			result.Scope = category
			if category == "" {
				result.Scope = "all categories"
			}
		}
		if len(peers) < options.MinSamples {
			continue
		}
		rates := make([]float64, 0, len(peers))
		for _, peer := range peers {
			net, minutes := peer.Net, peer.AgeSeconds/60
			if recent {
				net, minutes = peer.RecentNet, peer.RecentSeconds/60
			}
			// Weak regularisation keeps an all-zero cohort from claiming that a single
			// vote has probability zero. This is not a required number of votes.
			rates = append(rates, (float64(max(0, net))+0.5)/(minutes+1))
		}
		sort.Float64s(rates)
		result.Peers = len(rates)
		result.Scope = category
		if category == "" {
			result.Scope = "all categories"
		}
		result.PeerVotesPerMinute = rates[int(math.Ceil(float64(percentile)*float64(len(rates))/100))-1]
		if recent {
			result.Signal = "recent interval"
			result.NetGain = deal.RecentNet
			result.Minutes = deal.RecentSeconds / 60
		}
		result.VotesPerMinute = float64(result.NetGain) / result.Minutes
		result.TailProbability = poissonUpperTail(result.NetGain, result.PeerVotesPerMinute*result.Minutes)
		result.Ready = true
		result.Qualifies = result.VotesPerMinute > result.PeerVotesPerMinute && result.TailProbability <= 0.05
		result.Status = "not_enough_evidence"
		if result.Qualifies {
			result.Status = "promising"
		}
		return result, nil
	}
	return result, nil
}

// P(X >= observed) for Poisson(expected). Only the upper tail can qualify.
// Summing from the observed count avoids cancellation of 1-CDF in rare tails.
func poissonUpperTail(observed int, expected float64) float64 {
	if observed <= 0 || float64(observed) <= expected {
		return 1
	}
	if expected <= 0 {
		return 0
	}
	if expected >= 1000 {
		// Continuity-corrected normal approximation for large means.
		return 0.5 * math.Erfc((float64(observed)-0.5-expected)/math.Sqrt(2*expected))
	}
	logFactorial, _ := math.Lgamma(float64(observed) + 1)
	term := math.Exp(float64(observed)*math.Log(expected) - expected - logFactorial)
	sum := term
	for count := observed + 1; count <= observed+10000; count++ {
		term *= expected / float64(count)
		sum += term
		if term <= sum*1e-14 || term == 0 {
			break
		}
	}
	return min(1, sum)
}

func (m Momentum) reason() string {
	return fmt.Sprintf("+%d net in %.1fm (%s): %.2f votes/min vs p%d %.2f · %d similar-age %s peers", m.NetGain, m.Minutes, m.Signal, m.VotesPerMinute, m.Percentile, m.PeerVotesPerMinute, m.Peers, m.Scope)
}
