package scanners

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"dealscanner/internal/config"
	"dealscanner/internal/notifications"
	"dealscanner/internal/runtime"
)

type laneScanner struct{ enter func() }

func (s laneScanner) Name() string { return "Isolation test" }
func (s laneScanner) Scan(context.Context) ([]notifications.AppNotification, error) {
	s.enter()
	return nil, nil
}

func TestMaintenanceCannotOverlapScheduledOrManualScan(t *testing.T) {
	runner := NewRunner(&config.Config{}, nil, runtime.NewStateManager(3000), nil, nil)
	var active atomic.Int32
	var scans atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var first sync.Once
	runner.SetBetweenPassesHook(func(context.Context) error {
		if active.Add(1) != 1 {
			t.Error("maintenance overlapped another pass")
		}
		first.Do(func() { close(entered); <-release })
		active.Add(-1)
		return nil
	})
	runner.RegisterScanner(laneScanner{enter: func() {
		if active.Add(1) != 1 {
			t.Error("scan overlapped maintenance")
		}
		scans.Add(1)
		active.Add(-1)
	}})
	done := make(chan struct{}, 2)
	go func() { runner.runScanPass(context.Background(), 0, 0); done <- struct{}{} }()
	<-entered
	go func() { runner.RunManualScanOnce(context.Background()); done <- struct{}{} }()
	if scans.Load() != 0 {
		t.Error("scanner ran while maintenance was blocked")
	}
	close(release)
	<-done
	<-done
	if scans.Load() != 2 {
		t.Fatalf("expected both scan passes to finish, got %d", scans.Load())
	}
}

type namedLaneScanner struct {
	name  string
	enter func()
}

func (s namedLaneScanner) Name() string { return s.name }
func (s namedLaneScanner) Scan(context.Context) ([]notifications.AppNotification, error) {
	s.enter()
	return nil, nil
}

func TestBrowserAndHTTPScannerLanesRunConcurrently(t *testing.T) {
	runner := NewRunner(&config.Config{}, nil, runtime.NewStateManager(3000), nil, nil)
	browserEntered := make(chan struct{})
	httpEntered := make(chan struct{})

	runner.RegisterScanner(namedLaneScanner{
		name: "Ebay",
		enter: func() {
			close(browserEntered)
			<-httpEntered
		},
	})
	runner.RegisterScanner(namedLaneScanner{
		name: "Cash Converters",
		enter: func() {
			close(httpEntered)
			<-browserEntered
		},
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runner.runScanPass(context.Background(), 0, 0)
	}()

	select {
	case <-done:
	case <-context.Background().Done():
		t.Fatal("unexpected context cancel")
	}
}
