package scanners

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"strings"
	"sync"
	"time"

	"dealscanner/internal/config"
	qry "dealscanner/internal/db/query"
	"dealscanner/internal/notifications"
	"dealscanner/internal/runtime"
)

type StatusSetter interface {
	SetStatus(statusText string)
}

type verboseLogSender interface {
	SendVerboseLog(channelID, message string) error
}

type verboseScanReport struct {
	scanner string
	channel string
	body    string
}

type scanInsightProvider interface {
	ScanInsights() []string
}

const statusUpdateInterval = 20 * time.Second
const minimumScanCycleDuration = 30 * time.Second
const DefaultScanTimeout = 3 * time.Minute
const runtimeStateFlushIntervalCycles = 10
const maxVerboseScanReportRunes = 1800
const passSkipNotifyInterval = 30 * time.Minute

type Runner struct {
	cfg                *config.Config
	dbClient           *qry.Query
	stateManager       *runtime.StateManager
	notifService       *notifications.NotificationService
	statusSetter       StatusSetter
	verboseReports     chan verboseScanReport
	scanners           []Scanner
	scanTimeout        time.Duration
	statusMu           sync.Mutex
	scanMu             sync.Mutex
	activeScans        sync.Map // Keyed by scanner name until Scan actually returns.
	previousScan       *scanStatusResult
	passSkipped        bool
	lastPassSkipNotice time.Time
	betweenPasses      func(context.Context) error
}

type scanTimeoutError struct {
	scanner string
	timeout time.Duration
}

func (e scanTimeoutError) Error() string {
	return fmt.Sprintf("scanner %q exceeded the %s time limit", e.scanner, e.timeout)
}

type scanStatusResult struct {
	name    string
	elapsed time.Duration
	outcome string
}

type Scanner interface {
	Name() string
	Scan(ctx context.Context) ([]notifications.AppNotification, error)
}

func NewRunner(
	cfg *config.Config,
	dbClient *qry.Query,
	stateManager *runtime.StateManager,
	notifService *notifications.NotificationService,
	statusSetter StatusSetter,
) *Runner {
	var verboseLogs verboseLogSender
	if sender, ok := statusSetter.(verboseLogSender); ok {
		verboseLogs = sender
	}
	runner := &Runner{
		cfg:          cfg,
		dbClient:     dbClient,
		stateManager: stateManager,
		notifService: notifService,
		statusSetter: statusSetter,
		scanTimeout:  DefaultScanTimeout,
	}
	if verboseLogs != nil && cfg.VerboseLogChannelId != "" {
		runner.verboseReports = make(chan verboseScanReport, 8)
		go func() {
			for report := range runner.verboseReports {
				if err := verboseLogs.SendVerboseLog(report.channel, report.body); err != nil {
					log.Printf("Discord scan report delivery failed scanner=%q: %v", report.scanner, err)
				}
			}
		}()
	}
	return runner
}

func (r *Runner) RegisterScanner(s Scanner) {
	r.scanners = append(r.scanners, s)
}

// SetBetweenPassesHook is configured before Start. The hook runs while scanMu
// excludes every scheduled and manual scan, including its database work.
func (r *Runner) SetBetweenPassesHook(hook func(context.Context) error) { r.betweenPasses = hook }

// ErrPassSkipped lets a between-passes hook stop the pass that follows it, for
// example when the database volume lacks space and writes would only fail.
var ErrPassSkipped = errors.New("scan pass skipped")

// preparePass runs the hook and reports whether the pass should proceed.
func (r *Runner) preparePass(ctx context.Context) (bool, error) {
	if r.betweenPasses == nil {
		return true, nil
	}
	err := r.betweenPasses(ctx)
	if errors.Is(err, ErrPassSkipped) {
		log.Printf("Scan pass skipped: %v", err)
		r.reportPassSkipped(ctx, err)
		return false, err
	}
	r.clearPassSkipped()
	if err != nil {
		log.Printf("Warning: between-pass maintenance error: %v", err)
	}
	return true, nil
}

