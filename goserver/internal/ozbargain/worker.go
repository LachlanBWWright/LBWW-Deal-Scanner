package ozbargain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dealscanner/internal/notifications"
	"gorm.io/gorm/clause"
)

type Options struct {
	Rules          []Rule
	Interval       time.Duration
	Pages          int
	MinVotes       int
	Percentile     int
	MinSamples     int
	MaxAge         time.Duration
	History        time.Duration
	Notify         bool
	Categories     []string
	ExcludedStores []string
}

func DefaultOptions() Options {
	return Options{Rules: RecommendedRules(), Interval: time.Minute, Pages: 3, MinVotes: 20, Percentile: 90, MinSamples: 20, MaxAge: 24 * time.Hour, History: 28 * 24 * time.Hour}
}
func (o Options) Validate() error {
	if o.Interval < time.Minute || o.Pages < 1 || o.Pages > 10 || o.MinVotes < 1 || o.Percentile < 1 || o.Percentile > 99 || o.MinSamples < 10 || o.MaxAge < 15*time.Minute || o.MaxAge > 48*time.Hour || o.History < 24*time.Hour || o.History > 90*24*time.Hour {
		return fmt.Errorf("invalid OzBargain options: interval >= 60s, pages 1–10, votes >= 1, percentile 1–99, samples >= 10, max age 15m–48h, history 1–90d required")
	}
	return o.validateRules()
}

type Sender interface {
	Send(context.Context, notifications.AppNotification) error
}
type Worker struct {
	store   *Store
	options Options
	sender  Sender
	client  *http.Client
	baseURL string
	// Called only after confirmed delivery, for the existing recent-results view.
	onSent func(notifications.AppNotification)
}

