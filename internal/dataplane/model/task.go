package model

import (
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

const ArchiveAdoptedLocal = "adopted_local"

type TaskSpec struct {
	Key          string `json:"key,omitempty"`
	SourceID     string `json:"source_id"`
	CollectionID string `json:"collection_id"`
	GranuleID    string `json:"granule_id"`
	AssetID      string `json:"asset_id"`
	Name         string `json:"name"`
	URL          string `json:"url"`
	AuthRef      string `json:"auth_ref,omitempty"`
	RelativeDir  string `json:"relative_dir"`
	Size         int64  `json:"size,omitempty"`
	ETag         string `json:"etag,omitempty"`
	MediaType    string `json:"media_type,omitempty"`
}

func (spec TaskSpec) ExcludedEarthCAREAsset() bool {
	return spec.SourceID == "earthcare" && sourceaccess.ExcludedEarthCAREAsset(spec.Name, spec.URL, spec.MediaType)
}

type Task struct {
	DownloadStartedAt  time.Time `json:"download_started_at,omitzero"`
	DownloadFinishedAt time.Time `json:"download_finished_at,omitzero"`
	ID                 int64     `json:"id"`
	TaskSpec
	State                     string    `json:"state"`
	Attempts                  int       `json:"attempts"`
	Missing404Count           int       `json:"missing_404_count,omitempty"`
	First404At                time.Time `json:"first_404_at,omitempty"`
	NextAttemptAt             time.Time `json:"next_attempt_at,omitempty"`
	ObservedSize              int64     `json:"observed_size,omitempty"`
	SHA256                    string    `json:"sha256,omitempty"`
	OfficialChecksumStatus    string    `json:"official_checksum_status,omitempty"`
	OfficialChecksumAlgorithm string    `json:"official_checksum_algorithm,omitempty"`
	OfficialChecksumValue     string    `json:"official_checksum_value,omitempty"`
	StagingPath               string    `json:"staging_path,omitempty"`
	ArchivePath               string    `json:"archive_path,omitempty"`
	LastError                 string    `json:"last_error,omitempty"`
	RequestedAt               time.Time `json:"requested_at"`
	StartedAt                 time.Time `json:"started_at,omitempty"`
	CompletedAt               time.Time `json:"completed_at,omitempty"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

type TaskStatus struct {
	State     string `json:"state"`
	LastError string `json:"last_error,omitempty"`
}

type ReservedCapacity struct {
	KnownBytes   int64 `json:"known_bytes"`
	UnsizedFiles int64 `json:"unsized_files"`
	Files        int64 `json:"files"`
}

type ArchiveProofQuery struct {
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	MtimeNS      int64  `json:"mtime_ns"`
	CollectionID string `json:"collection_id"`
	GranuleID    string `json:"granule_id"`
	AssetID      string `json:"asset_id"`
	URL          string `json:"url"`
}

type ProviderStatus struct {
	SourceID                   string         `json:"source_id"`
	Enabled                    bool           `json:"enabled"`
	MinimumTransferConcurrency int            `json:"minimum_transfer_concurrency"`
	InitialTransferConcurrency int            `json:"initial_transfer_concurrency"`
	TransferConcurrency        int            `json:"transfer_concurrency"`
	VerifyConcurrency          int            `json:"verify_concurrency"`
	RequestTimeout             string         `json:"request_timeout"`
	SegmentSizeBytes           int64          `json:"segment_size_bytes"`
	RecycleSlowSegments        bool           `json:"recycle_slow_segments"`
	LowThroughputProfile       string         `json:"low_throughput_profile"`
	LowThroughputEnabled       bool           `json:"low_throughput_enabled"`
	AdaptiveConcurrency        int            `json:"adaptive_concurrency"`
	ActiveTransfers            int            `json:"active_transfers"`
	BytesPerSecond             float64        `json:"bytes_per_second"`
	ArchiveCheckBytesPerSecond *float64       `json:"archive_check_bytes_per_second,omitempty"`
	AuthRef                    string         `json:"auth_ref,omitempty"`
	AuthConfigured             bool           `json:"auth_configured"`
	States                     map[string]int `json:"states"`
}
