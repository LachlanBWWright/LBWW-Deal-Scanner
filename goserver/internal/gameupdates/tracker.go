package gameupdates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	pollInterval  = 20 * time.Second
	maxRetryDelay = 5 * time.Minute
	maxFeedBytes  = 4 * 1024 * 1024
)

type game struct {
	id   int
	name string
}

var games = []game{{440, "Team Fortress 2"}, {730, "Counter-Strike 2"}}

type event struct {
	ID           string `json:"gid"`
	Title        string `json:"event_name"`
	Type         int    `json:"event_type"`
	Announcement struct {
		ID        string `json:"gid"`
		Published int64  `json:"posttime"`
	} `json:"announcement_body"`
}

type cursor struct {
	Published int64    `json:"published"`
	IDs       []string `json:"ids"`
}

type Tracker struct {
	path   string
	client *http.Client
	send   func(context.Context, string) error
	seen   map[int]cursor
}

func New(path string, send func(context.Context, string) error) (*Tracker, error) {
	t := &Tracker{path: path, client: &http.Client{Timeout: 12 * time.Second}, send: send, seen: make(map[int]cursor)}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var seen map[int]cursor
	if err := json.NewDecoder(io.LimitReader(file, 64*1024)).Decode(&seen); err != nil {
		return nil, fmt.Errorf("read game update state: %w", err)
	}
	if seen != nil {
		t.seen = seen
	}
	return t, nil
}

func (t *Tracker) Run(ctx context.Context) {
	type schedule struct {
		next  time.Time
		delay time.Duration
	}
	schedules := make(map[int]schedule, len(games))
	for ctx.Err() == nil {
		var nextPoll time.Time
		for _, g := range games {
			current := schedules[g.id]
			if !time.Now().Before(current.next) {
				if err := t.poll(ctx, g); err != nil {
					if ctx.Err() != nil {
						return
					}
					current.delay = min(max(pollInterval, 2*current.delay), maxRetryDelay)
					log.Printf("Game update tracker for %s: %v (retry in %s)", g.name, err, current.delay)
				} else {
					current.delay = 0
				}
				current.next = time.Now().Add(max(pollInterval, current.delay))
				schedules[g.id] = current
			}
			if nextPoll.IsZero() || current.next.Before(nextPoll) {
				nextPoll = current.next
			}
		}
		timer := time.NewTimer(time.Until(nextPoll))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (t *Tracker) poll(ctx context.Context, g game) error {
	endpoint := fmt.Sprintf("https://store.steampowered.com/events/ajaxgetpartnereventspageable/?appid=%d&offset=0&count=10&l=english", g.id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	res, err := t.client.Do(req)
	if err != nil {
		return err
	}
	if res == nil {
		return errors.New("Steam returned an empty HTTP response")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Steam returned HTTP %d", res.StatusCode)
	}
	var feed struct {
		Success int     `json:"success"`
		Events  []event `json:"events"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxFeedBytes)).Decode(&feed); err != nil {
		return fmt.Errorf("decode Steam events: %w", err)
	}
	if feed.Success != 1 {
		return errors.New("Steam did not return a successful event response")
	}
	return t.deliver(ctx, g, feed.Events)
}

func (t *Tracker) deliver(ctx context.Context, g game, events []event) error {
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].Announcement.Published < events[j].Announcement.Published
	})
	current, initialized := t.seen[g.id]
	for _, item := range events {
		// Steam categories 12, 13 and 14 are patch notes, regular updates
		// and major updates. Community events use other categories.
		if item.Type < 12 || item.Type > 14 || item.ID == "" || item.Announcement.ID == "" || item.Announcement.Published <= 0 {
			continue
		}
		at := item.Announcement.Published
		if at < current.Published || at == current.Published && contains(current.IDs, item.ID) {
			continue
		}
		if initialized {
			title := strings.Join(strings.Fields(item.Title), " ")
			if title == "" {
				title = "Patch notes"
			}
			link := fmt.Sprintf("https://store.steampowered.com/news/app/%d/view/%s", g.id, item.Announcement.ID)
			message := fmt.Sprintf("**%s update**\n%s\n<%s>", g.name, title, link)
			if err := t.send(ctx, message); err != nil {
				return fmt.Errorf("send Discord alert: %w", err)
			}
		}
		if at > current.Published {
			current = cursor{Published: at}
		}
		current.IDs = append(current.IDs, item.ID)
		if initialized {
			if err := t.save(g.id, current); err != nil {
				return err
			}
		}
	}
	if !initialized && current.Published > 0 {
		return t.save(g.id, current)
	}
	return nil
}

func contains(ids []string, id string) bool {
	for _, existing := range ids {
		if existing == id {
			return true
		}
	}
	return false
}

func (t *Tracker) save(appID int, next cursor) error {
	// Keep in-memory delivery progress even if a disk write fails, so a
	// subsequent poll in this process cannot post a duplicate.
	t.seen[appID] = next
	data, err := json.Marshal(t.seen)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(t.path), ".game-updates-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), t.path)
}
