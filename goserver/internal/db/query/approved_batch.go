package query

import (
	"context"
	"fmt"
	"time"

	"dealscanner/internal/models"
	"gorm.io/gorm"
)

// FindAppliedQueryBatch returns a receipt only to the user who approved it.
func (q *Query) FindAppliedQueryBatch(ctx context.Context, token, userID string) (models.AppliedQueryBatch, bool, error) {
	var receipt models.AppliedQueryBatch
	result := q.db.WithContext(ctx).Where("token = ? AND user_id = ?", token, userID).Limit(1).Find(&receipt)
	return receipt, result.Error == nil && result.RowsAffected == 1, result.Error
}

// ApprovedQueryBatch identifies an explicitly approved, user-bound operation.
type ApprovedQueryBatch struct {
	Token         string
	UserID        string
	Count         int
	ReversesToken string
}

// ApplyApprovedQueryBatch serializes SQLite writers before reading revisions.
// The callback must use tx, including fresh reads, so all writes and its receipt
// commit together. Failed callbacks roll back every change and can be retried.
func (q *Query) ApplyApprovedQueryBatch(ctx context.Context, approval ApprovedQueryBatch, apply func(tx *Query) (string, error)) (models.AppliedQueryBatch, error) {
	token, userID, count := approval.Token, approval.UserID, approval.Count
	var receipt models.AppliedQueryBatch
	if token == "" || userID == "" || count < 1 || count > 50 {
		return receipt, fmt.Errorf("invalid approved query batch")
	}
	err := q.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		// Both supported backends are SQLite/libSQL. A no-op write obtains the write
		// reservation before any reads; competing writes cannot slip between the
		// revision check and updates. No query or receipt row is changed by this SQL.
		if err := db.Exec("UPDATE applied_query_batches SET token = token WHERE 1 = 0").Error; err != nil {
			return err
		}
		tx := Use(db)
		existing, found, err := tx.FindAppliedQueryBatch(ctx, token, userID)
		if err != nil {
			return err
		}
		if found {
			receipt = existing
			return nil
		}
		if approval.ReversesToken != "" {
			original, found, err := tx.FindAppliedQueryBatch(ctx, approval.ReversesToken, userID)
			if err != nil {
				return err
			}
			if !found || original.AuditJSON == "" || original.RevertedBy != "" || original.ReversesToken != "" {
				return fmt.Errorf("receipt cannot be reversed or has already been reversed")
			}
		}
		audit, err := apply(tx)
		if err != nil {
			return err
		}
		receipt = models.AppliedQueryBatch{Token: token, UserID: userID, AppliedCount: count, AppliedAt: time.Now().UTC(), AuditJSON: audit, ReversesToken: approval.ReversesToken}
		if err := db.Create(&receipt).Error; err != nil {
			return err
		}
		if approval.ReversesToken != "" {
			result := db.Model(&models.AppliedQueryBatch{}).Where("token = ? AND user_id = ? AND reverted_by = ?", approval.ReversesToken, userID, "").Update("reverted_by", token)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return fmt.Errorf("original receipt changed; reversal rejected")
			}
		}
		return nil
	})
	// Mutation helpers invalidate before the outer commit. Invalidate again so
	// snapshots cached while the transaction was in progress are discarded.
	defaultSavedQueryCache.invalidate()
	return receipt, err
}
