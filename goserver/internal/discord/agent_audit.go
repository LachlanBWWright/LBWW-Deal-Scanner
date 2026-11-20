package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"dealscanner/internal/db/query"
	"dealscanner/internal/models"
)

type agentAuditEntry struct {
	Operation string           `json:"operation"`
	Rationale string           `json:"rationale"`
	Before    *query.QueryItem `json:"before"`
	After     *query.QueryItem `json:"after"`
}
type agentAudit struct {
	Version int               `json:"version"`
	Entries []agentAuditEntry `json:"entries"`
}

func (b *Bot) prepareAgentUndo(ctx context.Context, receipt models.AppliedQueryBatch) (agentChanges, []query.QueryItem, error) {
	changes := agentChanges{Format: "dealscanner.query-changes", Version: 1, Changes: []agentChange{}}
	if receipt.RevertedBy != "" {
		return changes, nil, fmt.Errorf("already reversed by receipt %s", receipt.RevertedBy)
	}
	if receipt.ReversesToken != "" {
		return changes, nil, fmt.Errorf("undo receipts cannot themselves be undone")
	}
	if receipt.AuditJSON == "" {
		return changes, nil, fmt.Errorf("this older receipt has no before/after audit")
	}
	var audit agentAudit
	if err := decodeAgentObject([]byte(receipt.AuditJSON), &audit); err != nil {
		return changes, nil, fmt.Errorf("invalid audit record: %w", err)
	}
	if audit.Version != 1 || len(audit.Entries) != receipt.AppliedCount {
		return changes, nil, fmt.Errorf("incomplete audit record")
	}
	// Reverse order so renamed keys can be restored without collisions with later
	// changes from the original batch. Revisions are checked now and again at apply.
	for n := len(audit.Entries) - 1; n >= 0; n-- {
		entry := audit.Entries[n]
		if entry.After == nil {
			return changes, nil, fmt.Errorf("audit is missing the committed query")
		}
		revision, err := queryRevision(*entry.After)
		if err != nil {
			return changes, nil, err
		}
		change := agentChange{Operation: "delete", QueryID: entry.After.QueryId, Revision: revision, Query: agentInputFromItem(*entry.After), Rationale: "Undo receipt " + receipt.Token + ": " + entry.Rationale}
		if entry.Operation == "update" && entry.Before != nil {
			change.Operation = "update"
			change.Query = agentInputFromItem(*entry.Before)
		} else if entry.Operation != "create" {
			return changes, nil, fmt.Errorf("unsupported audit operation")
		}
		changes.Changes = append(changes.Changes, change)
	}
	current, err := b.checkAgentChanges(ctx, changes)
	return changes, current, err
}

func agentAuditReport(receipt models.AppliedQueryBatch) ([]byte, error) {
	var audit *agentAudit
	if receipt.AuditJSON != "" {
		var decoded agentAudit
		if err := decodeAgentObject([]byte(receipt.AuditJSON), &decoded); err != nil {
			return nil, err
		}
		audit = &decoded
	}
	return json.MarshalIndent(struct {
		Token         string      `json:"receipt"`
		UserID        string      `json:"userId"`
		AppliedAt     time.Time   `json:"appliedAt"`
		AppliedCount  int         `json:"appliedCount"`
		ReversesToken string      `json:"reversesReceipt,omitempty"`
		RevertedBy    string      `json:"revertedByReceipt,omitempty"`
		Audit         *agentAudit `json:"audit"`
	}{receipt.Token, receipt.UserID, receipt.AppliedAt, receipt.AppliedCount, receipt.ReversesToken, receipt.RevertedBy, audit}, "", "  ")
}
