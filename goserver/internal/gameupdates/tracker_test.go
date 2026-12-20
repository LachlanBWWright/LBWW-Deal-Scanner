package gameupdates

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func update(id, title string, at int64, category int) event {
	item := event{ID: id, Title: title, Type: category}
	item.Announcement.ID = id
	item.Announcement.Published = at
	return item
}

func TestTrackerBaselinesAndRetriesWithoutReplayingAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updates.json")
	ctx := context.Background()
	game := games[1]
	var messages []string
	fail := false
	send := func(_ context.Context, message string) error {
		if fail {
			return errors.New("Discord unavailable")
		}
		messages = append(messages, message)
		return nil
	}
	tracker, err := New(path, send)
	if err != nil {
		t.Fatal(err)
	}
	old := update("10", "Old patch", 100, 12)
	newUpdate := update("11", "A named major update", 200, 14)
	community := update("12", "Community event", 300, 11)
	if err := tracker.deliver(ctx, game, []event{old}); err != nil || len(messages) != 0 {
		t.Fatalf("baseline delivery: %v %v", messages, err)
	}
	fail = true
	if err := tracker.deliver(ctx, game, []event{newUpdate, community}); err == nil {
		t.Fatal("delivery failure was lost")
	}
	fail = false
	tracker, err = New(path, send)
	if err != nil {
		t.Fatal(err)
	}
	events := []event{community, newUpdate, old}
	if err := tracker.deliver(ctx, game, events); err != nil {
		t.Fatal(err)
	}
	tracker, err = New(path, send)
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.deliver(ctx, game, events); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], newUpdate.Title) || !strings.Contains(messages[0], "/news/app/730/view/11") {
		t.Fatalf("unexpected alerts: %v", messages)
	}
}
