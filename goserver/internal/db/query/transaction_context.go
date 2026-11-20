package query

import (
	"context"
	"gorm.io/gorm"
)

// TransactionContext carries cancellation through connection acquisition, BEGIN,
// statements and commit, rather than attaching it only to individual queries.
func (q *Query) TransactionContext(ctx context.Context, fn func(*Query) error) error {
	return q.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return fn(q.clone(tx)) })
}
