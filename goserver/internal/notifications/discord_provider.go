package notifications

import (
	"context"
	"fmt"

	"dealscanner/internal/config"
)

type BotSender interface {
	SendDeal(ctx context.Context, channelId, channelMessage, dmMessage string, imageUrl *string, queryType, queryId string) error
	SendError(channelId, message string) error
}

type DiscordProvider struct {
	cfg    *config.Config
	sender BotSender
}

func NewDiscordProvider(cfg *config.Config, sender BotSender) *DiscordProvider {
	return &DiscordProvider{
		cfg:    cfg,
		sender: sender,
	}
}

func (d *DiscordProvider) Name() string {
	return "discord"
}

func (d *DiscordProvider) IsEnabled() bool {
	return d.cfg.DiscordToken != "" && d.cfg.BotClientId != "" && d.cfg.DiscordGuildId != ""
}

func (d *DiscordProvider) Send(ctx context.Context, notification AppNotification) error {
	if notification.Kind == "error" {
		if d.cfg.ErrorChannelId == "" {
			return nil
		}
		msg := fmt.Sprintf("❌ **An error occurred in %s**:\n\n%s", notification.Source, notification.Message)
		if notification.Stack != "" {
			msg += fmt.Sprintf("\n\n%s", notification.Stack)
		}
		return d.sender.SendError(d.cfg.ErrorChannelId, msg)
	}

	channelId := d.getChannelId(notification.Source)
	roleId := d.getRoleId(notification.Source)
	if channelId == "" {
		if notification.Source == "skinport" || notification.Source == "csfloat" || notification.Source == "dmarket" || notification.Source == "skinbaron" {
			return fmt.Errorf("SKIN_MARKETS_CHANNEL_ID is not configured")
		}
		if notification.Source == "ozbargain" {
			return fmt.Errorf("OZBARGAIN_CHANNEL_ID is not configured")
		}
		return nil
	}

	dmMessage := notification.Title
	channelMessage := dmMessage
	if roleId != "" {
		channelMessage += fmt.Sprintf("\n<@&%s>", roleId)
	}

	qType := ""
	qId := ""
	if notification.Query != nil {
		qType = notification.Query.Type
		qId = notification.Query.Id
	}

	return d.sender.SendDeal(ctx, channelId, channelMessage, dmMessage, notification.ImageUrl, qType, qId)
}

func (d *DiscordProvider) getChannelId(source string) string {
	switch source {
	case "skinport", "csfloat", "dmarket", "skinbaron":
		return d.cfg.SkinMarkets.ChannelID
	case "ozbargain":
		return d.cfg.OzBargain.ChannelID
	case "cashConverters":
		return d.cfg.CashConvertersChannelId
	case "ebay":
		return d.cfg.EbayChannelId
	case "gumtree":
		return d.cfg.GumtreeChannelId
	case "salvos":
		return d.cfg.SalvosChannelId
	case "steamMarket":
		return d.cfg.SteamQueryChannelId
	case "csTrade", "lootFarm", "tradeIt":
		return d.cfg.CsChannelId
	default:
		return ""
	}
}

func (d *DiscordProvider) getRoleId(source string) string {
	switch source {
	case "skinport", "csfloat", "dmarket", "skinbaron":
		return d.cfg.SkinMarkets.RoleID
	case "ozbargain":
		return d.cfg.OzBargain.RoleID
	case "cashConverters":
		return d.cfg.CashConvertersRoleId
	case "ebay":
		return d.cfg.EbayRoleId
	case "gumtree":
		return d.cfg.GumtreeRoleId
	case "salvos":
		return d.cfg.SalvosRoleId
	case "steamMarket":
		return d.cfg.SteamQueryRoleId
	case "csTrade", "lootFarm", "tradeIt":
		return d.cfg.CsRoleId
	default:
		return ""
	}
}
