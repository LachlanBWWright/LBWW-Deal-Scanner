package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"dealscanner/internal/api"
	"dealscanner/internal/config"
	"dealscanner/internal/db/query"
	"dealscanner/internal/discord"
	"dealscanner/internal/gameupdates"
	"dealscanner/internal/models"
	"dealscanner/internal/notifications"
	"dealscanner/internal/ozbargain"
	"dealscanner/internal/runtime"
	"dealscanner/internal/scanners"
	"dealscanner/internal/skinmarkets"
)

func main() {
	log.Println("Starting DealScanner Server in Go...")

	// Check Browser availability
	if err := scanners.CheckBrowser(context.Background()); err != nil {
		log.Fatalf("Fatal error: Headless browser not found or failed to initialize: %v. Please make sure Google Chrome or Chromium is installed and in your system PATH.", err)
	}

	// 1. Load Config
	cfg := config.LoadConfig()

	// 2. Open DB
	gormDB, err := models.Open(cfg.DatabaseUrl, cfg.TursoAuthToken)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	sqlDB, err := gormDB.DB()
	if err == nil && sqlDB != nil {
		defer sqlDB.Close()
	}
	log.Println("Database connection established.")

	// Initialize GORM Gen query client
	queryClient := query.Use(gormDB)
	query.SetDefault(gormDB)

	// Seed default database globals from env variables if empty
	if err := queryClient.SeedGlobals(context.Background(), cfg); err != nil {
		log.Printf("Failed to seed default database globals: %v", err)
	}

	// Each lane has reserved readers. All mutations still share one writer.
	interactiveQuery := queryClient
	var evidence *query.EvidenceSnapshot
	if strings.HasPrefix(cfg.DatabaseUrl, "file:") {
		lanes, err := models.IsolateLocalDatabase(gormDB, cfg.DatabaseUrl)
		if err != nil {
			log.Fatalf("Failed to isolate database traffic: %v", err)
		}
		defer lanes.Close()
		queryClient = query.Use(lanes.Scanner)
		interactiveQuery = query.Use(lanes.Interactive)
		query.SetDefault(lanes.Scanner)
		path, err := models.LocalSQLitePath(cfg.DatabaseUrl)
		if err != nil {
			log.Fatalf("Failed to locate database: %v", err)
		}
		evidence, err = query.NewEvidenceSnapshot(path)
		if err != nil {
			log.Fatalf("Failed to initialize evidence reporting: %v", err)
		}
		defer evidence.Close()
	}

	// 3. Initialize StateManager
	stateManager := runtime.NewStateManager(cfg.ApiPort)

	// 4. Initialize Discord Bot
	bot := discord.NewBot(cfg, interactiveQuery, stateManager)
	if evidence != nil {
		bot.SetEvidenceSnapshot(evidence)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := bot.Start(ctx); err != nil {
		log.Printf("Failed to start Discord Bot: %v", err)
	}
	defer bot.Close()
	stopGameUpdates := startGameUpdates(ctx, cfg, bot)
	defer stopGameUpdates()
	if cfg.ErrorChannelId != "" {
		if err := bot.SendError(cfg.ErrorChannelId, discord.BuildStartupMessage(cfg)); err != nil {
			log.Printf("Failed to send Discord startup message: %v", err)
		}
		log.SetOutput(io.MultiWriter(os.Stderr, discord.NewErrorLogWriter(cfg.ErrorChannelId, bot)))
	}

	// 5. Initialize Notification Providers & Service
	discordProvider := notifications.NewDiscordProvider(cfg, bot)
	notifService := notifications.NewNotificationService([]notifications.NotificationProvider{
		discordProvider,
	})

	// The RSS worker owns a separate database and lifecycle; it cannot acquire
	// catalogue/query database connections or hold up a catalogue pass.
	stopOzBargain := startOzBargain(ctx, cfg, discordProvider, stateManager)
	defer stopOzBargain()
	stopSkinMarkets := startSkinMarkets(ctx, cfg, discordProvider, stateManager)
	defer stopSkinMarkets()

	// 6. Initialize Scanner Runner and Site Scanners
	runner := scanners.NewRunner(cfg, queryClient, stateManager, notifService, bot)
	runner.RegisterScanner(scanners.NewEbayScanner(queryClient))
	runner.RegisterScanner(scanners.NewSteamMarketScanner(queryClient))
	runner.RegisterScanner(scanners.NewSalvosScanner(queryClient))
	runner.RegisterScanner(scanners.NewGumtreeScanner(queryClient))
	runner.RegisterScanner(scanners.NewCashConvertersScanner(queryClient))
	runner.RegisterScanner(scanners.NewCsTradeScanner(queryClient))
	runner.RegisterScanner(scanners.NewLootFarmScanner(queryClient))
	runner.RegisterScanner(scanners.NewTradeItScanner(queryClient))
	runner.RegisterScanner(scanners.NewCsMarketScanner(queryClient))

	// Reporting and cleanup run only between scan passes, never alongside them.
	// Retention, VACUUM and the free-space floor run here; a pass is skipped
	// when the database volume is still too full to write safely.
	databasePath, _ := models.LocalSQLitePath(cfg.DatabaseUrl)
	maintenance := newPassMaintenance(queryClient, databasePath, cfg.DiskMinFreeMB, query.RetentionPolicy{
		ObservationRetention: time.Duration(cfg.RetentionObservationDays) * 24 * time.Hour,
		ListingRetention:     time.Duration(cfg.RetentionListingDays) * 24 * time.Hour,
		TtlRetention:         time.Duration(cfg.RetentionTtlDays) * 24 * time.Hour,
	}, cfg.RetentionPruneHours, cfg.RetentionEnabled)
	runner.SetBetweenPassesHook(func(passCtx context.Context) error {
		maintenanceErr := maintenance.BetweenPasses(passCtx)
		if evidence != nil {
			maintenanceErr = errors.Join(maintenanceErr, evidence.RefreshIfDue(passCtx, 15*time.Minute))
		}
		return maintenanceErr
	})

	// 7. Start Scanners background process
	runner.Start(ctx)

	// 8. Start HTTP API Server
	apiServer := api.NewServer(cfg, interactiveQuery, stateManager, runner, notifService)
	addr := cfg.ApiHost + ":" + strconv.Itoa(cfg.ApiPort)
	srv := &http.Server{
		Addr:    addr,
		Handler: apiServer,
	}

	go func() {
		log.Printf("HTTP Server listening on http://%s", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP Server failed: %v", err)
		}
	}()

	// 9. Graceful Shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down gracefully...")
	cancel() // cancel scanner background tasks

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP Server shutdown error: %v", err)
	}

	log.Println("Server stopped.")
}

