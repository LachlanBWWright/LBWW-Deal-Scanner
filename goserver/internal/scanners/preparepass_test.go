package scanners

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"dealscanner/internal/notifications"
)

type recordingStatusSetter struct {
	statuses []string
}

func (s *recordingStatusSetter) SetStatus(statusText string) {
	s.statuses = append(s.statuses, statusText)
}

type recordingErrorProvider struct {
	notifs chan notifications.AppNotification
}

func (p *recordingErrorProvider) Name() string    { return "recording" }
func (p *recordingErrorProvider) IsEnabled() bool { return true }
func (p *recordingErrorProvider) Send(_ context.Context, n notifications.AppNotification) error {
	p.notifs <- n
	return nil
}

func waitForNotif(t *testing.T, ch <-chan notifications.AppNotification) notifications.AppNotification {
	t.Helper()
	select {
	case n := <-ch:
		return n
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for error notification")
		return notifications.AppNotification{}
	}
}

func TestPreparePassHonoursSkipSentinel(t *testing.T) {
	status := &recordingStatusSetter{}
	provider := &recordingErrorProvider{notifs: make(chan notifications.AppNotification, 4)}
	r := &Runner{
		statusSetter: status,
		notifService: notifications.NewNotificationService([]notifications.NotificationProvider{provider}),
		betweenPasses: func(context.Context) error {
			return fmt.Errorf("%w: 1873 MiB free on database volume, need 2048 MiB", ErrPassSkipped)
		},
	}

	ok, err := r.preparePass(context.Background())
	if ok || !errors.Is(err, ErrPassSkipped) {
		t.Fatalf("preparePass() = (%t, %v), want (false, ErrPassSkipped)", ok, err)
	}
	if len(status.statuses) != 1 || !strings.HasPrefix(status.statuses[0], "Paused: 1873 MiB free") {
		t.Fatalf("expected paused Discord status, got %v", status.statuses)
	}
	first := waitForNotif(t, provider.notifs)
	if first.Kind != "error" {
		t.Fatalf("expected error notification on first skip, got %+v", first)
	}

	// Second skip within cooldown should not spam duplicate notifications.
	ok, err = r.preparePass(context.Background())
	if ok || !errors.Is(err, ErrPassSkipped) {
		t.Fatalf("second preparePass() = (%t, %v), want (false, ErrPassSkipped)", ok, err)
	}
	select {
	case dup := <-provider.notifs:
		t.Fatalf("expected duplicate skip notification to be throttled, got %+v", dup)
	case <-time.After(50 * time.Millisecond):
	}

	// Recovery clears the skip state so a future skip notifies again.
	r.betweenPasses = func(context.Context) error { return nil }
	if ok, err := r.preparePass(context.Background()); !ok || err != nil {
		t.Fatalf("recovered preparePass() = (%t, %v), want (true, nil)", ok, err)
	}
	r.betweenPasses = func(context.Context) error {
		return fmt.Errorf("%w: disk full again", ErrPassSkipped)
	}
	if ok, _ := r.preparePass(context.Background()); ok {
		t.Fatal("expected skip after recovery")
	}
	second := waitForNotif(t, provider.notifs)
	if second.Kind != "error" {
		t.Fatalf("expected new error notification after recovery, got %+v", second)
	}
}

func TestPreparePassProceedsAfterOrdinaryHookError(t *testing.T) {
	r := &Runner{betweenPasses: func(context.Context) error {
		return errors.New("retention failed")
	}}
	ok, err := r.preparePass(context.Background())
	if !ok || err != nil {
		t.Fatalf("preparePass() = (%t, %v), want (true, nil) for an ordinary maintenance error", ok, err)
	}
}

func TestPreparePassWithoutHookProceeds(t *testing.T) {
	r := &Runner{}
	ok, err := r.preparePass(context.Background())
	if !ok || err != nil {
		t.Fatalf("preparePass() = (%t, %v), want (true, nil) with no hook", ok, err)
	}
}
