package discord

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"dealscanner/internal/db/query"
	"github.com/google/uuid"
)

func agentSettingFields(input agentQueryInput) (map[string]json.RawMessage, error) {
	if input.Type == "" {
		return map[string]json.RawMessage{}, nil
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]json.RawMessage)
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	return fields, nil
}

func effectiveAgentInput(change agentChange, old query.QueryItem) agentQueryInput {
	input := change.Query
	if input.Type == "cashConverters" {
		if input.Url == nil {
			input.Url = old.Url
		}
		if input.ScanMode == nil {
			value := "siteWide"
			input.ScanMode = &value
		}
		if input.RequiredMatchMode == nil {
			value := "all"
			input.RequiredMatchMode = &value
		}
		if input.ExcludeMatchMode == nil {
			value := "any"
			input.ExcludeMatchMode = &value
		}
		if input.ExcludePhrases == nil {
			value := ""
			input.ExcludePhrases = &value
		}
	}
	if (input.Type == "csMarket" || input.Type == "steamMarket") && input.DisplayUrl == nil {
		value := ""
		input.DisplayUrl = &value
	}
	return input
}

func agentChangeReview(change agentChange, old query.QueryItem) (string, error) {
	identity := agentString(change.Query.Name)
	if identity == "" {
		identity = agentString(change.Query.RequiredPhrases)
	}
	if identity == "" {
		if location, err := url.Parse(agentString(change.Query.Url)); err == nil {
			identity = location.Query().Get("query")
			if identity == "" {
				identity = location.Query().Get("_nkw")
			}
		}
	}
	if identity == "" {
		identity = agentString(old.Name)
	}
	if identity == "" {
		identity = agentString(change.Query.Url)
	}
	if identity == "" {
		identity = "Saved search"
	}
	operation := map[string]string{"create": "Add", "update": "Update", "delete": "Remove"}[change.Operation]
	source := map[string]string{"cashConverters": "Cash Converters", "ebay": "eBay", "gumtree": "Gumtree", "salvos": "Salvos", "csMarket": "CS Market", "steamMarket": "Steam Market", "csTradeBot": "CS Trade Bot"}[change.Query.Type]
	lines := []string{fmt.Sprintf("%s %s search: %s", operation, source, identity)}
	if change.Operation == "delete" {
		lines = append(lines, "Removes this search and its query history. Shared inventory records are kept.")
	} else {
		before, err := agentSettingFields(agentInputFromItem(old))
		if err != nil {
			return "", err
		}
		after, err := agentSettingFields(effectiveAgentInput(change, old))
		if err != nil {
			return "", err
		}
		if change.Operation == "create" {
			before = map[string]json.RawMessage{}
		}
		keys := map[string]bool{}
		for key := range before {
			keys[key] = true
		}
		for key := range after {
			keys[key] = true
		}
		fields := make([]string, 0, len(keys))
		for key := range keys {
			if key != "type" {
				fields = append(fields, key)
			}
		}
		sort.Strings(fields)
		for _, field := range fields {
			left, right := string(before[field]), string(after[field])
			if left == right {
				continue
			}
			if left == "" {
				left = "unset"
			}
			if right == "" {
				right = "unset"
			}
			label := previewFieldLabel(field)
			if change.Operation == "create" {
				lines = append(lines, fmt.Sprintf("  %s: %s", label, previewFieldValue(field, right)))
			} else {
				lines = append(lines, fmt.Sprintf("  %s: %s → %s", label, previewFieldValue(field, left), previewFieldValue(field, right)))
			}
		}

	}
	if change.Rationale != "" {
		lines = append(lines, "Rationale: "+change.Rationale)
	}
	return strings.Join(lines, "\n"), nil
}

const maxPendingAgentPreviews = 32

