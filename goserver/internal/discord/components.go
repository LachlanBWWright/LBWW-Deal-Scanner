package discord

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"dealscanner/internal/models"
	"github.com/bwmarrin/discordgo"
	"github.com/google/uuid"
)

func (b *Bot) handleButton(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if strings.HasPrefix(i.MessageComponentData().CustomID, queryEditPrefix) {
		b.handleQueryEdit(s, i)
		return
	}
	ctx := context.Background()
	customId := i.MessageComponentData().CustomID

	// A component interaction must be acknowledged within three seconds. Database
	// lookups can exceed that while the catalog scanner is writing, so defer before
	// resolving the action. Use a separate ephemeral response: editing a deferred
	// message update would replace the notification that contains the button.
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags: discordgo.MessageFlagsEphemeral,
		},
	}); err != nil {
		log.Printf("Failed to acknowledge Discord button interaction: %v", err)
		return
	}

	if customId == promptSelectID {
		if err := b.authorizeCommand(ctx, i.Member); err != nil {
			message := err.Error()
			editAgentResponse(s, i, &discordgo.WebhookEdit{Content: &message})
			return
		}
		values := i.MessageComponentData().Values
		if len(values) != 1 {
			return
		}
		b.handleAgentCommand(ctx, s, i, "agentprompt", map[string]*discordgo.ApplicationCommandInteractionDataOption{
			"name": {Type: discordgo.ApplicationCommandOptionString, Value: values[0]},
		})
		return
	}
	if token, ok := strings.CutPrefix(customId, agentApplyPrefix); ok {
		b.handleAgentImport(ctx, s, i, "agentapply", map[string]*discordgo.ApplicationCommandInteractionDataOption{
			"token": {Type: discordgo.ApplicationCommandOptionString, Value: token},
		})
		return
	}

	for _, action := range []struct{ prefix, command string }{
		{agentUndoPrefix, "agentundo"},
		{agentAuditPrefix, "agentaudit"},
	} {
		if token, ok := strings.CutPrefix(customId, action.prefix); ok {
			b.handleAgentImport(ctx, s, i, action.command, map[string]*discordgo.ApplicationCommandInteractionDataOption{
				"receipt": {Type: discordgo.ApplicationCommandOptionString, Value: token},
			})
			return
		}
	}

	action, err := b.dbClient.GetAction(ctx, customId)
	if err != nil || action == nil {
		content := "❌ Action expired or not found."
		s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
			Content: &content,
		})
		return
	}

	var responseContent string
	var responseComponents []discordgo.MessageComponent

	switch action.Type {
	case "delete":
		confirmKey := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]
		cancelKey := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]
		now := time.Now().UnixMilli()

		if err := b.dbClient.SetAction(ctx, confirmKey, models.ActionRegistry{
			ID:         confirmKey,
			Type:       "confirm_delete",
			QueryType:  action.QueryType,
			QueryId:    action.QueryId,
			UserId:     &i.Member.User.ID,
			Timestamp:  now,
			RelatedKey: &customId,
		}); err != nil {
			log.Printf("Failed to register Discord confirm delete action: %v", err)
		}

		if err := b.dbClient.SetAction(ctx, cancelKey, models.ActionRegistry{
			ID:         cancelKey,
			Type:       "cancel_delete",
			QueryType:  action.QueryType,
			QueryId:    action.QueryId,
			UserId:     &i.Member.User.ID,
			Timestamp:  now,
			RelatedKey: &customId,
		}); err != nil {
			log.Printf("Failed to register Discord cancel delete action: %v", err)
		}

		responseContent = fmt.Sprintf("Are you sure you want to delete this %s query?\n%s\n\n**This action cannot be undone.**", *action.QueryType, b.formatQueryDetails(ctx, *action.QueryType, *action.QueryId))
		responseComponents = []discordgo.MessageComponent{
			discordgo.ActionsRow{
				Components: []discordgo.MessageComponent{
					discordgo.Button{
						Label:    "Yes, Delete Query",
						Style:    discordgo.DangerButton,
						CustomID: confirmKey,
					},
					discordgo.Button{
						Label:    "Cancel",
						Style:    discordgo.SecondaryButton,
						CustomID: cancelKey,
					},
				},
			},
		}

	case "confirm_delete":
		if action.QueryType != nil && action.QueryId != nil {
			var details string
			details, err = b.deleteSavedQueryWithDetails(ctx, *action.QueryType, *action.QueryId)
			if err != nil {
				responseContent = fmt.Sprintf("❌ Error deleting query: %v", err)
			} else {
				responseContent = fmt.Sprintf("✅ Successfully deleted query of type `%s`:\n%s", *action.QueryType, details)
				b.dbClient.DeleteAction(ctx, customId)
				if action.RelatedKey != nil {
					b.dbClient.DeleteAction(ctx, *action.RelatedKey)
				}
			}
		}

	case "cancel_delete":
		responseContent = "Deletion cancelled."
		b.dbClient.DeleteAction(ctx, customId)
		if action.RelatedKey != nil {
			b.dbClient.DeleteAction(ctx, *action.RelatedKey)
		}

	case "subscribe_dm":
		var memberID string
		if i.Member != nil {
			memberID = i.Member.User.ID
		} else if i.User != nil {
			memberID = i.User.ID
		}

		parentQueryId, err := b.getQueryIdByTypeAndKey(ctx, *action.QueryType, *action.QueryId)
		if err != nil || parentQueryId == "" {
			responseContent = "❌ Query not found."
		} else {
			count, err := b.dbClient.UserQuery.WithContext(ctx).Where(b.dbClient.UserQuery.UserId.Eq(memberID), b.dbClient.UserQuery.QueryId.Eq(parentQueryId)).Count()
			if err == nil && count > 0 {
				responseContent = "✅ You are already subscribed to DMs for this query."
			} else {
				uq := models.UserQuery{
					ID:        uuid.New().String(),
					UserId:    memberID,
					QueryId:   parentQueryId,
					QueryType: *action.QueryType,
					CreatedAt: time.Now().UTC(),
				}
				if err := b.dbClient.UserQuery.WithContext(ctx).Create(&uq); err != nil {
					responseContent = fmt.Sprintf("❌ Failed to subscribe: %v", err)
				} else {
					responseContent = fmt.Sprintf("✅ You have been subscribed to DM notifications for this %s query.", *action.QueryType)
					b.dbClient.DeleteAction(ctx, customId)
				}
			}
		}

	case "unsubscribe_dm":
		var memberID string
		if i.Member != nil {
			memberID = i.Member.User.ID
		} else if i.User != nil {
			memberID = i.User.ID
		}

		parentQueryId, err := b.getQueryIdByTypeAndKey(ctx, *action.QueryType, *action.QueryId)
		if err != nil || parentQueryId == "" {
			responseContent = "❌ Query not found."
		} else {
			res, err := b.dbClient.UserQuery.WithContext(ctx).Where(b.dbClient.UserQuery.UserId.Eq(memberID), b.dbClient.UserQuery.QueryId.Eq(parentQueryId)).Delete()
			if err != nil {
				responseContent = fmt.Sprintf("❌ Failed to unsubscribe: %v", err)
			} else if res.RowsAffected == 0 {
				responseContent = "❌ You are not subscribed to this query."
			} else {
				responseContent = "✅ You have been unsubscribed from DM notifications for this query."
				b.dbClient.DeleteAction(ctx, customId)
			}
		}

	case "view_query_details":
		if action.QueryType == nil || action.QueryId == nil {
			responseContent = "❌ Query details are unavailable."
			break
		}
		responseContent = b.formatQueryDetails(ctx, *action.QueryType, *action.QueryId)

	case "view_page":
		if action.QueryType != nil && action.QueryId != nil {
			pageVal, err := strconv.Atoi(*action.QueryId)
			if err == nil {
				title := ""
				switch *action.QueryType {
				case "ebay":
					title = "Saved eBay Queries"
				case "cashConverters":
					title = "Saved Cash Converters Queries"
				case "gumtree":
					title = "Saved Gumtree Queries"
				case "salvos":
					title = "Saved Salvos Queries"
				case "csMarket":
					title = "Saved CS Market Queries"
				case "csTradeBot":
					title = "Saved CS Trade Bot Multisearches"
				case "steamMarket":
					title = "Saved Steam SCM Queries"
				}
				b.sendPaginatedQueries(ctx, s, i, *action.QueryType, title, pageVal)
				b.dbClient.DeleteAction(ctx, customId)
				return
			}
		}

	case cashSearchPageAction:
		if action.QueryType == nil || action.QueryId == nil {
			responseContent = "❌ Cash Converters search page is unavailable."
			break
		}
		pageVal, pageErr := strconv.Atoi(*action.QueryId)
		input, inputErr := decodeCashSearchInput(*action.QueryType)
		if pageErr != nil || inputErr != nil {
			responseContent = "❌ Cash Converters search page is unavailable."
			break
		}
		b.sendPaginatedCashSearch(ctx, s, i, input, pageVal)
		b.dbClient.DeleteAction(ctx, customId)
		return
	}

	cleanResponseContent := removeMarkdownCodeFences(responseContent)
	s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Content:    &cleanResponseContent,
		Components: &responseComponents,
	})
}

// SendDeal publishes a deal notification to the configured channel and subscribed users

const agentApplyPrefix = "agent_apply:"

func agentApplyRow(token string) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Apply changes", Style: discordgo.SuccessButton, CustomID: agentApplyPrefix + token},
	}}
}

const agentUndoPrefix = "agent_undo:"
const agentAuditPrefix = "agent_audit:"

func agentReceiptRow(token string) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Undo changes", Style: discordgo.SecondaryButton, CustomID: agentUndoPrefix + token},
		discordgo.Button{Label: "Download audit", Style: discordgo.SecondaryButton, CustomID: agentAuditPrefix + token},
	}}
}

func agentAppliedRows(token string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Applied", Style: discordgo.SuccessButton, CustomID: agentApplyPrefix + token, Disabled: true},
		}},
		agentReceiptRow(token),
	}
}