func (r *Runner) reportPassSkipped(ctx context.Context, err error) {
	if r.statusSetter != nil {
		r.statusSetter.SetStatus(formatPausedStatus(err))
	}
	now := time.Now()
	r.statusMu.Lock()
	shouldNotify := !r.passSkipped || now.Sub(r.lastPassSkipNotice) >= passSkipNotifyInterval
	r.passSkipped = true
	if shouldNotify {
		r.lastPassSkipNotice = now
	}
	r.statusMu.Unlock()

	if shouldNotify && r.notifService != nil {
		r.notifService.Publish(context.WithoutCancel(ctx), notifications.AppNotification{
			Kind:    "error",
			Source:  "Maintenance",
			Message: fmt.Sprintf("Scan passes paused: %v", err),
			Tags:    []string{"error", "pass-skipped"},
		})
	}
}

func (r *Runner) clearPassSkipped() {
	r.statusMu.Lock()
	wasSkipped := r.passSkipped
	r.passSkipped = false
	r.lastPassSkipNotice = time.Time{}
	r.statusMu.Unlock()
	if wasSkipped {
		log.Println("Scan passes resumed after maintenance pause.")
	}
}

func formatPausedStatus(err error) string {
	reason := strings.TrimSpace(err.Error())
	reason = strings.TrimPrefix(reason, ErrPassSkipped.Error()+":")
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "Paused: maintenance check failed"
	}
	status := "Paused: " + reason
	runes := []rune(status)
	if len(runes) > 120 {
		return string(runes[:117]) + "..."
	}
	return status
}

func (r *Runner) Start(ctx context.Context) {
	if r.cfg.ScheduledMode {
		go r.StartScheduledScan(ctx, time.Duration(r.cfg.ScheduledDurationMs)*time.Millisecond)
	} else {
		go r.StartBackgroundScanLoop(ctx)
	}
}

func (r *Runner) StartBackgroundScanLoop(ctx context.Context) {
	r.stateManager.BeginScanLoop()
	defer r.stateManager.EndScanLoop()

	log.Println("Background scanner loop started.")
	r.runLoop(ctx, nil)
}

func (r *Runner) StartScheduledScan(ctx context.Context, duration time.Duration) {
	r.stateManager.BeginScanLoop()
	defer r.stateManager.EndScanLoop()

	log.Printf("Scheduled scanner started for duration: %v", duration)

	// Record start in db
	dbState, err := r.dbClient.GetScannerRuntimeState(ctx)
	if err == nil {
		now := time.Now().UTC()
		dbState.LastStartedAt = &now
		r.dbClient.UpdateScannerRuntimeState(ctx, dbState)
	}

	start := time.Now()
	r.runLoop(ctx, &duration)
	elapsed := time.Since(start)

	// Record stop in db
	dbState, err = r.dbClient.GetScannerRuntimeState(ctx)
	if err == nil {
		now := time.Now().UTC()
		dbState.LastStoppedAt = &now
		dbState.ScheduledRuns++
		dbState.TotalScheduledRuntimeMs += elapsed.Milliseconds()
		r.dbClient.UpdateScannerRuntimeState(ctx, dbState)
	}
}

func (r *Runner) runLoop(ctx context.Context, maxDuration *time.Duration) {
	loopStart := time.Now()

	dbState, err := r.dbClient.GetScannerRuntimeState(ctx)
	if err != nil {
		log.Printf("Failed to load scanner runtime state: %v", err)
		return
	}

	steamScanCnt := dbState.SteamScanCount
	csTradeScanCnt := dbState.CsTradeScanCount
	cyclesSinceRuntimeStateFlush := 0

	for {
		if maxDuration != nil && time.Since(loopStart) >= *maxDuration {
			break
		}

		select {
		case <-ctx.Done():
			return
		default:
		}

		log.Println("Starting scan pass cycle...")
		cycleStartedAt := time.Now()
		record := r.stateManager.BeginScanRun("loop")

		passErr := r.runScanPass(ctx, steamScanCnt, csTradeScanCnt)

		var errStr *string
		if passErr != nil {
			msg := passErr.Error()
			errStr = &msg
		}
		r.stateManager.FinishScanRun(record, errStr)

		// Increment scan counters
		steamScanCnt++
		steamCounterReset := false
		if steamScanCnt >= 55 {
			steamScanCnt = 0
			steamCounterReset = true
		}
		csTradeScanCnt++
		csTradeCounterReset := false
		if csTradeScanCnt >= 100 {
			csTradeScanCnt = 0
			csTradeCounterReset = true
		}

		cyclesSinceRuntimeStateFlush++
		if cyclesSinceRuntimeStateFlush >= runtimeStateFlushIntervalCycles || steamCounterReset || csTradeCounterReset {
			dbState.SteamScanCount = steamScanCnt
			dbState.CsTradeScanCount = csTradeScanCnt
			r.dbClient.UpdateScannerRuntimeState(ctx, dbState)
			cyclesSinceRuntimeStateFlush = 0
		}

		if !waitForMinimumCycleDuration(ctx, cycleStartedAt, minimumScanCycleDuration) {
			return
		}
	}
}

