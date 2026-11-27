package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"dealscanner/internal/db/query"
	"dealscanner/internal/models"
)

const agentChangesInstructions = `Return JSON in this format: {"format":"dealscanner.query-changes","version":1,"changes":[{"operation":"update","queryId":"EXPORTED_QUERY_ID","revision":"EXPORTED_REVISION","query":{"type":"ebay","url":"https://www.ebay.com.au/...","maxPrice":30,"dmOnly":false},"rationale":"..."}]}. For creates use operation create and omit queryId and revision. Use exported editable objects as query values, not full exported records. Never include id, queryId, lastPrice, revision or legacy fields inside query. Provide complete query fields, not a patch. Supported types: cashConverters, ebay, gumtree, salvos, csMarket, steamMarket, csTradeBot. eBay, Gumtree and CS Market require url; Salvos, Steam and CS Trade Bot require name. maxPrice is required except for Cash Converters, where it can be null. Cash Converters uses scanMode (siteWide only), requiredPhrases and excludePhrases as comma-separated strings, requiredMatchMode and excludeMatchMode (all_words, any_words, all_substring, any_substring). Salvos needs minPrice; CS Market needs maxFloat; CS Trade Bot needs minFloat and maxFloat. Updates must include all fields, including null minPrice/maxPrice where unset and empty strings for unset phrase fields. Preserve all relevant fields on updates. Prices are AUD where appropriate. Do not add unrecognized fields. Each import file must contain 1–50 changes and be no larger than 256 KiB. For more than 50 changes, produce numbered JSON files, each with its own complete format/version/changes object and at most 50 changes. Keep each query in only one file; the user imports and approves each file separately. If no changes are justified, provide the report only; an empty changes array cannot be imported. Return no deletions.`

type agentChange struct {
	Operation string          `json:"operation"`
	QueryID   string          `json:"queryId,omitempty"`
	Revision  string          `json:"revision,omitempty"`
	Query     agentQueryInput `json:"query"`
	Rationale string          `json:"rationale,omitempty"`
}
type agentChanges struct {
	Format  string        `json:"format"`
	Version int           `json:"version"`
	Changes []agentChange `json:"changes"`
}

