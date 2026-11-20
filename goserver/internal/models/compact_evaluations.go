package models

import "time"

// Counts are evaluation attempts, not distinct listings. A fixed 28-day window
// and 32 example slots per query bound rejection evidence independently of scans.
type QueryEvaluationDaily struct {
	QueryID         string      `gorm:"primaryKey;column:queryId"`
	Query           SearchQuery `gorm:"foreignKey:QueryID;constraint:OnDelete:CASCADE"`
	Day             string      `gorm:"primaryKey;column:day"`
	Reason          string      `gorm:"primaryKey;column:reason"`
	Attempts        int64       `gorm:"column:attempts"`
	LastEvaluatedAt time.Time   `gorm:"column:lastEvaluatedAt"`
}

func (QueryEvaluationDaily) TableName() string { return "QueryEvaluationDaily" }

type QueryEvaluationSample struct {
	QueryID         string      `gorm:"primaryKey;column:queryId"`
	Query           SearchQuery `gorm:"foreignKey:QueryID;constraint:OnDelete:CASCADE"`
	Slot            int         `gorm:"primaryKey;column:slot"`
	ListingID       string      `gorm:"column:listingId"`
	Listing         Listing     `gorm:"foreignKey:ListingID;constraint:OnDelete:CASCADE"`
	LastEvaluatedAt time.Time   `gorm:"column:lastEvaluatedAt"`
	Reason          string      `gorm:"column:reason"`
}

func (QueryEvaluationSample) TableName() string { return "QueryEvaluationSample" }
