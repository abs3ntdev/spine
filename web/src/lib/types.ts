export type Role = 'admin' | 'member'
export type Variant = 'standard' | 'picco'
export type ProgressStatus = 'unread' | 'reading' | 'finished'
export type DownloadStatus =
  | 'queued'
  | 'downloading'
  | 'importing'
  | 'needs_review'
  | 'completed'
  | 'failed'

export interface User {
  id: string
  username: string
  display_name: string
  role: Role | string
  kosync_username: string
  opds_token?: string
  hardcover_connected: boolean
  hardcover_token_updated_at?: string | null
  created_at: string
  updated_at: string
}

export interface Author {
  name: string
  role?: string
  hardcover_id?: number | null
}

export interface Book {
  id: string
  hardcover_id?: number | null
  hardcover_edition_id?: number | null
  title: string
  sort_title: string
  authors: Author[] | null
  authors_text: string
  series_name?: string | null
  series_index?: number | null
  description: string
  tags: string[] | null
  isbn13?: string | null
  published_year?: number | null
  page_count?: number | null
  cover_path: string
  metadata_rev: number
  created_at: string
  updated_at: string
}

export interface BookFile {
  id: string
  book_id: string
  variant: Variant | string
  file_path: string
  file_name: string
  size_bytes: number
  sha256: string
  metadata_rev: number
  created_at: string
}

export interface BookHash {
  kosync_hash: string
  book_id: string
  kind: string
  variant: string
  metadata_rev: number
  created_at: string
}

export interface Shelf {
  id: string
  owner_user_id: string
  name: string
  slug: string
  is_shared: boolean
  book_count?: number
  created_at: string
}

export interface ReadingProgress {
  user_id: string
  book_id: string
  percentage: number
  progress_locator: string
  device: string
  device_id: string
  status: ProgressStatus | string
  started_at?: string | null
  finished_at?: string | null
  updated_at: string
}

export interface ProgressEvent {
  id: number
  user_id: string
  book_id?: string | null
  document_hash: string
  device: string
  device_id: string
  percentage: number
  progress_locator: string
  accepted: boolean
  reject_reason?: string
  created_at: string
}

export interface CandidateFile {
  path: string
  name: string
  size_bytes: number
  format?: string
}

export interface Download {
  id: string
  requested_by?: string | null
  hardcover_id?: number | null
  hardcover_edition_id?: number | null
  hardcover_title: string
  release_title: string
  indexer_name: string
  prowlarr_guid: string
  download_url: string
  qbit_hash: string
  target_shelf_id?: string | null
  status: DownloadStatus | string
  progress: number
  candidate_files: CandidateFile[] | null
  book_id?: string | null
  error_message?: string
  created_at: string
  updated_at: string
}

export interface BookDetail {
  book: Book
  files: BookFile[] | null
  reading_progress?: ReadingProgress | null
  shelf_ids: string[] | null
}

export interface HardcoverEdition {
  id: number
  title: string
  isbn13?: string
  pages?: number | null
  release_year?: number | null
  format?: string
  language?: string
  publisher?: string
  cover_url?: string
}

export interface HardcoverBook {
  id: number
  slug?: string
  title: string
  subtitle?: string
  authors: Author[] | null
  series_name?: string | null
  series_index?: number | null
  description?: string
  tags?: string[] | null
  isbn13?: string
  published_year?: number | null
  page_count?: number | null
  cover_url?: string
  default_edition_id?: number | null
  editions?: HardcoverEdition[] | null
  in_library: boolean
  library_book_id?: string | null
}

export interface HardcoverWTRItem {
  book: HardcoverBook
  edition_id?: number | null
  status_id: number
  added_at?: string | null
}

export interface ProwlarrRelease {
  guid: string
  title: string
  indexer_id: number
  indexer_name: string
  download_url: string
  magnet_url?: string
  info_url?: string
  size_bytes: number
  seeders: number
  leechers: number
  protocol: string
  format?: string
  info_hash?: string
  freeleech: boolean
  vip: boolean
  in_library: boolean
  published_at?: string | null
}

export interface ScanCandidate {
  path: string
  file_name: string
  size_bytes: number
  title: string
  authors: string[] | null
  isbn13?: string
  language?: string
  sha256?: string
  kosync_hash?: string
  already_imported: boolean
  book_id?: string | null
}

export interface SeriesSummary {
  name: string
  book_count: number
  finished_count: number
  cover_book_id?: string
}

export interface AuthStatusResponse {
  needs_setup: boolean
  user?: User | null
}

export interface MeResponse {
  user: User
  opds_url: string
  opds_picco_url: string
  kosync_url: string
}

export interface HardcoverStatusResponse {
  connected: boolean
  username?: string
  error?: string
}

export interface HardcoverImportStatusResponse {
  matched: number
  updated: number
  skipped: number
}

export interface UnlinkedKOSyncProgress {
  document_hash: string
  percentage: number
  progress_locator: string
  device: string
  device_id: string
  updated_at: string
}

export interface UnlinkedKOSyncListResponse {
  items: UnlinkedKOSyncProgress[]
}

export interface AdminHealthResponse {
  database: { ok: boolean; version?: string; error?: string }
  prowlarr: { configured: boolean; ok: boolean; error?: string }
  qbittorrent: { configured: boolean; ok: boolean; version?: string; error?: string }
  hardcover: { configured: boolean; ok: boolean; username?: string; error?: string }
}

export interface RiverJob {
  id: number
  kind: string
  state: string
  attempt: number
  max_attempts: number
  created_at: string
  attempted_at?: string | null
  finalized_at?: string | null
  errors?: string[] | null
}

export interface AdminJobsResponse {
  jobs: RiverJob[]
}

export interface AcquireStatusResponse {
  prowlarr_configured: boolean
  qbit_configured: boolean
}

export interface BooksListParams {
  q?: string
  shelf_id?: string
  series?: string
  status?: string
  sort?: string
  limit?: number
  offset?: number
}

export interface UpdateBookInput {
  title?: string
  authors?: Author[]
  series_name?: string | null
  series_index?: number | null
  description?: string
  tags?: string[]
  isbn13?: string | null
  published_year?: number | null
  page_count?: number | null
  hardcover_id?: number | null
  hardcover_edition_id?: number | null
  refresh_from_hardcover?: boolean
  cover_url?: string
}