func queryRevision(q query.QueryItem) (string, error) {
	q.LastPrice = nil // Scanner observations are not editable query settings.
	data, err := json.Marshal(q)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
func parseAgentChanges(input string) (agentChanges, error) {
	var changes agentChanges
	if len(input) > maxAgentImportBytes {
		return changes, fmt.Errorf("JSON exceeds 256 KiB")
	}
	input = strings.TrimSpace(input)
	if strings.HasPrefix(input, "```") {
		input = strings.TrimSpace(strings.TrimPrefix(input, "```json"))
		input = strings.TrimSpace(strings.TrimPrefix(input, "```"))
		input = strings.TrimSpace(strings.TrimSuffix(input, "```"))
	}
	dec := json.NewDecoder(strings.NewReader(input))
	dec.DisallowUnknownFields()
	var shape struct {
		Changes []struct {
			Query map[string]json.RawMessage `json:"query"`
		} `json:"changes"`
	}
	if err := json.Unmarshal([]byte(input), &shape); err != nil {
		return changes, fmt.Errorf("invalid JSON: %w", err)
	}
	if err := dec.Decode(&changes); err != nil {
		return changes, fmt.Errorf("invalid JSON: %w", err)
	}
	var extra interface{}
	if err := dec.Decode(&extra); err != io.EOF {
		return changes, fmt.Errorf("expected one JSON object")
	}
	if changes.Format != "dealscanner.query-changes" || changes.Version != 1 {
		return changes, fmt.Errorf("expected dealscanner.query-changes version 1")
	}
	if len(changes.Changes) == 0 || len(changes.Changes) > 50 {
		return changes, fmt.Errorf("provide 1 to 50 changes")
	}
	seen := map[string]bool{}
	for n, c := range changes.Changes {
		if c.Operation != "create" && c.Operation != "update" {
			return changes, fmt.Errorf("change %d: operation must be create or update", n+1)
		}
		if c.Operation == "update" {
			if c.QueryID == "" || c.Revision == "" {
				return changes, fmt.Errorf("change %d: update requires queryId and revision", n+1)
			}
			if seen[c.QueryID] {
				return changes, fmt.Errorf("change %d: duplicate queryId", n+1)
			}
			seen[c.QueryID] = true
		} else if c.QueryID != "" || c.Revision != "" {
			return changes, fmt.Errorf("change %d: create must omit queryId and revision", n+1)
		}
		q := c.Query
		fields := shape.Changes[n].Query
		for field, value := range fields {
			// Only optional numeric bounds may be null. A null boolean/string
			// must never silently become false, empty, or a default match mode.
			if strings.TrimSpace(string(value)) == "null" && field != "minPrice" && field != "maxPrice" {
				return changes, fmt.Errorf("change %d: %s must not be null", n+1, field)
			}
		}
		if c.Operation == "update" {
			required := map[string][]string{"cashConverters": {"scanMode", "requiredPhrases", "requiredMatchMode", "excludePhrases", "excludeMatchMode", "minPrice", "maxPrice"}, "csMarket": {"displayUrl"}, "steamMarket": {"displayUrl"}}
			for _, field := range required[q.Type] {
				if _, ok := fields[field]; !ok {
					return changes, fmt.Errorf("change %d: update must include %s to preserve existing settings", n+1, field)
				}
			}
		}
		if _, ok := shape.Changes[n].Query["dmOnly"]; !ok {
			return changes, fmt.Errorf("change %d: dmOnly is required", n+1)
		}
		switch q.Type {
		case "ebay", "gumtree", "csMarket":
			if q.Url == nil {
				return changes, fmt.Errorf("change %d: url is required", n+1)
			}
			u, err := url.Parse(*q.Url)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" {
				return changes, fmt.Errorf("change %d: a valid HTTPS URL is required", n+1)
			}
			host := strings.ToLower(u.Hostname())
			allowed := map[string]string{"ebay": "ebay.com.au", "gumtree": "gumtree.com.au", "csMarket": "steamcommunity.com"}[q.Type]
			if host != allowed && !strings.HasSuffix(host, "."+allowed) {
				return changes, fmt.Errorf("change %d: URL must be on %s", n+1, allowed)
			}
			if u.User != nil || u.Port() != "" {
				return changes, fmt.Errorf("change %d: URL credentials and ports are not supported", n+1)
			}
		case "salvos", "steamMarket", "csTradeBot":
			if q.Name == nil || strings.TrimSpace(*q.Name) == "" {
				return changes, fmt.Errorf("change %d: name is required", n+1)
			}
		case "cashConverters":
			if q.RequiredPhrases == nil || strings.TrimSpace(*q.RequiredPhrases) == "" {
				return changes, fmt.Errorf("change %d: requiredPhrases is required", n+1)
			}
			if q.ScanMode != nil && *q.ScanMode != "siteWide" {
				return changes, fmt.Errorf("change %d: only siteWide Cash Converters imports are supported", n+1)
			}
		default:
			return changes, fmt.Errorf("change %d: unsupported type %q", n+1, q.Type)
		}
		if q.Type != "cashConverters" && q.MaxPrice == nil {
			return changes, fmt.Errorf("change %d: maxPrice is required", n+1)
		}
		if q.MaxPrice != nil && *q.MaxPrice < 0 || q.MinPrice != nil && *q.MinPrice < 0 || q.MaxPrice != nil && q.MinPrice != nil && *q.MinPrice > *q.MaxPrice {
			return changes, fmt.Errorf("change %d: invalid price range", n+1)
		}
		if q.Type == "salvos" && q.MinPrice == nil || q.Type == "csMarket" && q.MaxFloat == nil || q.Type == "csTradeBot" && (q.MinFloat == nil || q.MaxFloat == nil) {
			return changes, fmt.Errorf("change %d: missing required site field", n+1)
		}
		if q.MinFloat != nil && (*q.MinFloat < 0 || *q.MinFloat > 1) || q.MaxFloat != nil && (*q.MaxFloat < 0 || *q.MaxFloat > 1) || q.MinFloat != nil && q.MaxFloat != nil && *q.MinFloat > *q.MaxFloat {
			return changes, fmt.Errorf("change %d: invalid float range", n+1)
		}
		for _, mode := range []*string{q.RequiredMatchMode, q.ExcludeMatchMode} {
			if mode != nil && *mode != "all" && *mode != "any" && *mode != "all_words" && *mode != "any_words" && *mode != "all_substring" && *mode != "any_substring" {
				return changes, fmt.Errorf("change %d: invalid match mode", n+1)
			}
		}
	}
	return changes, nil
}
func agentFloat(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}
func agentString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
func (b *Bot) checkAgentChanges(ctx context.Context, changes agentChanges) ([]query.QueryItem, error) {
	current, err := b.dbClient.ListSavedQueriesFresh(ctx, "")
	if err != nil {
		return nil, err
	}
	existing := make(map[string]query.QueryItem, len(current))
	for _, q := range current {
		existing[q.QueryId] = q
	}
	targets := make([]query.QueryItem, len(changes.Changes))
	for n, c := range changes.Changes {
		if c.Operation == "create" {
			continue
		}
		q, ok := existing[c.QueryID]
		if !ok {
			return nil, fmt.Errorf("change %d: query not found", n+1)
		}
		rev, err := queryRevision(q)
		if err != nil {
			return nil, err
		}
		if rev != c.Revision || q.Type != c.Query.Type {
			return nil, fmt.Errorf("change %d: query changed since export or type differs", n+1)
		}
		targets[n] = q
	}
	return targets, nil
}
func (b *Bot) applyAgentChange(ctx context.Context, c agentChange, old query.QueryItem) (query.QueryItem, error) {
	if c.Operation == "delete" {
		return query.QueryItem{}, b.dbClient.DeleteSavedQuery(ctx, old.Type, old.Id)
	}
	q := c.Query
	update := c.Operation == "update"
	var err error
	var result query.QueryItem
	switch q.Type {
	case "cashConverters":
		v := query.CashConvertersQueryInput{Url: agentString(q.Url), ScanMode: agentString(q.ScanMode), RequiredPhrases: agentString(q.RequiredPhrases), RequiredMatchMode: agentString(q.RequiredMatchMode), ExcludePhrases: agentString(q.ExcludePhrases), ExcludeMatchMode: agentString(q.ExcludeMatchMode), MinPrice: q.MinPrice, MaxPrice: q.MaxPrice}
		if update {
			result, err = b.dbClient.UpdateCashConvertersQuery(ctx, old.Id, q.DmOnly, v)
		} else {
			result, err = b.dbClient.CreateCashConvertersQuery(ctx, q.DmOnly, v)
		}
	case "ebay":
		v := models.Ebay{Url: agentString(q.Url), MaxPrice: agentFloat(q.MaxPrice)}
		if update {
			result, err = b.dbClient.UpdateEbayQuery(ctx, old.Id, q.DmOnly, &v)
		} else {
			result, err = b.dbClient.CreateEbayQuery(ctx, q.DmOnly, &v)
		}
	case "gumtree":
		v := models.Gumtree{Url: agentString(q.Url), MaxPrice: agentFloat(q.MaxPrice)}
		if update {
			result, err = b.dbClient.UpdateGumtreeQuery(ctx, old.Id, q.DmOnly, &v)
		} else {
			result, err = b.dbClient.CreateGumtreeQuery(ctx, q.DmOnly, &v)
		}
	case "salvos":
		v := models.Salvos{Name: agentString(q.Name), MinPrice: agentFloat(q.MinPrice), MaxPrice: agentFloat(q.MaxPrice)}
		if update {
			result, err = b.dbClient.UpdateSalvosQuery(ctx, old.Id, q.DmOnly, &v)
		} else {
			result, err = b.dbClient.CreateSalvosQuery(ctx, q.DmOnly, &v)
		}
	case "csMarket":
		v := models.CsMarket{Url: agentString(q.Url), DisplayUrl: agentString(q.DisplayUrl), MaxPrice: agentFloat(q.MaxPrice), MaxFloat: agentFloat(q.MaxFloat)}
		if update {
			result, err = b.dbClient.UpdateCsMarketQuery(ctx, old.Id, q.DmOnly, &v)
		} else {
			result, err = b.dbClient.CreateCsMarketQuery(ctx, q.DmOnly, &v)
		}
	case "steamMarket":
		v := models.SteamMarket{Name: agentString(q.Name), DisplayUrl: agentString(q.DisplayUrl), MaxPrice: agentFloat(q.MaxPrice)}
		if update {
			result, err = b.dbClient.UpdateSteamMarketQuery(ctx, old.Id, q.DmOnly, &v)
		} else {
			result, err = b.dbClient.CreateSteamMarketQuery(ctx, q.DmOnly, &v)
		}
	case "csTradeBot":
		v := models.CsTradeBot{Name: agentString(q.Name), MaxPrice: agentFloat(q.MaxPrice), MinFloat: agentFloat(q.MinFloat), MaxFloat: agentFloat(q.MaxFloat)}
		if update {
			result, err = b.dbClient.UpdateCsTradeBotQuery(ctx, old.Id, q.DmOnly, &v)
		} else {
			result, err = b.dbClient.CreateCsTradeBotQuery(ctx, q.DmOnly, &v)
		}
	}
	return result, err
}

