package notifications

import (
	"context"
	"strings"
	"testing"

	"dealscanner/internal/config"
)

type capturedDeal struct {
	channelMessage string
	dmMessage      string
}

type capturingBotSender struct {
	deal         capturedDeal
	errorChannel string
	errorMessage string
}

func (s *capturingBotSender) SendDeal(
	_ context.Context,
	_ string,
	channelMessage string,
	dmMessage string,
	_ *string,
	_ string,
	_ string,
) error {
	s.deal = capturedDeal{
		channelMessage: channelMessage,
		dmMessage:      dmMessage,
	}
	return nil
}

func (s *capturingBotSender) SendError(channelID, message string) error {
	s.errorChannel = channelID
	s.errorMessage = message
	return nil
}

func TestDiscordProviderRoleMentionIsOnlyIncludedInChannelMessage(t *testing.T) {
	const roleID = "123456789"
	sender := &capturingBotSender{}
	provider := NewDiscordProvider(&config.Config{
		EbayChannelId: "channel-id",
		EbayRoleId:    roleID,
	}, sender)

	err := provider.Send(context.Background(), AppNotification{
		Kind:   "deal",
		Source: "ebay",
		Title:  "$12.34 — Test deal\nhttps://example.com/deal",
	})
	if err != nil {
		t.Fatalf("Send returned an error: %v", err)
	}

	roleMention := "\n<@&" + roleID + ">"
	if !strings.HasSuffix(sender.deal.channelMessage, roleMention) {
		t.Fatalf("channel message %q does not end with role mention %q", sender.deal.channelMessage, roleMention)
	}
	if sender.deal.dmMessage != "$12.34 — Test deal\nhttps://example.com/deal" {
		t.Fatalf("unexpected DM body: %q", sender.deal.dmMessage)
	}
	if strings.Contains(sender.deal.dmMessage, "<@&") {
		t.Fatalf("DM message %q contains role mention %q", sender.deal.dmMessage, roleMention)
	}
	if strings.TrimSuffix(sender.deal.channelMessage, roleMention) != sender.deal.dmMessage {
		t.Fatalf("channel and DM message bodies differ: channel=%q DM=%q", sender.deal.channelMessage, sender.deal.dmMessage)
	}
}

func TestDiscordProviderErrorMessageDoesNotUseCodeBlocks(t *testing.T) {
	sender := &capturingBotSender{}
	provider := NewDiscordProvider(&config.Config{
		ErrorChannelId: "error-channel-id",
	}, sender)

	err := provider.Send(context.Background(), AppNotification{
		Kind:    "error",
		Source:  "scanner",
		Message: "Unable to fetch listings",
		Stack:   "line one\nline two",
	})
	if err != nil {
		t.Fatalf("Send returned an error: %v", err)
	}
	if sender.errorChannel != "error-channel-id" {
		t.Fatalf("error sent to %q, want %q", sender.errorChannel, "error-channel-id")
	}
	if strings.Contains(sender.errorMessage, "```") {
		t.Fatalf("error message contains a Markdown code block: %q", sender.errorMessage)
	}
	if !strings.Contains(sender.errorMessage, "line one\nline two") {
		t.Fatalf("error message does not include the stack trace: %q", sender.errorMessage)
	}
}

func TestOzBargainRoutingAndMissingChannel(t *testing.T) {
	sender := &capturingBotSender{}
	cfg := &config.Config{OzBargain: config.OzBargainConfig{ChannelID: "oz-channel", RoleID: "oz-role"}}
	provider := NewDiscordProvider(cfg, sender)
	if provider.getChannelId("ozbargain") != "oz-channel" || provider.getRoleId("ozbargain") != "oz-role" {
		t.Fatal("OzBargain IDs were not routed")
	}
	if err := provider.Send(context.Background(), AppNotification{Kind: "deal", Source: "ozbargain", Title: "Trending deal"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(sender.deal.channelMessage, "\n<@&oz-role>") {
		t.Fatal("role mention missing")
	}
	cfg.OzBargain.ChannelID = ""
	if err := provider.Send(context.Background(), AppNotification{Kind: "deal", Source: "ozbargain"}); err == nil {
		t.Fatal("missing channel acknowledged as a successful delivery")
	}
}

func TestSkinMarketRoutingAndMissingChannel(t *testing.T) {
	cfg := &config.Config{SkinMarkets: config.SkinMarketsConfig{ChannelID: "skins", RoleID: "skin-role"}}
	provider := NewDiscordProvider(cfg, &capturingBotSender{})
	for _, source := range []string{"skinport", "csfloat", "dmarket", "skinbaron"} {
		if provider.getChannelId(source) != "skins" || provider.getRoleId(source) != "skin-role" {
			t.Fatalf("missing routing for %s", source)
		}
		if err := provider.Send(context.Background(), AppNotification{Kind: "deal", Source: source, Title: "test"}); err != nil {
			t.Fatal(err)
		}
		cfg.SkinMarkets.ChannelID = ""
		if err := provider.Send(context.Background(), AppNotification{Kind: "deal", Source: source}); err == nil {
			t.Fatal("missing channel silently treated as delivered")
		}
		cfg.SkinMarkets.ChannelID = "skins"
	}
}