func waitForMinimumCycleDuration(ctx context.Context, startedAt time.Time, minimum time.Duration) bool {
	remaining := minimum - time.Since(startedAt)
	if remaining <= 0 {
		return true
	}

	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (r *Runner) runScanPass(ctx context.Context, steamScanCnt, csTradeScanCnt int) error {
	// Manual and scheduled/background scans share the same database and browser
	// resources. Serialize passes so an API-triggered scan cannot overlap the
	// background loop and amplify SQLite contention or browser load.
	r.scanMu.Lock()
	defer r.scanMu.Unlock()
	ok, prepErr := r.preparePass(ctx)
	if !ok || ctx.Err() != nil {
		return prepErr
	}

	eligible := make([]Scanner, 0, len(r.scanners))
	for _, sc := range r.scanners {
		if sc.Name() == "Steam Market" && steamScanCnt < 55 {
			continue
		}
		if (sc.Name() == "CS Trade" || sc.Name() == "Loot Farm" || sc.Name() == "Trade It") && csTradeScanCnt < 100 {
			continue
		}
		eligible = append(eligible, sc)
	}
	r.executeScannerLanes(ctx, eligible, false)
	return nil
}

func isBrowserScanner(name string) bool {
	switch name {
	case "Ebay", "Salvos", "Gumtree":
		return true
	default:
		return false
	}
}

// executeScannerLanes runs browser-backed scanners and HTTP-only scanners in
// parallel lanes so slow Chromium scrapes (e.g. eBay) do not stall pure-HTTP
// scanners (e.g. Cash Converters). Maintenance still serializes via scanMu.
func (r *Runner) executeScannerLanes(ctx context.Context, list []Scanner, manual bool) {
	var browserLane, httpLane []Scanner
	for _, sc := range list {
		if isBrowserScanner(sc.Name()) {
			browserLane = append(browserLane, sc)
		} else {
			httpLane = append(httpLane, sc)
		}
	}

	runLane := func(lane []Scanner) {
		for _, sc := range lane {
			if ctx.Err() != nil {
				return
			}
			if manual {
				log.Printf("[Manual] Executing scanner: %s", sc.Name())
			} else {
				log.Printf("Executing scanner: %s", sc.Name())
			}
			notifs, err := r.scanWithTimedStatus(ctx, sc)
			if err != nil {
				if manual {
					log.Printf("[Manual] Scanner %q failed: %v", sc.Name(), err)
				} else {
					log.Printf("Scanner %q encountered an error: %v", sc.Name(), err)
				}
			}
			if len(notifs) > 0 {
				if !manual {
					log.Printf("Scanner %q found %d new deals", sc.Name(), len(notifs))
				}
				r.publish(ctx, notifs)
			}
		}
	}

	if len(browserLane) > 0 && len(httpLane) > 0 {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			runLane(browserLane)
		}()
		go func() {
			defer wg.Done()
			runLane(httpLane)
		}()
		wg.Wait()
		return
	}
	if len(browserLane) > 0 {
		runLane(browserLane)
	}
	if len(httpLane) > 0 {
		runLane(httpLane)
	}
}

func (r *Runner) publish(ctx context.Context, notifs []notifications.AppNotification) {
	// Record in StateManager recent results
	var records []runtime.SearchResultRecord
	nowStr := time.Now().UTC().Format(time.RFC3339)
	for _, n := range notifs {
		var qType, qId *string
		if n.Query != nil {
			qType = &n.Query.Type
			qId = &n.Query.Id
		}

		records = append(records, runtime.SearchResultRecord{
			Source:    n.Source,
			Title:     n.Title,
			Url:       n.Url,
			Price:     n.Price,
			ImageUrl:  n.ImageUrl,
			QueryType: qType,
			QueryId:   qId,
			FoundAt:   nowStr,
		})
	}
	r.stateManager.RecordSearchResults(records)

	// Publish to notification service
	for _, n := range notifs {
		r.notifService.Publish(ctx, n)
	}
}