type pendingAgentImport struct {
	UserID  string
	Changes agentChanges
	Expires time.Time
	UndoOf  string
}

func (b *Bot) handleAgentImport(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, name string, opts map[string]*discordgo.ApplicationCommandInteractionDataOption) {
	userID := ""
	if i.Member != nil && i.Member.User != nil {
		userID = i.Member.User.ID
	} else if i.User != nil {
		userID = i.User.ID
	}
	reply := func(message string) {
		if _, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &message}); err != nil {
			log.Printf("Could not deliver agent command response: %v", err)
		}
	}
	if userID == "" {
		reply("Could not identify the user.")
		return
	}
	if name == "agentaudit" || name == "agentundo" {
		receiptToken := getStringOption(opts, "receipt")
		receipt, found, err := b.dbClient.FindAppliedQueryBatch(ctx, receiptToken, userID)
		if err != nil {
			reply("Could not load receipt.")
			return
		}
		if !found {
			reply("Receipt not found for your user.")
			return
		}
		if name == "agentaudit" {
			report, err := agentAuditReport(receipt)
			if err != nil {
				reply("Could not encode audit receipt.")
				return
			}
			sendAgentFile(s, i, "Audit receipt; before/after settings are stored with this batch.", "agent-audit.json", report)
			return
		}
		changes, old, err := b.prepareAgentUndo(ctx, receipt)
		if err != nil {
			reply(fmt.Sprintf("Cannot prepare undo: %v", err))
			return
		}
		content, report, token, err := b.prepareAgentPreview(userID, changes, old, receiptToken)
		if err != nil {
			reply(fmt.Sprintf("Could not prepare undo preview: %v", err))
			return
		}
		sendAgentFile(s, i, content, "agent-undo-preview.txt", report, agentApplyRow(token))
		return
	}
	if name == "agentimport" {
		input, err := loadAgentImport(ctx, i.ApplicationCommandData().Resolved, opts, agentAttachmentClient)
		if err != nil {
			reply(err.Error())
			return
		}
		changes, err := parseAgentChanges(input)
		if err != nil {
			reply(fmt.Sprintf("Validation failed: %v", err))
			return
		}
		old, err := b.checkAgentChanges(ctx, changes)
		if err != nil {
			reply(fmt.Sprintf("Validation failed: %v", err))
			return
		}
		content, report, token, err := b.prepareAgentPreview(userID, changes, old, "")
		if err != nil {
			reply(fmt.Sprintf("Could not prepare preview: %v", err))
			return
		}
		sendAgentFile(s, i, content, "agent-preview.txt", report, agentApplyRow(token))
		return
	}
	token := getStringOption(opts, "token")
	count, err := b.applyAgentToken(ctx, userID, token)
	if err != nil {
		reply(fmt.Sprintf("Changes not applied: %v", err))
		return
	}
	message := fmt.Sprintf("Applied %d changes.", count)
	components := agentAppliedRows(token)
	if _, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &message, Components: &components}); err != nil {
		log.Printf("Could not deliver agent approval result: %v", err)
	}
	if i.Type == discordgo.InteractionMessageComponent && i.Message != nil {
		// Preserve the original review and attachment, but retire its Apply button.
		if _, err := s.WebhookMessageEdit(i.AppID, i.Token, i.Message.ID, &discordgo.WebhookEdit{Components: &components}); err != nil {
			log.Printf("Could not mark agent preview as applied: %v", err)
		}
	}
}