func (b *Bot) prepareAgentPreview(userID string, changes agentChanges, old []query.QueryItem, undoOf string) (string, []byte, string, error) {
	if len(changes.Changes) != len(old) {
		return "", nil, "", fmt.Errorf("preview inputs do not match")
	}
	token := uuid.NewString()
	heading := fmt.Sprintf("Review %d search changes", len(changes.Changes))
	if undoOf != "" {
		heading = "Review undo: " + fmt.Sprint(len(changes.Changes)) + " search changes"
	}
	reviews := []string{heading}
	publicCount, deleteCount := 0, 0
	counts := map[string]int{}
	summaries := []string{}
	for n, change := range changes.Changes {
		review, err := agentChangeReview(change, old[n])
		if err != nil {
			return "", nil, "", err
		}
		reviews = append(reviews, fmt.Sprintf("\n%d. %s", n+1, review))
		counts[change.Operation]++
		if n < 4 {
			summaries = append(summaries, truncateToRuneLimit(review, 260))
		}
		if change.Operation == "delete" {
			deleteCount++
		} else if !change.Query.DmOnly && (change.Operation == "create" || old[n].DmOnly) {
			publicCount++
		}
	}
	warnings := []string{}
	if publicCount > 0 {
		warnings = append(warnings, fmt.Sprintf("%d searches will send alerts to the public channel.", publicCount))
	}
	if deleteCount > 0 {
		warnings = append(warnings, fmt.Sprintf("Undo removes %d searches and their query history.", deleteCount))
	}
	summary := fmt.Sprintf("%d new · %d updated · %d removed", counts["create"], counts["update"], counts["delete"])
	instructions := "Review the full attached change list, then click Apply changes within 15 minutes. All changes are applied together; a failed change cancels the batch."
	report := []byte(heading + "\n" + summary + "\n" + strings.Join(warnings, "\n") + "\n\n" + instructions + "\n" + strings.Join(reviews[1:], "\n") + "\n")
	b.agentMu.Lock()
	if b.agentPending == nil {
		b.agentPending = make(map[string]pendingAgentImport)
	}
	for key, pending := range b.agentPending {
		if time.Now().After(pending.Expires) {
			delete(b.agentPending, key)
		}
	}
	if len(b.agentPending) >= maxPendingAgentPreviews {
		b.agentMu.Unlock()
		return "", nil, "", fmt.Errorf("too many previews awaiting approval; apply an existing preview or wait for it to expire")
	}
	b.agentPending[token] = pendingAgentImport{UserID: userID, Changes: changes, Expires: time.Now().Add(15 * time.Minute), UndoOf: undoOf}
	b.agentMu.Unlock()
	content := "**" + heading + "**\n" + summary + "\n" + strings.Join(warnings, "\n") + "\n\n" + strings.Join(summaries, "\n\n")
	if len(changes.Changes) > len(summaries) {
		content += fmt.Sprintf("\n\n… and %d more. See the attached readable review for every change.", len(changes.Changes)-len(summaries))
	}
	content += "\n\n" + instructions
	// Only bounded summaries go into the Discord message; the complete diff stays
	// in the attachment even for long names, rationale, or a fifty-query batch.
	return truncateDiscordMessage(content), report, token, nil
}

func previewFieldLabel(field string) string {
	labels := map[string]string{
		"url": "Search URL", "name": "Search name", "displayUrl": "Listing link",
		"minPrice": "Minimum price", "maxPrice": "Maximum price", "minFloat": "Minimum float", "maxFloat": "Maximum float",
		"requiredPhrases": "Include phrases", "excludePhrases": "Exclude phrases",
		"requiredMatchMode": "Include matching", "excludeMatchMode": "Exclude matching",
		"scanMode": "Search coverage", "dmOnly": "Notification destination",
	}
	if label, ok := labels[field]; ok {
		return label
	}
	return field
}

func previewFieldValue(field, raw string) string {
	if raw == "unset" || raw == "null" || raw == "" {
		return "Not set"
	}
	if field == "dmOnly" {
		if raw == "true" {
			return "Direct messages only"
		}
		return "Public channel"
	}
	var text string
	if err := json.Unmarshal([]byte(raw), &text); err == nil {
		if text == "" {
			return "None"
		}
		labels := map[string]string{"siteWide": "All indexed inventory", "searchUrl": "Search URL only", "all": "All phrases", "any": "Any phrase", "all_words": "All whole words", "any_words": "Any whole word", "all_substring": "All partial matches", "any_substring": "Any partial match"}
		if field == "scanMode" || field == "requiredMatchMode" || field == "excludeMatchMode" {
			if label, ok := labels[text]; ok {
				return label
			}
		}
		return text
	}
	if field == "maxPrice" || field == "minPrice" {
		return "AUD $" + raw
	}
	return raw
}
