package discord

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"dealscanner/internal/db/query"
	"github.com/bwmarrin/discordgo"
	"gorm.io/gorm"
)

func TestCashSearchUsesCallerCancellationAndDeliversError(t *testing.T) {
	bot, db := setupAgentApply(t)
	if err := db.Callback().Query().Before("gorm:query").Register("test:search_deadline", func(tx *gorm.DB) {
		if _, deadline := tx.Statement.Context.Deadline(); deadline {
			t.Error("cash search added an artificial read deadline")
		}

		tx.AddError(context.DeadlineExceeded)
	}); err != nil {
		t.Fatal(err)
	}
	body := ""
	session := &discordgo.Session{Ratelimiter: discordgo.NewRatelimiter(), Client: &http.Client{Transport: attachmentTransport{respond: func(r *http.Request) (*http.Response, error) {
		if r.Context().Err() != nil {
			t.Error("error reply inherited cancelled read context")
		}
		bytes, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		body = string(bytes)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
	}}}}
	bot.sendPaginatedCashSearch(context.Background(), session, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{AppID: "app", ID: "search", Token: "test"}}, query.CashConvertersCatalogSearchInput{}, 1)
	if !strings.Contains(body, "exceeded its time limit") {
		t.Fatalf("missing timeout response: %s", body)
	}
}