func NewWorker(store *Store, options Options, sender Sender, onSent func(notifications.AppNotification)) (*Worker, error) {
	if store == nil {
		return nil, fmt.Errorf("OzBargain requires a store")
	}
	if err := options.Validate(); err != nil {
		return nil, err
	}
	if options.Notify && sender == nil {
		return nil, fmt.Errorf("OzBargain notifications require a sender")
	}
	return &Worker{store: store, options: options, sender: sender, client: &http.Client{Timeout: 20 * time.Second}, baseURL: "https://www.ozbargain.com.au", onSent: onSent}, nil
}
func (w *Worker) Run(ctx context.Context) {
	for {
		if err := w.Poll(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
			log.Printf("OzBargain feed worker: %v", err)
		}
		timer := time.NewTimer(w.options.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (w *Worker) fetch(ctx context.Context, address string, now time.Time) ([]Deal, *feedCache, error) {
	cache, err := w.store.cache(ctx, address)
	if err != nil {
		return nil, nil, err
	}
	if now.Before(cache.NextAttempt) {
		return nil, nil, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("User-Agent", "LBWW-Deal-Scanner/1.0 (+https://github.com/LachlanBWWright/LBWW-Deal-Scanner)")
	request.Header.Set("Accept", "application/rss+xml, application/xml;q=0.9")
	if len(cache.Body) > 0 {
		request.Header.Set("If-None-Match", cache.ETag)
		request.Header.Set("If-Modified-Since", cache.Modified)
	}
	response, err := w.client.Do(request)
	if err != nil {
		return nil, nil, err
	}
	if response == nil || response.Body == nil {
		return nil, nil, fmt.Errorf("empty OzBargain HTTP response")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500 {
		cache.NextAttempt = now.Add(10 * time.Minute)
		if response.StatusCode == http.StatusForbidden {
			cache.NextAttempt = now.Add(time.Hour)
		}
		if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 && seconds <= 31536000 {
			cache.NextAttempt = now.Add(time.Duration(seconds) * time.Second)
		} else if at, err := http.ParseTime(response.Header.Get("Retry-After")); err == nil && at.After(now) {
			cache.NextAttempt = at
		}
		if err := w.store.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&cache).Error; err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("RSS HTTP %d; next attempt %s", response.StatusCode, cache.NextAttempt.Format(time.RFC3339))
	}
	body := cache.Body
	if response.StatusCode == http.StatusOK {
		body, err = io.ReadAll(io.LimitReader(response.Body, 2*1024*1024+1))
		if err != nil {
			return nil, nil, err
		}
		if len(body) > 2*1024*1024 {
			return nil, nil, fmt.Errorf("RSS response exceeds 2 MiB")
		}
		cache.Body = body
		cache.ETag = response.Header.Get("ETag")
		cache.Modified = response.Header.Get("Last-Modified")
	} else if response.StatusCode != http.StatusNotModified || len(body) == 0 {
		return nil, nil, fmt.Errorf("unexpected RSS HTTP %d", response.StatusCode)
	}
	deals, err := parseFeed(bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	cache.NextAttempt = time.Time{}
	return deals, &cache, nil
}

func (w *Worker) Poll(ctx context.Context, now time.Time) error {
	byID := make(map[string]Deal)
	var caches []feedCache
	var failures []error
	feeds := []string{w.baseURL + "/feed"}
	for page := 0; page < w.options.Pages; page++ {
		feeds = append(feeds, fmt.Sprintf("%s/deals/feed?page=%d", w.baseURL, page))
	}
	// Front page is read first so the later unfiltered new-feed copy wins overlaps.
	for index, address := range feeds {
		deals, cache, err := w.fetch(ctx, address, now)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", address, err))
			continue
		}
		if cache == nil {
			continue
		}
		caches = append(caches, *cache)
		for _, deal := range deals {
			deal.FromNew = index > 0
			byID[deal.ID] = deal
		}
	}
	deals := make([]Deal, 0, len(byID))
	for _, deal := range byID {
		deals = append(deals, deal)
	}
	if err := w.store.record(ctx, deals, caches, now, w.options); err != nil {
		return err
	}
	if err := w.deliver(ctx, now); err != nil {
		failures = append(failures, err)
	}
	if err := w.store.prune(ctx, now.Add(-w.options.History)); err != nil {
		failures = append(failures, err)
	}
	log.Printf("OzBargain: observed %d deals from %d feeds (notifications enabled: %t)", len(deals), len(caches), w.options.Notify)
	return errors.Join(failures...)
}

func eligible(deal Deal, now time.Time, options Options) bool {
	return available(deal, now, options, 5*time.Minute)
}

func available(deal Deal, now time.Time, options Options, minAge time.Duration) bool {
	age := now.Sub(deal.PublishedAt)
	if deal.Unavailable || deal.Upcoming || age < minAge || age > options.MaxAge || (deal.ExpiresAt != nil && !deal.ExpiresAt.After(now)) || (deal.StartsAt != nil && deal.StartsAt.After(now)) {
		return false
	}
	if len(options.Categories) > 0 {
		found := false
		for _, category := range options.Categories {
			found = found || strings.EqualFold(strings.TrimSpace(category), deal.Category)
		}
		if !found {
			return false
		}
	}
	for _, store := range options.ExcludedStores {
		if matchesMerchant(deal.Merchant, store) {
			return false
		}
	}
	return true
}

func (w *Worker) deliver(ctx context.Context, now time.Time) error {
	if !w.options.Notify {
		return nil
	}
	if w.sender == nil {
		return fmt.Errorf("OzBargain notifications require a sender")
	}
	var pending []alert
	if err := w.store.db.WithContext(ctx).Where("state = ? AND next_attempt <= ?", "queued", now).Order("next_attempt").Order("created_at").Limit(10).Find(&pending).Error; err != nil {
		return err
	}
	var failures []error
	for _, candidate := range pending {
		var deal Deal
		if err := w.store.db.WithContext(ctx).Where("id = ?", candidate.DealID).Find(&deal).Error; err != nil {
			return err
		}
		// A temporary feed outage must not permanently consume the receipt.
		// Wait for fresh counts, but discard deals that have actually aged out.
		if deal.ID != "" && now.Sub(deal.PublishedAt) <= w.options.MaxAge && now.Sub(deal.UpdatedAt) > 2*w.options.Interval {
			if err := w.store.db.WithContext(ctx).Model(&candidate).Update("next_attempt", now.Add(w.options.Interval)).Error; err != nil {
				return err
			}
			continue
		}
		reason, err := qualify(w.store.db.WithContext(ctx), deal, now, w.options)
		if err != nil {
			return err
		}
		if deal.ID == "" || reason == "" {
			if err := w.store.db.WithContext(ctx).Model(&candidate).Update("state", "expired").Error; err != nil {
				return err
			}
			continue
		}
		candidate.Title, candidate.URL, candidate.Reason = deal.Title, deal.URL, reason
		title := []rune(strings.ReplaceAll(candidate.Title, "@", "＠"))
		if len(title) > 900 {
			title = title[:900]
		}
		notification := notifications.AppNotification{Kind: "deal", Source: "ozbargain"}
		details := []rune(string(title) + "\n" + strings.ReplaceAll(candidate.Reason, "@", "＠"))
		if len(details) > 800 {
			details = append(details[:799], '…')
		}
		notification.Title = fmt.Sprintf("%s\n%s", string(details), candidate.URL)
		notification.Url = candidate.URL
		if err := w.sender.Send(ctx, notification); err != nil {
			retry := time.Duration(min(candidate.Attempts+1, 10)) * w.options.Interval
			if updateErr := w.store.db.WithContext(ctx).Model(&candidate).Updates(map[string]interface{}{"attempts": candidate.Attempts + 1, "next_attempt": now.Add(retry)}).Error; updateErr != nil {
				return updateErr
			}
			failures = append(failures, fmt.Errorf("send deal %s: %w", candidate.DealID, err))
			continue
		}
		if err := w.store.db.WithContext(ctx).Model(&candidate).Update("state", "sent").Error; err != nil {
			return err
		}
		if w.onSent != nil {
			notification.Title = candidate.Title
			w.onSent(notification)
		}
	}
	return errors.Join(failures...)
}

func supportedVotes(deal Deal, options Options) bool {
	return deal.Positive >= options.MinVotes && deal.Positive-deal.Negative >= options.MinVotes && float64(deal.Negative) <= float64(deal.Positive)*0.1
}
