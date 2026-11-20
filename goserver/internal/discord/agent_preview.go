package discord

import (
	"encoding/json"
	"fmt"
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
	identity := change.QueryID
	if identity == "" {
		identity = agentString(change.Query.Url)
		if identity == "" {
			identity = agentString(change.Query.Name)
		}
		if identity == "" {
			identity = agentString(change.Query.RequiredPhrases)
		}
	}
	lines := []string{fmt.Sprintf("%s %s — %s", strings.ToUpper(change.Operation), change.Query.Type, identity)}
	if change.Operation == "delete" {
		lines = append(lines, "WARNING: Undo removes this AI-created query and its dependent query history. Shared catalog observations are retained.")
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
			lines = append(lines, fmt.Sprintf("  %s: %s → %s", field, left, right))
		}
		if change.Operation == "create" || old.DmOnly != change.Query.DmOnly {
			if change.Query.DmOnly {
				lines = append(lines, "ROUTING: DM-only notifications.")
			} else {
				lines = append(lines, "WARNING: ROUTING CHANGES TO PUBLIC CHANNEL NOTIFICATIONS.")
			}
		}
	}
	if change.Rationale != "" {
		lines = append(lines, "Rationale: "+change.Rationale)
	}
	return strings.Join(lines, "\n"), nil
}

func (b *Bot) prepareAgentPreview(userID string, changes agentChanges, old []query.QueryItem, undoOf string) (string, []byte, error) {
	if len(changes.Changes) != len(old) {
		return "", nil, fmt.Errorf("preview inputs do not match")
	}
	token := uuid.NewString()
	heading := fmt.Sprintf("Review %d changes. Apply with /agentapply token:%s within 15 minutes. The entire batch succeeds or rolls back.", len(changes.Changes), token)
	if undoOf != "" {
		heading = "UNDO of receipt " + undoOf + "\n" + heading
	}
	reviews := []string{heading}
	warnings := []string{}
	for n, change := range changes.Changes {
		review, err := agentChangeReview(change, old[n])
		if err != nil {
			return "", nil, err
		}
		reviews = append(reviews, fmt.Sprintf("\n%d. %s", n+1, review))
		if change.Operation == "delete" {
			warnings = append(warnings, "WARNING: removes an AI-created query and its dependent query history.")
		} else if !change.Query.DmOnly && (change.Operation == "create" || old[n].DmOnly) {
			warnings = append(warnings, "WARNING: includes PUBLIC CHANNEL notification routing.")
		}
	}
	data, err := json.MarshalIndent(struct {
		Proposed agentChanges      `json:"proposed"`
		Current  []query.QueryItem `json:"currentBeforeChanges"`
	}{changes, old}, "", "  ")
	if err != nil {
		return "", nil, err
	}
	report := []byte(strings.Join(reviews, "\n") + "\n\nFull settings (JSON):\n" + string(data) + "\n")
	b.agentMu.Lock()
	if b.agentPending == nil {
		b.agentPending = make(map[string]pendingAgentImport)
	}
	for key, pending := range b.agentPending {
		if time.Now().After(pending.Expires) {
			delete(b.agentPending, key)
		}
	}
	b.agentPending[token] = pendingAgentImport{UserID: userID, Changes: changes, Expires: time.Now().Add(15 * time.Minute), UndoOf: undoOf}
	b.agentMu.Unlock()
	content := heading + "\n" + strings.Join(warnings, "\n") + "\nRead the attached field-by-field review before approving."
	// Only bounded summaries go into the Discord message; the complete diff stays
	// in the attachment even for long names, rationale, or a fifty-query batch.
	return truncateDiscordMessage(content), report, nil
}
