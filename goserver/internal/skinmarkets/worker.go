package skinmarkets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"dealscanner/internal/notifications"
)

type Sender interface {
	Send(context.Context, notifications.AppNotification) error
}
type Options struct {
	Enabled  []Market
	Rules    []Rule
	Notify   bool
	Interval time.Duration
}
type baselineCache struct {
	values map[string]Baseline
	until  time.Time
}
type Worker struct {
	store       *Store
	client      *Client
	options     Options
	sender      Sender
	onDelivered func(notifications.AppNotification)
	baselinesMu sync.Mutex
	baselines   map[string]baselineCache
}

func NewWorker(store *Store, client *Client, options Options, sender Sender, onDelivered func(notifications.AppNotification)) (*Worker, error) {
	if store == nil || client == nil {
		return nil, fmt.Errorf("skin market store and client required")
	}
	if err := ValidateRules(options.Rules); err != nil {
		return nil, err
	}
	if options.Interval < 30*time.Second {
		return nil, fmt.Errorf("skin market poll interval must be at least 30 seconds")
	}
	if options.Notify && sender == nil {
		return nil, fmt.Errorf("skin market notification sender required")
	}
	enabled := map[Market]bool{}
	for _, m := range options.Enabled {
		if !validMarket(m) || enabled[m] {
			return nil, fmt.Errorf("unsupported or duplicate skin market %s", m)
		}
		enabled[m] = true
		if err := client.Ready(m); err != nil {
			return nil, err
		}
	}
	if len(enabled) == 0 {
		return nil, fmt.Errorf("enable at least one skin market")
	}
	for _, r := range options.Rules {
		for _, m := range r.Markets {
			if !enabled[m] {
				return nil, fmt.Errorf("rule %s references disabled market %s", r.ID, m)
			}
		}
	}
	return &Worker{store: store, client: client, options: options, sender: sender, onDelivered: onDelivered, baselines: map[string]baselineCache{}}, nil
}
func ruleKey(r Rule) string {
	data, _ := json.Marshal(r)
	sum := sha256.Sum256(data)
	return r.ID + ":" + hex.EncodeToString(sum[:8])
}
func (w *Worker) baseline(ctx context.Context, r Rule) (Baseline, error) {
	if err := ctx.Err(); err != nil {
		return Baseline{}, err
	}
	if r.MinDiscountPercent == nil {
		return Baseline{}, nil
	}
	w.baselinesMu.Lock()
	defer w.baselinesMu.Unlock()
	cached := w.baselines[r.Currency]
	if time.Now().After(cached.until) {
		return Baseline{}, nil
	}
	return cached.values[r.Name], nil
}
func (w *Worker) refreshBaselines(ctx context.Context) {
	names := map[string][]string{}
	for _, r := range w.options.Rules {
		if r.MinDiscountPercent != nil {
			found := false
			for _, name := range names[r.Currency] {
				if name == r.Name {
					found = true
				}
			}
			if !found {
				names[r.Currency] = append(names[r.Currency], r.Name)
			}
		}
	}
	if len(names) == 0 {
		return
	}
	for ctx.Err() == nil {
		delay := 5 * time.Minute
		for currency, wanted := range names {
			values := map[string]Baseline{}
			failed := false
			for start := 0; start < len(wanted); start += 20 {
				batch, err := w.client.Baselines(ctx, currency, wanted[start:min(start+20, len(wanted))])
				if err != nil {
					failed = true
					log.Printf("Skin market reference prices: %v", err)
					if backoff := errorBackoff(err); backoff > delay {
						delay = backoff
					}
					break
				}
				for name, value := range batch {
					values[name] = value
				}
			}
			if !failed {
				w.baselinesMu.Lock()
				w.baselines[currency] = baselineCache{values, time.Now().Add(10 * time.Minute)}
				w.baselinesMu.Unlock()
			}
		}
		if !wait(ctx, delay) {
			return
		}
	}
}
func (w *Worker) Observe(ctx context.Context, r Rule, listings []Listing, live bool) error {
	prefix := string(listingsMarket(listings)) + ":" + ruleKey(r)
	if len(listings) == 0 {
		return nil
	}
	warm, err := w.store.Warm(ctx, prefix)
	if err != nil {
		return err
	}
	base, err := w.baseline(ctx, r)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, l := range listings {
		if l.Name != r.Name || l.Currency != r.Currency {
			continue
		}
		matched := Match(r, l, base)
		title := fmt.Sprintf("%s %.2f — %s (%s)", l.Currency, float64(l.PriceMinor)/100, l.Name, l.Market)
		if l.Float != nil {
			title += fmt.Sprintf("; float %.8f", *l.Float)
		}
		if l.Phase != "" {
			title += "; " + l.Phase
		}
		if l.Seed != nil {
			title += fmt.Sprintf("; seed %d", *l.Seed)
		}
		if l.TradeLockHours != nil {
			title += fmt.Sprintf("; trade lock %.1fh", *l.TradeLockHours)
		}
		if r.PurchaseFeeBPS > 0 || r.PurchaseFixedFeeMinor > 0 {
			cost := l.PriceMinor + (l.PriceMinor*r.PurchaseFeeBPS+9999)/10000 + r.PurchaseFixedFeeMinor
			title += fmt.Sprintf("; configured purchase cost %s %.2f", r.Currency, float64(cost)/100)
		}
		if r.MinDiscountPercent != nil && base.MedianMinor > 0 {
			title += fmt.Sprintf("; reference 7d median %s %.2f (%d sales)", r.Currency, float64(base.MedianMinor)/100, base.Volume)
		}
		price := float64(l.PriceMinor) / 100
		n := notifications.AppNotification{Kind: "deal", Source: string(l.Market), Title: title + "\n" + l.URL, Url: l.URL, Price: &price}
		key := prefix + ":" + l.ID
		if err = w.store.Observe(ctx, key, l, n, matched, warm || live || r.NotifyExisting, w.options.Notify, now); err != nil {
			return err
		}
	}
	return w.store.SetWarm(ctx, prefix)
}
func listingsMarket(listings []Listing) Market {
	if len(listings) > 0 {
		return listings[0].Market
	}
	return ""
}
func (w *Worker) pollRule(ctx context.Context, m Market, r Rule) error {
	listings, err := w.client.Listings(ctx, m, r)
	if err != nil {
		return err
	}
	// Persist a successful empty initial snapshot too, so the first later arrival
	// is not mistaken for pre-existing stock.
	if len(listings) == 0 {
		return w.store.SetWarm(ctx, string(m)+":"+ruleKey(r))
	}
	return w.Observe(ctx, r, listings, false)
}
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
func (w *Worker) runMarket(ctx context.Context, m Market) {
	var rules []Rule
	for _, r := range w.options.Rules {
		if r.Includes(m) {
			rules = append(rules, r)
		}
	}
	if len(rules) == 0 {
		return
	}
	if m == Skinport {
		w.runSkinport(ctx, rules)
		return
	}
	index := 0
	for ctx.Err() == nil {
		err := w.pollRule(ctx, m, rules[index])
		delay := w.options.Interval
		if err != nil {
			log.Printf("Skin market %s: %v", m, err)
			if backoff := errorBackoff(err); backoff > delay {
				delay = backoff
			}
		} else {
			index = (index + 1) % len(rules)
		}
		if !wait(ctx, delay) {
			return
		}
	}
}
func (w *Worker) Deliver(ctx context.Context, now time.Time) error {
	if !w.options.Notify {
		return nil
	}
	rows, err := w.store.Pending(ctx, now)
	if err != nil {
		return err
	}
	for _, p := range rows {
		var n notifications.AppNotification
		if err = json.Unmarshal(p.Payload, &n); err != nil {
			return fmt.Errorf("invalid skin notification payload")
		}
		if err = w.sender.Send(ctx, n); err != nil {
			if err = w.store.Retry(ctx, p, now); err != nil {
				return err
			}
			continue
		}
		if err = w.store.Delivered(ctx, p.Key); err != nil {
			return err
		}
		if w.onDelivered != nil {
			w.onDelivered(n)
		}
	}
	return nil
}
func (w *Worker) Run(ctx context.Context) {
	var group sync.WaitGroup
	group.Add(1)
	go func() { defer group.Done(); w.refreshBaselines(ctx) }()
	for _, m := range w.options.Enabled {
		group.Add(1)
		go func(m Market) { defer group.Done(); w.runMarket(ctx, m) }(m)
	}
	defer group.Wait()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := w.Deliver(ctx, now); err != nil {
				log.Printf("Skin market delivery: %v", err)
			}
			if err := w.store.Prune(ctx, now); err != nil {
				log.Printf("Skin market retention: %v", err)
			}
		}
	}
}
