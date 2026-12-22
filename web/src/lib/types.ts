export type Role = 'admin' | 'member'
export type Variant = 'standard' | 'picco'
export type ProgressStatus = 'unread' | 'reading' | 'on_hold' | 'finished'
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

export interface SeriesMembership {
  name: string
  position: number | null
  primary: boolean
  hardcover_id?: number
  identifier?: string
  featured?: boolean
}

export interface Book {
  id: string
  hardcover_id?: number | null
  hardcover_edition_id?: number | null
  title: string
  sort_title: string
  authors: Author[] | null
  authors_text: string
  series?: SeriesMembership[] | null
  series_name?: string | null
  series_index?: number | null
  description: string
  tags: string[] | null
  isbn13?: string | null
  published_year?: number | null
  page_count?: number | null
  cover_path: string
  locked_fields?: string[] | null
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
  status: ProgressStatus
  spine_index?: number | null
  char_offset?: number | null
  true_percentage?: number | null
  chapter_title?: string
  context_snippet?: string
  started_at?: string | null
  finished_at?: string | null
  updated_at: string
}

export interface Annotation {
  id: string
  user_id: string
  book_id?: string | null
  document_hash: string
  clipping_id: string
  revision: number
  version: number
  deleted: boolean
  spine: number
  start_page: number
  end_page: number
  pages: number
  start_word: number
  end_word: number
  words: number
  para?: number | null
  chapter: string
  text: string
  created_at_unix: number
  layout_signature: number
  start_offset?: number | null
  end_offset?: number | null
  ko_key?: string | null
  ko_datetime?: string | null
  ko_datetime_updated?: string | null
  pos0?: string
  pos1?: string
  drawer: string
  color: string
  note: string
  pageno?: number | null
  unanchored: boolean
  created_at: string
  updated_at: string
}

export interface AnnotationEdit {
  revision: number
  note?: string
  color?: string
}

export interface Bookmark {
  id: string
  user_id: string
  book_id?: string | null
  document_hash: string
  bookmark_id: string
  revision: number
  deleted: boolean
  xpath: string
  percentage: number
  summary: string
  si: number
  pc: number
  pp: number
  name: string
  vo?: number | null
  title: string
  ko_key?: string | null
  ko_datetime?: string | null
  created_at: string
  updated_at: string
}

export interface ReadingSession {
  id: string
  user_id: string
  book_id?: string | null
  document_hash: string
  session_id: string
  device_id: string
  started_at: string
  ended_at: string
  seconds: number
  utc_offset_minutes: number
  created_at: string
}

export interface DailyPages {
  date: string
  pages: number
  seconds: number
}

export interface ReadingStatsSummary {
  total_seconds: number
  session_count: number
  last_session_at?: string | null
  pages_read?: number | null
  page_seconds?: number | null
  daily_pages?: DailyPages[] | null
}

export interface ReplaceEPUBResponse {
  book: BookDetail
  reanchored_progress: number
  reanchored_annotations: number
  unanchored_annotations: number
}

export interface ReadingLogBook {
  finished_on: string
  book: Book
  reading_progress: ReadingProgress
  total_seconds: number
  session_count: number
}

export interface ReadingTotals {
  seconds: number
  sessions: number
  page_seconds: number
  pages: number
}

export interface ReadingDay extends ReadingTotals {
  date: string
  items: (ReadingTotals & { book_id?: string; title: string; device_id: string })[]
}

export interface ReadingAnalytics {
  today: string
  year: ReadingTotals
  months: ReadingTotals[]
  weeks: Record<string, ReadingTotals>
  days: ReadingDay[]
  devices: Record<string, ReadingTotals>
  records: {
    current_streak: number
    longest_streak: number
    best_day: string
    best_seconds: number
    most_pages_day: string
    most_pages: number
  }
  in_progress: {
    book_id: string
    title: string
    percentage: number
    seconds: number
    source: 'sessions' | 'page timers'
    remaining_seconds: number | null
  }[]
}

export interface ReadingLog {
  analytics: ReadingAnalytics
  year: number
  finished_count: number
  total_seconds: number
  total_sessions: number
  books: ReadingLogBook[]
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
  series?: SeriesMembership[] | null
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
  crosspoint_url?: string
  koreader_plugin_url?: string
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
  title_hint?: string
  authors_hint?: string
  suggested_book_id?: string | null
  suggested_book_title?: string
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
  status?: ProgressStatus
  unmatched?: boolean
  sort?: string
  limit?: number
  offset?: number
}

export interface UpdateBookInput {
  refresh_series_only?: boolean
  title?: string
  authors?: Author[]
  series?: SeriesMembership[]
  series_name?: string | null
  series_index?: number | null
  description?: string
  tags?: string[]
  isbn13?: string | null
  published_year?: number | null
  page_count?: number | null
  hardcover_id?: number | null
  hardcover_edition_id?: number | null
  locked_fields?: string[]
  refresh_from_hardcover?: boolean
  cover_url?: string
}

export interface CoverCandidate {
  url: string
  source: 'hardcover' | 'openlibrary' | string
  label: string
  title: string
  author: string
  edition_id?: number
}

export interface CoverSearchResponse {
  candidates: CoverCandidate[]
  errors: string[]
}

export interface SyncPosition {
  book_id: string | null
  book_title: string
  percentage: number
  at: string
  reason?: string
}

export interface SyncDevice {
  key: string
  name: string
  unidentified: boolean
  client: string
  version: string
  update_available: boolean
  last_contact: string
  last_sync: string | null
  position: SyncPosition | null
  rejections: SyncPosition[]
}

export interface EpubTransfer {
  id: number
  book_id: string | null
  book_title: string
  device_key: string
  source: 'OPDS' | 'KOReader'
  status: number
  response_bytes: number
  duration_us: number
  preparation_us: number
  range_requested: boolean
  range_start: number | null
  interrupted: boolean
  recorded_at: string
}

export interface SyncActivity {
  plugin_version: string
  devices: SyncDevice[]
  downloads: EpubTransfer[]
}

export interface SyncEvent {
  id: number
  book_id?: string | null
  book_title: string
  document_hash: string
  device: string
  device_id: string
  percentage: number
  progress_locator: string
  accepted: boolean
  reject_reason: string
  created_at: string
}

export interface BulkBooksRequest {
  book_ids: string[]
  action: 'add_to_shelf' | 'remove_from_shelf' | 'set_status' | 'delete'
  shelf_id?: string
  status?: ProgressStatus
}

export interface MissingSeriesBook {
  hardcover_id: number
  position?: number
  title: string
  authors: string[]
  release_year?: number
  pages?: number
  cover_url: string
}

export interface MissingSeriesResponse {
  series_name: string
  hardcover_series_id: number
  total_in_series: number
  owned_count: number
  missing: MissingSeriesBook[]
}
