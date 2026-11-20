package ozbargain

import (
	"context"
	"time"
)

// PreviewDeal reports rule decisions independently of delivery receipts. Preview
// does not queue messages or modify observations. Poll first to refresh feeds.
type RuleMomentum struct {
	Name       string   `json:"name"`
	Assessment Momentum `json:"assessment"`
}

type PreviewDeal struct {
	Momentum   []RuleMomentum `json:"momentum"`
	ID         string         `json:"id"`
	Category   string         `json:"category"`
	Merchant   string         `json:"merchant"`
	Positive   int            `json:"positive"`
	Negative   int            `json:"negative"`
	AgeMinutes int            `json:"age_minutes"`
	Fresh      bool           `json:"fresh"`
	Matches    []Match        `json:"matches"`
}

func (w *Worker) Preview(ctx context.Context, now time.Time) ([]PreviewDeal, error) {
	var deals []Deal
	if err := w.store.db.WithContext(ctx).Where("published_at >= ?", now.Add(-w.options.MaxAge)).Order("published_at DESC").Find(&deals).Error; err != nil {
		return nil, err
	}
	previews := make([]PreviewDeal, 0, len(deals))
	for _, deal := range deals {
		fresh := now.Sub(deal.UpdatedAt) <= 2*w.options.Interval
		matches := []Match{}
		if fresh {
			found, err := evaluate(w.store.db.WithContext(ctx), deal, now, w.options)
			if err != nil {
				return nil, err
			}
			matches = append(matches, found...)
		}
		assessments := []RuleMomentum{}
		scoped := w.options
		scoped.Categories = nil
		if fresh && available(deal, now, scoped, 0) && supportedVotes(deal, Options{}) {
			for _, rule := range w.options.Rules {
				minAge, maxAge := rule.ages(w.options)
				age := now.Sub(deal.PublishedAt)
				if rule.Trigger != "momentum" || !rule.matches(deal) || age < minAge || age > maxAge {
					continue
				}
				assessment, err := assessMomentumRule(w.store.db.WithContext(ctx), rule, deal, now, w.options)
				if err != nil {
					return nil, err
				}
				assessments = append(assessments, RuleMomentum{Name: rule.Name, Assessment: assessment})
			}
		}
		previews = append(previews, PreviewDeal{ID: deal.ID, Category: deal.Category, Merchant: deal.Merchant, Positive: deal.Positive, Negative: deal.Negative, AgeMinutes: int(now.Sub(deal.PublishedAt) / time.Minute), Fresh: fresh, Matches: matches, Momentum: assessments})
	}
	return previews, nil
}
