package models

import (
	_ "embed"
	"fmt"

	"gorm.io/gorm"
)

// The same SQL is used by the explicit repair tool. Deleting the source listing
// is the ownership seam: retention, explicit deletion and future callers all
// remove derived catalogue data in the same transaction. SearchDoc's existing
// delete trigger maintains FTS; live-job completion receipts remain untouched.
//
//go:embed sql/listing_catalog_cleanup.sql
var listingCatalogCleanupSQL string

//go:embed sql/compact_evaluations.sql
var compactEvaluationsSQL string

func migrateListingCatalogCleanup(db *gorm.DB) error {
	if err := db.Exec(listingCatalogCleanupSQL).Error; err != nil {
		return fmt.Errorf("install listing catalogue cleanup: %w", err)
	}
	if err := db.Exec(compactEvaluationsSQL).Error; err != nil {
		return fmt.Errorf("install compact evaluation storage: %w", err)
	}
	return nil
}
