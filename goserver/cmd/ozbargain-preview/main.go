// ozbargain-preview checks the real RSS feeds with production parsing/scoring,
// using a disposable database and no Discord sender or application credentials.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"dealscanner/internal/ozbargain"
)

func run(ctx context.Context) error {
	rulesPath := flag.String("rules", "", "Optional rules JSON; default: recommended rules")
	polls := flag.Int("polls", 1, "Number of real polls (1–5), one configured interval apart")
	flag.Parse()
	if *polls < 1 || *polls > 5 {
		return fmt.Errorf("polls must be between 1 and 5")
	}
	options := ozbargain.DefaultOptions()
	options.Rules = ozbargain.RecommendedRules()
	if *rulesPath != "" {
		rules, err := ozbargain.LoadRules(*rulesPath)
		if err != nil {
			return err
		}
		options.Rules = rules
	}
	if err := options.Validate(); err != nil {
		return err
	}
	directory, err := os.MkdirTemp("", "ozbargain-preview-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	store, err := ozbargain.OpenStore(filepath.Join(directory, "ozbargain.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	worker, err := ozbargain.NewWorker(store, options, nil, nil)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for poll := 0; poll < *polls; poll++ {
		if poll > 0 {
			timer := time.NewTimer(options.Interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		now = time.Now().UTC()
		if err := worker.Poll(ctx, now); err != nil {
			return err
		}
	}
	previews, err := worker.Preview(ctx, now)
	if err != nil {
		return err
	}
	totals := make(map[string]int)
	for _, rule := range options.Rules {
		totals[rule.Name] = 0
	}
	for _, deal := range previews {
		for _, match := range deal.Matches {
			totals[match.Name]++
		}
	}
	report := struct {
		CheckedAt            time.Time               `json:"checked_at"`
		Note                 string                  `json:"note"`
		MatchingDealsPerRule map[string]int          `json:"matching_deals_per_rule"`
		Deals                []ozbargain.PreviewDeal `json:"deals"`
	}{now, "Read-only RSS preview; no notifications. Momentum compares similar-age new-feed peers; sparse cohorts wait for history. Recent velocity needs consecutive polls.", totals, previews}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
