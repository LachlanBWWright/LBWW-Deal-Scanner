package scanners

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBrowserScrapeRejectsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := GetPageHTMLWithBrowser(ctx, "https://example.invalid", time.Millisecond)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation before browser startup, got %v", err)
	}
}

func TestBrowserScrapeTimesOutWaitingForSharedSlot(t *testing.T) {
	browserScrapeSlot <- struct{}{}
	defer func() { <-browserScrapeSlot }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := GetPageHTMLWithBrowser(ctx, "https://example.invalid", time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline while waiting for Chromium, got %v", err)
	}
}

func TestBrowserStartupErrorReportsSnapFailureWithoutLaunchDump(t *testing.T) {
	cause := errors.New("playwright: target closed\nBrowser logs:\n<launching> chromium --long-command\n[err] cannot track application process")
	err := browserStartupError{stage: "failed to launch Chromium", cause: cause}
	want := "failed to launch Chromium: Ubuntu's Chromium snap could not track the browser process"
	if err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("unexpected browser error: %v", err)
	}
}
