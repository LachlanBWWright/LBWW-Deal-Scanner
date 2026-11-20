package discord

import (
	"context"
	"fmt"
	"log"

	"dealscanner/internal/models"
	"github.com/bwmarrin/discordgo"
)

func checkCommandPermission(globals *models.Globals, loadErr error, member *discordgo.Member) error {
	if loadErr != nil || globals == nil {
		return fmt.Errorf("Could not verify command permissions; please retry later.")
	}
	// An explicitly configured empty role retains the existing unrestricted mode.
	if globals.CommandPermissionRoleId == "" {
		return nil
	}
	if member != nil {
		for _, role := range member.Roles {
			if role == globals.CommandPermissionRoleId {
				return nil
			}
		}
	}
	return fmt.Errorf("You do not have permission to execute these commands.")
}

func (b *Bot) authorizeCommand(ctx context.Context, member *discordgo.Member) error {
	// Read directly so a cached role cannot authorize a user after a role change.
	globals, err := b.dbClient.GetGlobalsFresh(ctx)
	if err != nil {
		log.Printf("Could not load command permissions: %v", err)
	}
	return checkCommandPermission(globals, err, member)
}