func startOzBargain(ctx context.Context, cfg *config.Config, provider *notifications.DiscordProvider, state *runtime.StateManager) func() {
	if !cfg.OzBargain.Enabled {
		return func() {}
	}
	settings := cfg.OzBargain
	options := ozbargain.DefaultOptions()
	options.Interval = time.Duration(settings.IntervalSeconds) * time.Second
	options.Pages = settings.FeedPages
	options.Percentile = settings.Percentile
	options.MinSamples = settings.MinSamples
	options.MaxAge = time.Duration(settings.MaxAgeMinutes) * time.Minute
	options.History = time.Duration(settings.HistoryDays) * 24 * time.Hour
	options.Categories = settings.Categories
	if len(settings.Categories) > 0 {
		options.Rules = []ozbargain.Rule{{Name: "Selected category momentum", Trigger: "momentum", Categories: settings.Categories, Percentile: settings.Percentile, MinAgeMinutes: 1, MaxAgeMinutes: 120}}
	}
	options.ExcludedStores = settings.ExcludedStores
	for index := range options.Rules {
		if options.Rules[index].MaxAgeMinutes > settings.MaxAgeMinutes {
			options.Rules[index].MaxAgeMinutes = settings.MaxAgeMinutes
		}
	}
	if len(settings.Categories) == 0 {
		options.Rules[0].Percentile = settings.Percentile
	}
	if settings.RulesFile != "" {
		rules, err := ozbargain.LoadRules(settings.RulesFile)
		if err != nil {
			log.Printf("OzBargain disabled: %v", err)
			return func() {}
		}
		options.Rules = rules
	}
	options.Notify = settings.Notify && settings.ChannelID != "" && provider.IsEnabled()
	if settings.Notify && !options.Notify {
		log.Printf("OzBargain delivery paused: configure OZBARGAIN_CHANNEL_ID and the existing Discord bot credentials; observation collection remains enabled")
	}
	if err := options.Validate(); err != nil {
		log.Printf("OzBargain disabled: %v", err)
		return func() {}
	}
	path := settings.DatabasePath
	if path == "" {
		path = filepath.Join("data", "ozbargain.db")
		if source, err := models.LocalSQLitePath(cfg.DatabaseUrl); err == nil {
			path = filepath.Join(filepath.Dir(source), "ozbargain.db")
		}
	}
	if source, err := models.LocalSQLitePath(cfg.DatabaseUrl); err == nil {
		sameFile := false
		if sourceInfo, sourceErr := os.Stat(source); sourceErr == nil {
			if destInfo, destErr := os.Stat(path); destErr == nil {
				sameFile = os.SameFile(sourceInfo, destInfo)
			}
		}
		if absolute, pathErr := filepath.Abs(path); sameFile || (pathErr == nil && absolute == source) {
			log.Printf("OzBargain disabled: its database must be separate from DATABASE_URL")
			return func() {}
		}
	}
	store, err := ozbargain.OpenStore(path)
	if err != nil {
		log.Printf("OzBargain store: %v", err)
		return func() {}
	}
	worker, err := ozbargain.NewWorker(store, options, provider, func(notification notifications.AppNotification) {
		state.RecordSearchResults([]runtime.SearchResultRecord{{Source: "ozbargain", Title: notification.Title, Url: notification.Url, FoundAt: time.Now().UTC().Format(time.RFC3339)}})
	})
	if err != nil {
		store.Close()
		log.Printf("OzBargain worker: %v", err)
		return func() {}
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); worker.Run(workerCtx) }()
	log.Printf("OzBargain RSS collection enabled (Discord delivery: %t)", options.Notify)
	return func() {
		cancel()
		<-done
		if err := store.Close(); err != nil {
			log.Printf("Close OzBargain store: %v", err)
		}
	}
}

