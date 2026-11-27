package discord

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dealscanner/internal/db/query"
	"dealscanner/internal/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupAgentApply(t *testing.T) (*Bot, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "agent.db")+"?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=on"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := db.AutoMigrate(&models.SearchQuery{}, &models.Ebay{}, &models.Gumtree{}, &models.Salvos{}, &models.CsMarket{}, &models.SteamMarket{}, &models.CsTradeBot{}, &models.CashConverters{}, &models.CashConvertersFilter{}, &models.AppliedQueryBatch{}); err != nil {
		t.Fatal(err)
	}
	return &Bot{dbClient: query.Use(db), agentPending: make(map[string]pendingAgentImport)}, db
}

func agentCreate(url string) agentChange {
	price := 25.0
	return agentChange{Operation: "create", Query: agentQueryInput{Type: "ebay", Url: &url, MaxPrice: &price, DmOnly: true}}
}

func addAgentPreview(bot *Bot, token string, changes ...agentChange) {
	bot.agentPending[token] = pendingAgentImport{UserID: "owner", Changes: agentChanges{Format: "dealscanner.query-changes", Version: 1, Changes: changes}, Expires: time.Now().Add(time.Minute)}
}

func TestAgentBatchRollsBackAndRetainsTokenForRetry(t *testing.T) {
	bot, db := setupAgentApply(t)
	ctx := context.Background()
	addAgentPreview(bot, "batch", agentCreate("https://www.ebay.com.au/first"), agentCreate("https://www.ebay.com.au/second"))
	if err := db.Exec(`CREATE TRIGGER reject_second BEFORE INSERT ON "Ebay" WHEN NEW.url = 'https://www.ebay.com.au/second' BEGIN SELECT RAISE(ABORT, 'injected failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := bot.applyAgentToken(ctx, "owner", "batch"); err == nil {
		t.Fatal("expected second write failure")
	}
	var count int64
	for _, model := range []interface{}{&models.SearchQuery{}, &models.Ebay{}, &models.AppliedQueryBatch{}} {
		if err := db.Model(model).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("partial writes remain: %d", count)
		}
	}
	if _, ok := bot.agentPending["batch"]; !ok {
		t.Fatal("failed batch consumed preview")
	}
	if err := db.Exec("DROP TRIGGER reject_second").Error; err != nil {
		t.Fatal(err)
	}
	if count, err := bot.applyAgentToken(ctx, "owner", "batch"); err != nil || count != 2 {
		t.Fatalf("retry: count=%d err=%v", count, err)
	}
	// Simulate restart/lost reply: no in-memory preview remains, but receipt does.
	restarted := &Bot{dbClient: query.Use(db)}
	if count, err := restarted.applyAgentToken(ctx, "owner", "batch"); err != nil || count != 2 {
		t.Fatalf("receipt retry: count=%d err=%v", count, err)
	}
	if err := db.Model(&models.Ebay{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("retry duplicated creates: %d", count)
	}
	if _, err := restarted.applyAgentToken(ctx, "other-user", "batch"); err == nil {
		t.Fatal("receipt exposed to another user")
	}
}

func TestAgentTokenOwnershipAndExpiry(t *testing.T) {
	bot, _ := setupAgentApply(t)
	addAgentPreview(bot, "batch", agentCreate("https://www.ebay.com.au/first"))
	if _, err := bot.applyAgentToken(context.Background(), "other-user", "batch"); err == nil {
		t.Fatal("wrong user accepted")
	}
	preview := bot.agentPending["batch"]
	preview.Expires = time.Now().Add(-time.Minute)
	bot.agentPending["batch"] = preview
	if _, err := bot.applyAgentToken(context.Background(), "owner", "batch"); err == nil {
		t.Fatal("expired preview accepted")
	}
}

func TestConcurrentAgentApprovalsRejectStaleRevision(t *testing.T) {
	first, db := setupAgentApply(t)
	ctx := context.Background()
	seed := agentCreate("https://www.ebay.com.au/first")
	item, err := first.dbClient.CreateEbayQuery(ctx, true, &models.Ebay{Url: agentString(seed.Query.Url), MaxPrice: 25})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := queryRevision(item)
	if err != nil {
		t.Fatal(err)
	}
	second := &Bot{dbClient: query.Use(db), agentPending: make(map[string]pendingAgentImport)}
	for n, bot := range []*Bot{first, second} {
		price := float64(30 + n)
		changed := agentInputFromItem(item)
		changed.MaxPrice = &price
		addAgentPreview(bot, "batch", agentChange{Operation: "update", QueryID: item.QueryId, Revision: revision, Query: changed})
	}
	// Separate bots and tokens have independent mutexes and receipts: the
	// database must serialize their revision checks and writes.
	preview := second.agentPending["batch"]
	delete(second.agentPending, "batch")
	second.agentPending["other-batch"] = preview
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() { <-start; _, err := first.applyAgentToken(ctx, "owner", "batch"); results <- err }()
	go func() { <-start; _, err := second.applyAgentToken(ctx, "owner", "other-batch"); results <- err }()
	close(start)
	successes := 0
	conflicts := 0
	for range 2 {
		err := <-results
		if err == nil {
			successes++
		} else if strings.Contains(err.Error(), "query changed") {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
}

func TestAgentRejectsManualChangeDespiteWarmCache(t *testing.T) {
	bot, db := setupAgentApply(t)
	ctx := context.Background()
	item, err := bot.dbClient.CreateEbayQuery(ctx, true, &models.Ebay{Url: "https://www.ebay.com.au/first", MaxPrice: 25})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := queryRevision(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bot.dbClient.ListSavedQueries(ctx, ""); err != nil {
		t.Fatal(err)
	}
	addAgentPreview(bot, "batch", agentChange{Operation: "update", QueryID: item.QueryId, Revision: revision, Query: agentInputFromItem(item)})
	if err := db.Model(&models.Ebay{}).Where("url = ?", item.Id).Update("maxPrice", 99).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := bot.applyAgentToken(ctx, "owner", "batch"); err == nil || !strings.Contains(err.Error(), "query changed") {
		t.Fatalf("expected stale revision: %v", err)
	}
}

func TestAgentAuditAndGuardedUndoOfCreate(t *testing.T) {
	bot, db := setupAgentApply(t)
	ctx := context.Background()
	addAgentPreview(bot, "create", agentCreate("https://www.ebay.com.au/created"))
	if _, err := bot.applyAgentToken(ctx, "owner", "create"); err != nil {
		t.Fatal(err)
	}
	receipt, found, err := bot.dbClient.FindAppliedQueryBatch(ctx, "create", "owner")
	if err != nil || !found || receipt.AuditJSON == "" {
		t.Fatalf("missing audit: %v", err)
	}
	var audit agentAudit
	if err := decodeAgentObject([]byte(receipt.AuditJSON), &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.Entries) != 1 || audit.Entries[0].Before != nil || audit.Entries[0].After == nil {
		t.Fatalf("invalid create audit: %+v", audit)
	}
	changes, old, err := bot.prepareAgentUndo(ctx, receipt)
	if err != nil {
		t.Fatal(err)
	}
	content, _, _, err := bot.prepareAgentPreview("owner", changes, old, receipt.Token)
	if err != nil || !strings.Contains(content, "removes") {
		t.Fatalf("undo warning: %s %v", content, err)
	}
	var token string
	for key, pending := range bot.agentPending {
		if pending.UndoOf == receipt.Token {
			token = key
		}
	}
	if token == "" {
		t.Fatal("undo preview not stored")
	}
	if _, err := bot.applyAgentToken(ctx, "owner", token); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&models.Ebay{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("created query remains after undo: %d", count)
	}
	original, _, err := bot.dbClient.FindAppliedQueryBatch(ctx, "create", "owner")
	if err != nil || original.RevertedBy != token {
		t.Fatalf("original receipt not marked: %+v %v", original, err)
	}
	if _, _, err := bot.prepareAgentUndo(ctx, original); err == nil {
		t.Fatal("double undo allowed")
	}
	if _, err := bot.applyAgentToken(ctx, "owner", token); err != nil {
		t.Fatalf("undo receipt retry failed: %v", err)
	}
}

func TestAgentUndoRefusesChangesAfterPreview(t *testing.T) {
	bot, db := setupAgentApply(t)
	ctx := context.Background()
	item, err := bot.dbClient.CreateEbayQuery(ctx, true, &models.Ebay{Url: "https://www.ebay.com.au/existing", MaxPrice: 20})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := queryRevision(item)
	if err != nil {
		t.Fatal(err)
	}
	changed := agentInputFromItem(item)
	price := 30.0
	changed.MaxPrice = &price
	changed.DmOnly = false
	addAgentPreview(bot, "update", agentChange{Operation: "update", QueryID: item.QueryId, Revision: revision, Query: changed, Rationale: "reviewed comparable prices"})
	if _, err := bot.applyAgentToken(ctx, "owner", "update"); err != nil {
		t.Fatal(err)
	}
	receipt, _, err := bot.dbClient.FindAppliedQueryBatch(ctx, "update", "owner")
	if err != nil {
		t.Fatal(err)
	}
	changes, _, err := bot.prepareAgentUndo(ctx, receipt)
	if err != nil {
		t.Fatal(err)
	}
	addAgentPreview(bot, "undo", changes.Changes...)
	pending := bot.agentPending["undo"]
	pending.UndoOf = "update"
	bot.agentPending["undo"] = pending
	if err := db.Model(&models.Ebay{}).Where("url = ?", item.Id).Update("maxPrice", 40).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := bot.applyAgentToken(ctx, "owner", "undo"); err == nil {
		t.Fatal("undo overwrote later manual change")
	}
	if err := db.Model(&models.Ebay{}).Where("url = ?", item.Id).Update("maxPrice", 30).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := bot.applyAgentToken(ctx, "owner", "undo"); err != nil {
		t.Fatal(err)
	}
	items, err := bot.dbClient.ListSavedQueriesFresh(ctx, "ebay")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].MaxPrice == nil || *items[0].MaxPrice != 20 || !items[0].DmOnly {
		t.Fatalf("undo failed to restore fields: %+v", items)
	}
}