func (r *Runner) RunManualScanOnce(ctx context.Context) {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()
	record := r.stateManager.BeginScanRun("manual")
	ok, prepErr := r.preparePass(ctx)
	if !ok || ctx.Err() != nil {
		var errStr *string
		if prepErr != nil {
			msg := prepErr.Error()
			errStr = &msg
		}
		r.stateManager.FinishScanRun(record, errStr)
		return
	}

	log.Println("Manual scan run started...")

	r.executeScannerLanes(ctx, r.scanners, true)

	r.stateManager.FinishScanRun(record, nil)
	log.Println("Manual scan run completed.")
}

func (r *Runner) scanWithTimedStatus(
	ctx context.Context,
	sc Scanner,
) ([]notifications.AppNotification, error) {
	startedAt := time.Now()
	previous := r.getPreviousScanResult()

	var stopStatus func()
	if r.statusSetter != nil {
		statusCtx, cancelStatus := context.WithCancel(ctx)
		statusStopped := make(chan struct{})
		r.statusSetter.SetStatus(formatScanningStatus(sc.Name(), 0, false, previous))
		go func() {
			defer close(statusStopped)
			ticker := time.NewTicker(statusUpdateInterval)
			defer ticker.Stop()

			for {
				select {
				case <-statusCtx.Done():
					return
				case <-ticker.C:
					r.statusSetter.SetStatus(
						formatScanningStatus(sc.Name(), time.Since(startedAt), true, previous),
					)
				}
			}
		}()
		stopStatus = func() {
			cancelStatus()
			<-statusStopped
		}
	} else {
		stopStatus = func() {}
	}

	notifs, err := r.runScannerWithTimeout(ctx, sc)
	if r.dbClient != nil {
		if coverageErr := r.dbClient.RecordScannerInvocation(ctx, sc.Name(), startedAt, time.Now().UTC(), err != nil); coverageErr != nil {
			log.Printf("Could not record scanner coverage for %s: %v", sc.Name(), coverageErr)
		}
	}
	stopStatus()
	elapsed := time.Since(startedAt)
	r.setPreviousScanResult(scanStatusResult{
		name:    sc.Name(),
		elapsed: elapsed,
		outcome: getScanOutcome(notifs, err),
	})
	r.sendVerboseScanLog(sc, elapsed, notifs, err)
	return notifs, err
}

func (r *Runner) sendVerboseScanLog(
	scanner Scanner,
	elapsed time.Duration,
	notifs []notifications.AppNotification,
	scanErr error,
) {
	if r.verboseReports == nil {
		return
	}

	var report strings.Builder
	fmt.Fprintf(&report, "**Scan complete: %s**\n", scanner.Name())
	fmt.Fprintf(&report, "Status: %s\n", getScanOutcome(notifs, scanErr))
	fmt.Fprintf(&report, "Duration: %s\n", elapsed.Round(time.Millisecond))
	fmt.Fprintf(&report, "Matches found: %d", len(notifs))
	if scanErr != nil {
		fmt.Fprintf(&report, "\nError: %v", scanErr)
	}
	if provider, ok := scanner.(scanInsightProvider); ok && scanErr == nil {
		insights := provider.ScanInsights()
		if len(insights) > 0 {
			report.WriteString("\n\n**Scanner details**")
			for _, insight := range insights {
				fmt.Fprintf(&report, "\n%s", insight)
			}
		}
	}

	const maxReportMatches = 25
	for index, notification := range notifs[:min(len(notifs), maxReportMatches)] {
		fmt.Fprintf(&report, "\n\n%d. %s", index+1, notification.Title)
		if notification.Price != nil {
			fmt.Fprintf(&report, " — $%.2f", *notification.Price)
		}
		if notification.Url != "" {
			fmt.Fprintf(&report, "\n%s", notification.Url)
		}
	}

	if len(notifs) > maxReportMatches {
		fmt.Fprintf(&report, "\n\n%d more matches omitted from this report.", len(notifs)-maxReportMatches)
	}
	reportBody := truncateVerboseScanReport(report.String())
	select {
	case r.verboseReports <- verboseScanReport{scanner: scanner.Name(), channel: r.cfg.VerboseLogChannelId, body: reportBody}:
	default:
		log.Printf("Discord scan report queue full scanner=%q; report dropped", scanner.Name())
	}
}