func formatAgentPrice(v *float64) string {
	if v == nil {
		return "unset"
	}
	return fmt.Sprintf("%.2f", *v)
}

// applyAgentToken retains previews on failure and returns durable receipts on
// retries. Holding the mutex prevents simultaneous use of one in-memory preview;
// database transactions provide cross-process serialization and idempotency.
func (b *Bot) applyAgentToken(ctx context.Context, userID, token string) (int, error) {
	b.agentMu.Lock()
	defer b.agentMu.Unlock()
	receipt, found, err := b.dbClient.FindAppliedQueryBatch(ctx, token, userID)
	if err != nil {
		return 0, err
	}
	if found {
		return receipt.AppliedCount, nil
	}
	pending, ok := b.agentPending[token]
	if !ok || pending.UserID != userID || time.Now().After(pending.Expires) {
		return 0, fmt.Errorf("preview expired or not found; run /agentimport again")
	}
	receipt, err = b.dbClient.ApplyApprovedQueryBatch(ctx, query.ApprovedQueryBatch{Token: token, UserID: userID, Count: len(pending.Changes.Changes), ReversesToken: pending.UndoOf}, func(tx *query.Query) (string, error) {
		bot := &Bot{dbClient: tx}
		old, err := bot.checkAgentChanges(ctx, pending.Changes)
		if err != nil {
			return "", err
		}
		audit := agentAudit{Version: 1, Entries: []agentAuditEntry{}}
		for n, change := range pending.Changes.Changes {
			after, err := bot.applyAgentChange(ctx, change, old[n])
			if err != nil {
				return "", fmt.Errorf("change %d failed; entire batch rolled back: %w", n+1, err)
			}
			entry := agentAuditEntry{Operation: change.Operation, Rationale: change.Rationale}
			if change.Operation != "create" {
				before := old[n]
				entry.Before = &before
			}
			if change.Operation != "delete" {
				entry.After = &after
			}
			audit.Entries = append(audit.Entries, entry)
		}
		data, err := json.Marshal(audit)
		if err != nil {
			return "", err
		}
		return string(data), nil
	})
	if err != nil {
		return 0, err
	}
	delete(b.agentPending, token)
	return receipt.AppliedCount, nil
}
