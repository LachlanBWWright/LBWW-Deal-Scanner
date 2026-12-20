package discord

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/bwmarrin/discordgo"
)

const gameUpdatesChannelName = "game-updates"

// GameUpdateSender returns a sender for a single tracker worker.
func (b *Bot) GameUpdateSender(channelID string) (func(context.Context) error, func(context.Context, string) error) {
	prepare := func(ctx context.Context) error {
		if channelID != "" {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if b.session == nil || b.cfg.DiscordGuildId == "" {
			return fmt.Errorf("Discord is not configured")
		}
		id, err := b.findOrCreateGameUpdatesChannel(ctx)
		if err != nil {
			return err
		}
		channelID = id
		log.Printf("Game update tracker destination: #%s (channel ID %s)", gameUpdatesChannelName, id)
		return nil
	}
	send := func(ctx context.Context, message string) error {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if b.session == nil || b.cfg.DiscordGuildId == "" {
			return fmt.Errorf("Discord is not configured")
		}
		if err := prepare(ctx); err != nil {
			return err
		}
		_, err := b.session.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
			Content: message, AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}},
		}, discordgo.WithContext(ctx))
		return err
	}
	return prepare, send
}

func (b *Bot) findOrCreateGameUpdatesChannel(ctx context.Context) (string, error) {
	channels, err := b.session.GuildChannels(b.cfg.DiscordGuildId, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("list Discord channels: %w", err)
	}
	for _, channel := range channels {
		if channel != nil && channel.Type == discordgo.ChannelTypeGuildText && channel.Name == gameUpdatesChannelName {
			return channel.ID, nil
		}
	}
	channel, err := b.session.GuildChannelCreateComplex(b.cfg.DiscordGuildId, discordgo.GuildChannelCreateData{
		Name: gameUpdatesChannelName, Type: discordgo.ChannelTypeGuildText,
		Topic: "Official Team Fortress 2 and Counter-Strike 2 patch notes and game updates",
	}, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("create Discord #%s: %w", gameUpdatesChannelName, err)
	}
	if channel == nil || channel.ID == "" {
		return "", fmt.Errorf("Discord did not return a channel ID")
	}
	return channel.ID, nil
}
