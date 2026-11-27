package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"dealscanner/internal/db/query"
	"github.com/bwmarrin/discordgo"
)

const promptSelectID = "agent_prompt_select"
const queryEditPrefix = "query_edit:"

func promptSelector() discordgo.MessageComponent {
	options := make([]discordgo.SelectMenuOption, 0, len(agentPromptNames))
	for _, name := range agentPromptNames {
		options = append(options, discordgo.SelectMenuOption{Label: strings.ReplaceAll(name, "-", " "), Value: name})
	}
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.SelectMenu{CustomID: promptSelectID, Placeholder: "Choose a prompt", Options: options},
	}}
}

func (b *Bot) handleQueryEdit(s *discordgo.Session, i *discordgo.InteractionCreate) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	respondError := func(message string) {
		if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Content: message, Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
			log.Printf("Could not send editor error: %v", err)
		}
	}
	if err := b.authorizeCommand(ctx, i.Member); err != nil {
		respondError(err.Error())
		return
	}
	id := strings.TrimPrefix(i.MessageComponentData().CustomID, queryEditPrefix)
	items, err := b.dbClient.ListSavedQueriesFresh(ctx, "")
	if err != nil {
		respondError("Could not load saved query. Try again.")
		return
	}
	for _, item := range items {
		if item.QueryId != id {
			continue
		}
		revision, err := queryRevision(item)
		if err != nil {
			respondError("Could not prepare query editor.")
			return
		}
		fields := queryEditFields(item)
		rows := make([]discordgo.MessageComponent, 0, len(fields))
		for _, field := range fields {
			rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.TextInput{CustomID: field.key, Label: field.label, Style: discordgo.TextInputShort, Value: field.value, Required: field.required, MaxLength: 1000},
			}})
		}
		if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: &discordgo.InteractionResponseData{CustomID: queryEditPrefix + id + ":" + revision[:16], Title: "Edit saved query", Components: rows}}); err != nil {
			log.Printf("Could not open query editor: %v", err)
		}
		return
	}
	respondError("This query no longer exists. Refresh the saved queries.")
}

type queryEditField struct {
	key, label, value string
	required          bool
}

func queryEditFields(item query.QueryItem) []queryEditField {
	input := agentInputFromItem(item)
	identity := queryEditField{"url", "Search URL", agentString(input.Url), true}
	if input.Name != nil {
		identity = queryEditField{"name", "Search name", agentString(input.Name), true}
	}
	if item.Type == "cashConverters" {
		identity.required = false
	}
	fields := []queryEditField{identity}
	for _, field := range []struct {
		key, label string
		value      *float64
	}{
		{"minPrice", "Minimum price (AUD)", input.MinPrice},
		{"maxPrice", "Maximum price (AUD)", input.MaxPrice},
		{"minFloat", "Minimum float (0–1)", input.MinFloat},
		{"maxFloat", "Maximum float (0–1)", input.MaxFloat},
	} {
		if field.value != nil || field.key == "maxPrice" || field.key == "minPrice" && item.Type == "cashConverters" {
			value := ""
			if field.value != nil {
				value = strconv.FormatFloat(*field.value, 'f', -1, 64)
			}
			fields = append(fields, queryEditField{field.key, field.label, value, field.key == "maxPrice" && item.Type != "cashConverters"})
		}
	}
	return fields
}

func (b *Bot) handleQueryEditSubmit(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		return
	}
	reply := func(message string) { editAgentResponse(s, i, &discordgo.WebhookEdit{Content: &message}) }
	ctx := context.Background()
	if err := b.authorizeCommand(ctx, i.Member); err != nil {
		reply(err.Error())
		return
	}
	data := i.ModalSubmitData()
	id, revision, valid := strings.Cut(strings.TrimPrefix(data.CustomID, queryEditPrefix), ":")
	if !valid || len(revision) != 16 || i.Member == nil || i.Member.User == nil {
		reply("Invalid editor session.")
		return
	}
	items, err := b.dbClient.ListSavedQueriesFresh(ctx, "")
	if err != nil {
		reply("Could not load query. Try again.")
		return
	}
	for _, item := range items {
		if item.QueryId != id {
			continue
		}
		currentRevision, err := queryRevision(item)
		if err != nil || !strings.HasPrefix(currentRevision, revision) {
			reply("This query changed while you were editing. Open Edit again to load its latest settings.")
			return
		}
		input := effectiveAgentInput(agentChange{Query: agentInputFromItem(item)}, item)
		for _, row := range data.Components {
			actionRow, ok := row.(*discordgo.ActionsRow)
			if !ok {
				continue
			}
			for _, component := range actionRow.Components {
				field, ok := component.(*discordgo.TextInput)
				if !ok {
					continue
				}
				value := strings.TrimSpace(field.Value)
				if field.CustomID == "url" {
					input.Url = &value
					continue
				}
				if field.CustomID == "name" {
					input.Name = &value
					continue
				}
				var number *float64
				if value != "" {
					parsed, err := strconv.ParseFloat(value, 64)
					if err != nil {
						reply("Enter a valid number for " + field.CustomID + ".")
						return
					}
					number = &parsed
				}
				switch field.CustomID {
				case "minPrice":
					input.MinPrice = number
				case "maxPrice":
					input.MaxPrice = number
				case "minFloat":
					input.MinFloat = number
				case "maxFloat":
					input.MaxFloat = number
				}
			}
		}
		changes := agentChanges{Format: "dealscanner.query-changes", Version: 1, Changes: []agentChange{{Operation: "update", QueryID: id, Revision: revision, Query: input}}}
		encoded, err := json.Marshal(changes)
		if err != nil {
			reply("Could not prepare query settings.")
			return
		}
		validated, err := parseAgentChanges(string(encoded))
		if err != nil {
			reply(fmt.Sprintf("Check your settings: %v", err))
			return
		}
		changes = validated
		old, err := b.checkAgentChanges(ctx, changes)
		if err != nil {
			reply(fmt.Sprintf("Could not save these settings: %v", err))
			return
		}
		content, report, token, err := b.prepareAgentPreview(i.Member.User.ID, changes, old, "")
		if err != nil {
			reply("Could not prepare review. Try again.")
			return
		}
		sendAgentFile(s, i, content, "query-edit-review.txt", report, agentApplyRow(token))
		return
	}
	reply("This query no longer exists.")
}
