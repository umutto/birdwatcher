package cli

import "time"

// CrawlState represents the lifecycle state of a crawl job.
type CrawlState string

// Crawl lifecycle states returned by the catalog API.
const (
	CrawlStatePending   CrawlState = "pending"
	CrawlStateRunning   CrawlState = "running"
	CrawlStateCompleted CrawlState = "completed"
	CrawlStateFailed    CrawlState = "failed"
	CrawlStateCancelled CrawlState = "cancelled"
)

// Crawl represents a crawl job and its aggregated sighting summary from the catalog API.
type Crawl struct {
	ID                 string     `json:"id"`
	TargetURL          string     `json:"target_url"`
	Title              *string    `json:"title"`
	State              CrawlState `json:"state"`
	PagesCrawledCount  int        `json:"pages_crawled_count"`
	ImagesScannedCount int        `json:"images_scanned_count"`
	TotalSightings     int        `json:"total_sightings"`
	UniqueSpeciesCount int        `json:"unique_species_count"`
	CreatedAt          time.Time  `json:"created_at"`
}

// IsActive reports whether the crawl is still in progress.
func (c Crawl) IsActive() bool {
	return c.State == CrawlStatePending || c.State == CrawlStateRunning
}