func truncateVerboseScanReport(message string) string {
	runes := []rune(message)
	if len(runes) <= maxVerboseScanReportRunes {
		return message
	}
	suffix := []rune("\n… Further matches and details are omitted from this summary.")
	keep := maxVerboseScanReportRunes - len(suffix)
	return string(runes[:keep]) + string(suffix)
}

type scanResult struct {
	notifications []notifications.AppNotification
	err           error
}

func (r *Runner) runScannerWithTimeout(
	ctx context.Context,
	sc Scanner,
) ([]notifications.AppNotification, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := sc.Name()
	if _, running := r.activeScans.LoadOrStore(name, struct{}{}); running {
		return nil, fmt.Errorf("skipped scanner %q because its previous scan is still stopping", name)
	}
	scanCtx, cancelScan := context.WithTimeout(ctx, r.scanTimeout)
	defer cancelScan()

	result := make(chan scanResult, 1)
	go func() {
		started := time.Now()
		notifs, err := sc.Scan(scanCtx)
		r.activeScans.Delete(name)
		if scanCtx.Err() != nil {
			log.Printf("Scanner %q exited after cancellation (elapsed %s)", name, time.Since(started).Round(time.Millisecond))
		}
		result <- scanResult{notifications: notifs, err: err}
	}()

	select {
	case completed := <-result:
		if scanCtx.Err() == nil {
			return completed.notifications, completed.err
		}
	case <-scanCtx.Done():
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	timeoutErr := scanTimeoutError{
		scanner: sc.Name(),
		timeout: r.scanTimeout,
	}
	r.notifService.Publish(context.WithoutCancel(ctx), notifications.AppNotification{
		Kind:    "error",
		Source:  sc.Name(),
		Message: "Warning: " + timeoutErr.Error() + ". Cancellation was requested.",
		Tags:    []string{"warning", "scan-timeout"},
	})
	return nil, timeoutErr
}

func (r *Runner) getPreviousScanResult() *scanStatusResult {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	if r.previousScan == nil {
		return nil
	}
	result := *r.previousScan
	return &result
}

func (r *Runner) setPreviousScanResult(result scanStatusResult) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	r.previousScan = &result
}

func getScanOutcome(notifs []notifications.AppNotification, scanErr error) string {
	if scanErr != nil {
		return "FAILED"
	}
	if len(notifs) > 0 {
		return "NEW ITEM FOUND"
	}
	return "NOT FOUND"
}

func formatScanningStatus(
	name string,
	elapsed time.Duration,
	includeElapsed bool,
	previous *scanStatusResult,
) string {
	current := getStatusText(name)
	if includeElapsed {
		current = formatTimedStatus(name, elapsed)
	}
	if previous == nil {
		return current
	}
	return fmt.Sprintf(
		"%s | %s (%s): %s",
		current,
		previous.name,
		formatElapsed(previous.elapsed),
		previous.outcome,
	)
}

func formatTimedStatus(name string, elapsed time.Duration) string {
	return fmt.Sprintf("%s (%s)", getStatusText(name), formatElapsed(elapsed))
}

func formatElapsed(elapsed time.Duration) string {
	totalSeconds := int(elapsed / time.Second)
	minutes := totalSeconds / 60
	seconds := totalSeconds % 60
	return fmt.Sprintf("%02d:%02d", minutes, seconds)
}

func getStatusText(name string) string {
	switch name {
	case "Steam Market":
		return "Scanning the Steam Community Market"
	case "CS Trade":
		return "Scanning CS.Trade"
	case "Loot Farm":
		return "Scanning loot.farm"
	case "Trade It":
		return "Scanning tradeit.gg"
	default:
		return "Scanning " + name
	}
}

// Helper to sleep with random jitter
func JitterSleep(minMs, maxMs int) {
	_ = JitterSleepContext(context.Background(), minMs, maxMs)
}

func JitterSleepContext(ctx context.Context, minMs, maxMs int) bool {
	delta := maxMs - minMs
	durationMs := minMs
	if delta <= 0 {
		durationMs = minMs
	} else {
		durationMs = minMs + rand.Intn(delta)
	}
	return sleepWithContext(ctx, time.Duration(durationMs)*time.Millisecond)
}
