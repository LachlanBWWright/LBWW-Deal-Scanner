package discord

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"dealscanner/internal/models"
	"github.com/bwmarrin/discordgo"
	"gorm.io/gorm"
)

func TestCommandAcknowledgesBeforeReadingPermissions(t *testing.T) {
	bot, db := setupAgentApply(t)
	acknowledged := false
	if err := db.AutoMigrate(&models.Globals{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Query().Before("gorm:query").Register("test:check_ack", func(tx *gorm.DB) {
		if !acknowledged {
			t.Error("database read before Discord acknowledgement")
		}
	}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	session := &discordgo.Session{Ratelimiter: discordgo.NewRatelimiter(), Client: &http.Client{Transport: attachmentTransport{respond: func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			acknowledged = true
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
	}}}}
	bot.handleCommand(session, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: "id", AppID: "app", Token: "test", Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: "agentprompt"}}})
	if calls != 2 {
		t.Fatalf("expected acknowledgement and permission failure reply; got %d", calls)
	}
}

func TestAgentBundleRejectsConcurrentExpensiveExports(t *testing.T) {
	bot, db := setupAgentApply(t)
	started := make(chan struct{})
	release := make(chan struct{})
	if err := db.Callback().Query().Before("gorm:query").Register("test:block_first_read", func(tx *gorm.DB) {
		select {
		case <-started:
		default:
			close(started)
			<-release
		}
	}); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = bot.makeAgentBundle(context.Background(), "", 30)
	}()
	<-started
	_, err := bot.makeAgentBundle(context.Background(), "", 30)
	close(release)
	<-finished
	if err == nil || !strings.Contains(err.Error(), "another agent export") {
		t.Fatalf("concurrent export was not rejected: %v", err)
	}
	// Completion must release the export slot, including failures.
	if _, err := bot.makeAgentBundle(context.Background(), "", 30); err != nil {
		t.Fatalf("export slot leaked: %v", err)
	}
}

func TestAgentPromptDeliversAttachmentAfterAcknowledgement(t *testing.T) {
	bot, db := setupAgentApply(t)
	if err := db.AutoMigrate(&models.Globals{}, &models.Listing{}, &models.ListingObservation{}, &models.QueryListingState{}, &models.ScannerDailyCoverage{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.Globals{ID: "1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.SearchQuery{ID: "prompt-query"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.Ebay{QueryId: "prompt-query", Url: "https://www.ebay.com.au/test", MaxPrice: 20}).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	firstMethod, lastMethod, attachmentBody := "", "", ""
	session := &discordgo.Session{Ratelimiter: discordgo.NewRatelimiter(), Client: &http.Client{Transport: attachmentTransport{respond: func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		calls++
		if calls == 1 {
			firstMethod = r.Method
		}
		lastMethod = r.Method
		attachmentBody = string(body)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
	}}}}
	bot.handleCommand(session, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: "prompt", AppID: "app", Token: "test", Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: "agentprompt"}}})
	if calls != 2 {
		t.Fatalf("expected acknowledgement and attachment, got %d requests", calls)
	}
	if firstMethod != http.MethodPost || lastMethod != http.MethodPatch {
		t.Fatal("wrong Discord interaction sequence")
	}
	for _, want := range []string{"agent-prompt.txt", "CURRENT DATA (JSON)", "prompt-query", "dealscanner.query-changes"} {
		if !strings.Contains(attachmentBody, want) {
			t.Fatalf("prompt attachment missing %q", want)
		}
	}
}
