package model

import (
	"time"

	"github.com/google/uuid"
)

const (
	RoleAdmin  = "admin"
	RoleMember = "member"

	VariantStandard = "standard"
	VariantPicco    = "picco"

	HashKindPartialMD5  = "partial_md5"
	HashKindFilenameMD5 = "filename_md5"

	ProgressStatusUnread   = "unread"
	ProgressStatusReading  = "reading"
	ProgressStatusFinished = "finished"

	DownloadStatusQueued      = "queued"
	DownloadStatusDownloading = "downloading"
	DownloadStatusImporting   = "importing"
	DownloadStatusNeedsReview = "needs_review"
	DownloadStatusCompleted   = "completed"
	DownloadStatusFailed      = "failed"
)

// User represents a Spine account.
type User struct {
	ID                      uuid.UUID  `json:"id"`
	Username                string     `json:"username"`
	DisplayName             string     `json:"display_name"`
	PasswordHash            string     `json:"-"`
	Role                    string     `json:"role"`
	KOSyncUsername          string     `json:"kosync_username"`
	KOSyncKeyHash           string     `json:"-"`
	OPDSToken               string     `json:"opds_token,omitempty"`
	HardcoverTokenEnc       []byte     `json:"-"`
	HardcoverConnected      bool       `json:"hardcover_connected"`
	HardcoverTokenUpdatedAt *time.Time `json:"hardcover_token_updated_at,omitempty"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

// Author represents a book contributor stored in books.authors JSONB.
type Author struct {
	Name        string `json:"name"`
	Role        string `json:"role,omitempty"`
	HardcoverID *int64 `json:"hardcover_id,omitempty"`
}

// Book represents a catalog entry in the Spine library.
type Book struct {
	ID                 uuid.UUID `json:"id"`
	HardcoverID        *int64    `json:"hardcover_id,omitempty"`
	HardcoverEditionID *int64    `json:"hardcover_edition_id,omitempty"`
	Title              string    `json:"title"`
	SortTitle          string    `json:"sort_title"`
	Authors            []Author  `json:"authors"`
	AuthorsText        string    `json:"authors_text"`
	SeriesName         *string   `json:"series_name,omitempty"`
	SeriesIndex        *float64  `json:"series_index,omitempty"`
	Description        string    `json:"description"`
	Tags               []string  `json:"tags"`
	ISBN13             *string   `json:"isbn13,omitempty"`
	PublishedYear      *int      `json:"published_year,omitempty"`
	PageCount          *int      `json:"page_count,omitempty"`
	CoverPath          string    `json:"cover_path"`
	MetadataRev        int       `json:"metadata_rev"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// BookFile represents a stored ebook artifact (standard or picco variant) for a Book.
type BookFile struct {
	ID          uuid.UUID `json:"id"`
	BookID      uuid.UUID `json:"book_id"`
	Variant     string    `json:"variant"`
	FilePath    string    `json:"file_path"`
	FileName    string    `json:"file_name"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	MetadataRev int       `json:"metadata_rev"`
	CreatedAt   time.Time `json:"created_at"`
}

// BookHash maps a KOReader KOSync document hash to a Book.
type BookHash struct {
	KOSyncHash  string    `json:"kosync_hash"`
	BookID      uuid.UUID `json:"book_id"`
	Kind        string    `json:"kind"`
	Variant     string    `json:"variant"`
	MetadataRev int       `json:"metadata_rev"`
	CreatedAt   time.Time `json:"created_at"`
}

// Shelf represents a user-owned or shared collection of books.
type Shelf struct {
	ID          uuid.UUID `json:"id"`
	OwnerUserID uuid.UUID `json:"owner_user_id"`
	Name        string    `json:"name"`
	Slug        string    `json:"slug"`
	IsShared    bool      `json:"is_shared"`
	BookCount   int       `json:"book_count,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// ReadingProgress tracks a user's current reading state for a book.
type ReadingProgress struct {
	UserID          uuid.UUID  `json:"user_id"`
	BookID          uuid.UUID  `json:"book_id"`
	Percentage      float64    `json:"percentage"`
	ProgressLocator string     `json:"progress_locator"`
	Device          string     `json:"device"`
	DeviceID        string     `json:"device_id"`
	Status          string     `json:"status"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	FinishedAt      *time.Time `json:"finished_at,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// ProgressEvent is an audit record of an incoming KOSync progress update.
type ProgressEvent struct {
	ID              int64      `json:"id"`
	UserID          uuid.UUID  `json:"user_id"`
	BookID          *uuid.UUID `json:"book_id,omitempty"`
	DocumentHash    string     `json:"document_hash"`
	Device          string     `json:"device"`
	DeviceID        string     `json:"device_id"`
	Percentage      float64    `json:"percentage"`
	ProgressLocator string     `json:"progress_locator"`
	Accepted        bool       `json:"accepted"`
	RejectReason    string     `json:"reject_reason,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

// CandidateFile describes a candidate ebook file discovered inside a completed download.
type CandidateFile struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	Format    string `json:"format,omitempty"`
}

// Download represents an acquisition job tracked from Prowlarr/qBittorrent through import.
type Download struct {
	ID                 uuid.UUID       `json:"id"`
	RequestedBy        *uuid.UUID      `json:"requested_by,omitempty"`
	HardcoverID        *int64          `json:"hardcover_id,omitempty"`
	HardcoverEditionID *int64          `json:"hardcover_edition_id,omitempty"`
	HardcoverTitle     string          `json:"hardcover_title"`
	ReleaseTitle       string          `json:"release_title"`
	IndexerName        string          `json:"indexer_name"`
	ProwlarrGUID       string          `json:"prowlarr_guid"`
	DownloadURL        string          `json:"download_url"`
	QBitHash           string          `json:"qbit_hash"`
	TargetShelfID      *uuid.UUID      `json:"target_shelf_id,omitempty"`
	Status             string          `json:"status"`
	Progress           float64         `json:"progress"`
	CandidateFiles     []CandidateFile `json:"candidate_files"`
	BookID             *uuid.UUID      `json:"book_id,omitempty"`
	ErrorMessage       string          `json:"error_message,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

// BookDetail aggregates a book with its files, the requesting user's reading progress,
// and the shelf IDs containing the book for that user.
type BookDetail struct {
	Book            Book             `json:"book"`
	Files           []BookFile       `json:"files"`
	ReadingProgress *ReadingProgress `json:"reading_progress,omitempty"`
	ShelfIDs        []uuid.UUID      `json:"shelf_ids"`
}

// HardcoverEdition represents a specific edition returned by the Hardcover API.
type HardcoverEdition struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	ISBN13      string `json:"isbn13,omitempty"`
	Pages       *int   `json:"pages,omitempty"`
	ReleaseYear *int   `json:"release_year,omitempty"`
	Format      string `json:"format,omitempty"`
	Language    string `json:"language,omitempty"`
	Publisher   string `json:"publisher,omitempty"`
	CoverURL    string `json:"cover_url,omitempty"`
}

// HardcoverBook represents book metadata returned from the Hardcover GraphQL API.
type HardcoverBook struct {
	ID               int64              `json:"id"`
	Slug             string             `json:"slug,omitempty"`
	Title            string             `json:"title"`
	Subtitle         string             `json:"subtitle,omitempty"`
	Authors          []Author           `json:"authors"`
	SeriesName       *string            `json:"series_name,omitempty"`
	SeriesIndex      *float64           `json:"series_index,omitempty"`
	Description      string             `json:"description,omitempty"`
	Tags             []string           `json:"tags,omitempty"`
	ISBN13           string             `json:"isbn13,omitempty"`
	PublishedYear    *int               `json:"published_year,omitempty"`
	PageCount        *int               `json:"page_count,omitempty"`
	CoverURL         string             `json:"cover_url,omitempty"`
	DefaultEditionID *int64             `json:"default_edition_id,omitempty"`
	Editions         []HardcoverEdition `json:"editions,omitempty"`
	InLibrary        bool               `json:"in_library"`
	LibraryBookID    *uuid.UUID         `json:"library_book_id,omitempty"`
}

// HardcoverWTRItem represents an entry from a user's Hardcover Want-to-Read list.
type HardcoverWTRItem struct {
	Book      HardcoverBook `json:"book"`
	EditionID *int64        `json:"edition_id,omitempty"`
	StatusID  int           `json:"status_id"`
	AddedAt   *time.Time    `json:"added_at,omitempty"`
}

// ProwlarrRelease represents a search result from Prowlarr.
type ProwlarrRelease struct {
	GUID        string     `json:"guid"`
	Title       string     `json:"title"`
	IndexerID   int        `json:"indexer_id"`
	IndexerName string     `json:"indexer_name"`
	DownloadURL string     `json:"download_url"`
	MagnetURL   string     `json:"magnet_url,omitempty"`
	InfoURL     string     `json:"info_url,omitempty"`
	SizeBytes   int64      `json:"size_bytes"`
	Seeders     int        `json:"seeders"`
	Leechers    int        `json:"leechers"`
	Protocol    string     `json:"protocol"`
	Format      string     `json:"format,omitempty"`
	InfoHash    string     `json:"info_hash,omitempty"`
	Freeleech   bool       `json:"freeleech"`
	VIP         bool       `json:"vip"`
	InLibrary   bool       `json:"in_library"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
}

// ScanCandidate represents an ebook file found on disk during a library directory scan.
type ScanCandidate struct {
	Path            string     `json:"path"`
	FileName        string     `json:"file_name"`
	SizeBytes       int64      `json:"size_bytes"`
	Title           string     `json:"title"`
	Authors         []string   `json:"authors"`
	ISBN13          string     `json:"isbn13,omitempty"`
	Language        string     `json:"language,omitempty"`
	SHA256          string     `json:"sha256,omitempty"`
	KOSyncHash      string     `json:"kosync_hash,omitempty"`
	AlreadyImported bool       `json:"already_imported"`
	BookID          *uuid.UUID `json:"book_id,omitempty"`
}