// Market feeds own their workers and SQLite file, independently of catalogue scans.
func startSkinMarkets(ctx context.Context, cfg *config.Config, provider *notifications.DiscordProvider, state *runtime.StateManager) func() {
	settings := cfg.SkinMarkets
	if len(settings.Enabled) == 0 {
		return func() {}
	}
	rules, err := skinmarkets.LoadRules(settings.RulesFile)
	if err != nil {
		log.Printf("Skin markets disabled: %v", err)
		return func() {}
	}
	client := skinmarkets.NewClient(skinmarkets.Credentials{CSFloatKey: settings.CSFloatKey, DMarketPublicKey: settings.DMarketPublicKey, DMarketPrivateKey: settings.DMarketPrivateKey, SkinBaronKey: settings.SkinBaronKey})
	enabled := []skinmarkets.Market{}
	available := map[skinmarkets.Market]bool{}
	requested := map[skinmarkets.Market]bool{}
	for _, name := range settings.Enabled {
		market := skinmarkets.Market(name)
		known := false
		for _, valid := range skinmarkets.Markets() {
			if market == valid {
				known = true
			}
		}
		if !known || requested[market] {
			log.Printf("Skin markets disabled: unsupported or duplicate market %s", name)
			return func() {}
		}
		requested[market] = true
		if err := client.Ready(market); err != nil {
			log.Printf("Skin market %s inactive: %v", market, err)
			continue
		}
		available[market] = true
		enabled = append(enabled, market)
	}
	if len(enabled) == 0 {
		return func() {}
	}
	activeRules := []skinmarkets.Rule{}
	for _, r := range rules {
		activeMarkets := []skinmarkets.Market{}
		for _, m := range r.Markets {
			if available[m] {
				activeMarkets = append(activeMarkets, m)
			}
		}
		if len(activeMarkets) > 0 {
			r.Markets = activeMarkets
			activeRules = append(activeRules, r)
		}
	}
	if len(activeRules) == 0 {
		log.Printf("Skin markets disabled: no rules for configured markets")
		return func() {}
	}
	path := settings.DatabasePath
	if path == "" {
		path = filepath.Join("data", "skinmarkets.db")
		if source, err := models.LocalSQLitePath(cfg.DatabaseUrl); err == nil {
			path = filepath.Join(filepath.Dir(source), "skinmarkets.db")
		}
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		log.Printf("Skin markets: invalid database path")
		return func() {}
	}
	// Reject identical paths and hardlinks to either existing scanner database.
	protected := []string{cfg.OzBargain.DatabasePath, filepath.Join("data", "ozbargain.db")}
	if source, err := models.LocalSQLitePath(cfg.DatabaseUrl); err == nil {
		protected = append(protected, source, filepath.Join(filepath.Dir(source), "ozbargain.db"))
	}
	for _, other := range protected {
		if other == "" {
			continue
		}
		otherAbsolute, err := filepath.Abs(other)
		if err != nil {
			continue
		}
		same := absolute == otherAbsolute
		if a, err := os.Stat(absolute); err == nil {
			if b, err := os.Stat(otherAbsolute); err == nil {
				same = same || os.SameFile(a, b)
			}
		}
		if same {
			log.Printf("Skin markets disabled: database must be separate from catalogue and OzBargain")
			return func() {}
		}
	}
	store, err := skinmarkets.OpenStore(absolute)
	if err != nil {
		log.Printf("Skin market store: %v", err)
		return func() {}
	}
	notify := settings.Notify && settings.ChannelID != "" && provider.IsEnabled()
	if settings.Notify && !notify {
		log.Printf("Skin market delivery paused: configure the channel and Discord credentials")
	}
	worker, err := skinmarkets.NewWorker(store, client, skinmarkets.Options{Enabled: enabled, Rules: activeRules, Notify: notify, Interval: time.Duration(settings.PollSeconds) * time.Second}, provider, func(n notifications.AppNotification) {
		state.RecordSearchResults([]runtime.SearchResultRecord{{Source: n.Source, Title: n.Title, Url: n.Url, FoundAt: time.Now().UTC().Format(time.RFC3339)}})
	})
	if err != nil {
		store.Close()
		log.Printf("Skin markets disabled: %v", err)
		return func() {}
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); worker.Run(workerCtx) }()
	log.Printf("Skin market watches enabled: %v (Discord delivery: %t)", enabled, notify)
	return func() {
		cancel()
		<-done
		if err := store.Close(); err != nil {
			log.Printf("Close skin market store: %v", err)
		}
	}
}

func startGameUpdates(ctx context.Context, cfg *config.Config, bot *discord.Bot) func() {
	channelID := strings.TrimSpace(os.Getenv("GAME_UPDATES_CHANNEL_ID"))
	enabled, _ := strconv.ParseBool(os.Getenv("GAME_UPDATES_ENABLED"))
	if !enabled && channelID == "" {
		return func() {}
	}
	statePath := filepath.Join("data", "game-updates.json")
	if source, err := models.LocalSQLitePath(cfg.DatabaseUrl); err == nil {
		statePath = filepath.Join(filepath.Dir(source), "game-updates.json")
	}
	prepare, send := bot.GameUpdateSender(channelID)
	tracker, err := gameupdates.New(statePath, send)
	if err != nil {
		log.Printf("Game update tracker disabled: %v", err)
		return func() {}
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := prepare(workerCtx); err != nil && workerCtx.Err() == nil {
			log.Printf("Game update tracker channel setup: %v", err)
		}
		tracker.Run(workerCtx)
	}()
	log.Print("Game update tracker enabled for Team Fortress 2 and Counter-Strike 2")
	return func() { cancel(); <-done }
}
