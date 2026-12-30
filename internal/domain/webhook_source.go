package domain

import (
	"time"

	"github.com/google/uuid"
)

type WebhookSource struct {
	ID              uuid.UUID  `json:"id"`
	UserID          uuid.UUID  `json:"-"`
	SourceID        string     `json:"source_id"`
	Name            string     `json:"name"`
	IngestPath      string     `json:"ingest_path"`
	HasSecret       bool       `json:"has_secret"`
	SecretUpdatedAt *time.Time `json:"secret_updated_at"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}
