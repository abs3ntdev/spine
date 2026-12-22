import type {
  AcquireStatusResponse,
  AdminHealthResponse,
  AdminJobsResponse,
  Annotation,
  AnnotationEdit,
  AuthStatusResponse,
  BookDetail,
  Bookmark,
  BooksListParams,
  BulkBooksRequest,
  CoverCandidate,
  CoverSearchResponse,
  Download,
  HardcoverBook,
  HardcoverImportStatusResponse,
  HardcoverStatusResponse,
  HardcoverWTRItem,
  MeResponse,
  MissingSeriesBook,
  MissingSeriesResponse,
  ProgressEvent,
  ProgressStatus,
  ProwlarrRelease,
  ReadingLog,
  ReadingProgress,
  ReadingSession,
  ReadingStatsSummary,
  ReplaceEPUBResponse,
  RiverJob,
  ScanCandidate,
  SeriesSummary,
  Shelf,
  SyncEvent,
  SyncActivity,
  UnlinkedKOSyncListResponse,
  UnlinkedKOSyncProgress,
  UpdateBookInput,
  User,
} from './types'

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers)
  if (init.body && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }

  const res = await fetch(path, {
    ...init,
    credentials: 'include',
    headers,
  })

  if (!res.ok) {
    let message = `Request failed (${res.status})`
    const contentType = res.headers.get('content-type') || ''
    try {
      if (contentType.includes('application/json')) {
        const data = (await res.json()) as { error?: string; message?: string }
        message = data.error || data.message || message
      } else {
        const text = await res.text()
        if (text.trim()) message = text.trim()
      }
    } catch {
      // Keep default status error message
    }
    throw new ApiError(res.status, message)
  }

  if (res.status === 204) {
    return undefined as T
  }

  const contentType = res.headers.get('content-type') || ''
  if (!contentType.includes('application/json')) {
    return undefined as T
  }

  return (await res.json()) as T
}

function buildQuery(params: Record<string, string | number | undefined | null>): string {
  const sp = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== '') {
      sp.set(k, String(v))
    }
  }
  const s = sp.toString()
  return s ? `?${s}` : ''
}

export const api = {
  // Auth
  authStatus: () => request<AuthStatusResponse>('/api/v1/auth/status'),

  setup: (body: { username: string; display_name: string; password: string }) =>
    request<{ user: User }>('/api/v1/auth/setup', {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  login: (body: { username: string; password: string }) =>
    request<{ user: User }>('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  logout: () =>
    request<void>('/api/v1/auth/logout', {
      method: 'POST',
    }),

  // Profile / Devices
  me: () => request<MeResponse>('/api/v1/me'),

  updateMe: (body: {
    display_name?: string
    password?: string
    kosync_password?: string
    hardcover_token?: string
  }) =>
    request<MeResponse>('/api/v1/me', {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),

  rotateOpdsToken: () =>
    request<MeResponse>('/api/v1/me/opds-token/rotate', {
      method: 'POST',
    }),

  hardcoverStatus: () => request<HardcoverStatusResponse>('/api/v1/me/hardcover/status'),

  importHardcoverStatus: () =>
    request<HardcoverImportStatusResponse>('/api/v1/me/hardcover/import-status', {
      method: 'POST',
    }),

  downloadKOPluginZip: async (kosyncPassword?: string): Promise<void> => {
    const trimmed = kosyncPassword?.trim()
    const res = await fetch('/api/v1/me/koplugin.zip', {
      method: trimmed ? 'POST' : 'GET',
      credentials: 'include',
      headers: trimmed ? { 'Content-Type': 'application/json' } : undefined,
      body: trimmed ? JSON.stringify({ kosync_password: trimmed }) : undefined,
    })

    if (!res.ok) {
      let message = `Download failed (${res.status})`
      const contentType = res.headers.get('content-type') || ''
      try {
        if (contentType.includes('application/json')) {
          const data = (await res.json()) as { error?: string; message?: string }
          message = data.error || data.message || message
        } else {
          const text = await res.text()
          if (text.trim()) message = text.trim()
        }
      } catch {
        // Keep default status error message
      }
      throw new ApiError(res.status, message)
    }

    const blob = await res.blob()
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = 'spine.koplugin.zip'
    document.body.appendChild(link)
    link.click()
    link.remove()
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  },

  // Unlinked KOSync Progress
  listUnlinkedKOSync: (): Promise<UnlinkedKOSyncListResponse> =>
    request<{ items?: UnlinkedKOSyncProgress[] | null }>('/api/v1/kosync/unlinked').then(
      (res) => ({
        items: res.items ?? [],
      }),
    ),

  linkUnlinkedKOSync: (hash: string, bookId: string) =>
    request<void>(`/api/v1/kosync/unlinked/${encodeURIComponent(hash)}/link`, {
      method: 'POST',
      body: JSON.stringify({ book_id: bookId }),
    }),

  deleteUnlinkedKOSync: (hash: string) =>
    request<void>(`/api/v1/kosync/unlinked/${encodeURIComponent(hash)}`, {
      method: 'DELETE',
    }),

  // Admin Users, Health & Jobs
  getAdminHealth: () => request<AdminHealthResponse>('/api/v1/admin/health'),

  listAdminJobs: (): Promise<AdminJobsResponse> =>
    request<{ jobs?: RiverJob[] | null }>('/api/v1/admin/jobs').then((res) => ({
      jobs: res.jobs ?? [],
    })),

  retryAdminJob: (id: number) =>
    request<void>(`/api/v1/admin/jobs/${id}/retry`, {
      method: 'POST',
    }),
  listUsers: () =>
    request<{ users: User[] } | User[]>('/api/v1/admin/users').then((res) =>
      Array.isArray(res) ? res : (res.users ?? []),
    ),

  createUser: (body: {
    username: string
    display_name: string
    password: string
    role?: string
  }) =>
    request<User>('/api/v1/admin/users', {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  deleteUser: (id: string) =>
    request<void>(`/api/v1/admin/users/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  // Books
  listBooks: (params: BooksListParams = {}) =>
    request<{ books?: BookDetail[] | null; items?: BookDetail[] | null; total?: number }>(
      `/api/v1/books${buildQuery({
        q: params.q,
        shelf_id: params.shelf_id,
        series: params.series,
        status: params.status,
        unmatched: params.unmatched ? 'true' : undefined,
        sort: params.sort,
        limit: params.limit,
        offset: params.offset,
      })}`,
    ).then((res) => ({
      books: res.books ?? res.items ?? [],
      total: res.total ?? 0,
    })),

  uploadBook: (data: {
    file: File
    hardcover_id?: number
    hardcover_edition_id?: number
    shelf_id?: string
  }) => {
    const fd = new FormData()
    fd.append('file', data.file)
    if (data.hardcover_id) fd.append('hardcover_id', String(data.hardcover_id))
    if (data.hardcover_edition_id) {
      fd.append('hardcover_edition_id', String(data.hardcover_edition_id))
    }
    if (data.shelf_id) fd.append('shelf_id', data.shelf_id)
    return request<BookDetail>('/api/v1/books/upload', {
      method: 'POST',
      body: fd,
    })
  },

  getBook: (id: string) => request<BookDetail>(`/api/v1/books/${encodeURIComponent(id)}`),

  updateBook: (id: string, body: UpdateBookInput) =>
    request<BookDetail>(`/api/v1/books/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),

  uploadBookCover: (bookId: string, file: File) => {
    const fd = new FormData()
    fd.append('file', file)
    return request<BookDetail>(`/api/v1/books/${encodeURIComponent(bookId)}/cover`, {
      method: 'POST',
      body: fd,
    })
  },

  searchBookCovers: (
    bookId: string,
    params: { q?: string; source?: string } = {},
  ): Promise<CoverSearchResponse> =>
    request<{ candidates?: CoverCandidate[] | null; errors?: string[] | null }>(
      `/api/v1/books/${encodeURIComponent(bookId)}/covers/search${buildQuery({
        q: params.q,
        source: params.source,
      })}`,
    ).then((res) => ({
      candidates: res.candidates ?? [],
      errors: res.errors ?? [],
    })),

  setBookCoverFromUrl: (bookId: string, url: string) =>
    request<BookDetail>(`/api/v1/books/${encodeURIComponent(bookId)}/cover/url`, {
      method: 'POST',
      body: JSON.stringify({ url }),
    }),

  replaceBookFile: (bookId: string, file: File) => {
    const fd = new FormData()
    fd.append('file', file)
    return request<ReplaceEPUBResponse>(`/api/v1/books/${encodeURIComponent(bookId)}/replace`, {
      method: 'POST',
      body: fd,
    })
  },

  deleteBook: (id: string) =>
    request<void>(`/api/v1/books/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  bulkBooks: (body: BulkBooksRequest) =>
    request<{ affected: number }>('/api/v1/books/bulk', {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  syncActivity: (): Promise<SyncActivity> => request('/api/v1/sync/activity'),

  listSyncEvents: (params: { book_id?: string; limit?: number } = {}): Promise<SyncEvent[]> =>
    request<{ events?: SyncEvent[] | null }>(
      `/api/v1/sync/events${buildQuery({
        book_id: params.book_id,
        limit: params.limit,
      })}`,
    ).then((res) => res.events ?? []),

  updateProgress: (
    bookId: string,
    body: { percentage: number; status?: ProgressStatus; force?: boolean },
  ) =>
    request<ReadingProgress>(`/api/v1/books/${encodeURIComponent(bookId)}/progress`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  getProgressEvents: (bookId: string) =>
    request<{ events: ProgressEvent[] | null }>(
      `/api/v1/books/${encodeURIComponent(bookId)}/progress/events`,
    ).then((res) => res.events ?? []),

  listBookAnnotations: (bookId: string) =>
    request<{ annotations?: Annotation[] | null } | Annotation[]>(
      `/api/v1/books/${encodeURIComponent(bookId)}/annotations`,
    ).then((res) => (Array.isArray(res) ? res : (res.annotations ?? []))),

  updateBookAnnotation: (bookId: string, annId: string, body: AnnotationEdit) =>
    request<Annotation>(
      `/api/v1/books/${encodeURIComponent(bookId)}/annotations/${encodeURIComponent(annId)}`,
      {
        method: 'PATCH',
        body: JSON.stringify(body),
      },
    ),

  deleteBookAnnotation: (bookId: string, annId: string) =>
    request<void>(
      `/api/v1/books/${encodeURIComponent(bookId)}/annotations/${encodeURIComponent(annId)}`,
      {
        method: 'DELETE',
      },
    ),

  listBookBookmarks: (bookId: string) =>
    request<{ bookmarks?: Bookmark[] | null } | Bookmark[]>(
      `/api/v1/books/${encodeURIComponent(bookId)}/bookmarks`,
    ).then((res) => (Array.isArray(res) ? res : (res.bookmarks ?? []))),

  deleteBookBookmark: (bookId: string, bmId: string) =>
    request<void>(
      `/api/v1/books/${encodeURIComponent(bookId)}/bookmarks/${encodeURIComponent(bmId)}`,
      {
        method: 'DELETE',
      },
    ),

  listBookSessions: (bookId: string) =>
    request<{ sessions?: ReadingSession[] | null; summary?: ReadingStatsSummary }>(
      `/api/v1/books/${encodeURIComponent(bookId)}/sessions`,
    ).then((res) => ({
      sessions: res.sessions ?? [],
      summary: res.summary ?? { total_seconds: 0, session_count: 0 },
    })),

  // Reading Log
  getReadingLog: (year?: number, timezone?: string) =>
    request<ReadingLog & { books?: ReadingLog['books'] | null }>(
      `/api/v1/reading-log${buildQuery({ year, timezone })}`,
    ).then((res) => ({
      ...res,
      books: res.books ?? [],
    })),

  // Series
  seriesRefreshCandidates: () =>
    request<{ books: { id: string; title: string }[] | null }>('/api/v1/series/refresh-candidates')
      .then((res) => res.books ?? []),

  listSeries: () =>
    request<{ series: SeriesSummary[] | null }>('/api/v1/series').then((res) => res.series ?? []),

  getMissingSeriesBooks: (name: string): Promise<MissingSeriesResponse> =>
    request<
      Omit<MissingSeriesResponse, 'missing'> & {
        missing?: MissingSeriesBook[] | null
      }
    >(`/api/v1/series/missing${buildQuery({ name })}`).then((res) => ({
      ...res,
      missing: (res.missing ?? []).map((item) => ({
        ...item,
        authors: item.authors ?? [],
      })),
    })),

  // Library Migration / Scan
  scanLibrary: (dir: string) =>
    request<{ candidates: ScanCandidate[] | null }>('/api/v1/library/scan', {
      method: 'POST',
      body: JSON.stringify({ dir }),
    }).then((res) => res.candidates ?? []),

  importScannedLibrary: (
    items: {
      path: string
      hardcover_id?: number
      hardcover_edition_id?: number
      shelf_id?: string
    }[],
  ) =>
    request<{ imported?: number; books?: BookDetail[]; errors?: string[] }>(
      '/api/v1/library/scan/import',
      {
        method: 'POST',
        body: JSON.stringify({ items }),
      },
    ),

  // Shelves
  listShelves: () =>
    request<{ shelves: Shelf[] } | Shelf[]>('/api/v1/shelves').then((res) =>
      Array.isArray(res) ? res : (res.shelves ?? []),
    ),

  createShelf: (body: { name: string; is_shared?: boolean }) =>
    request<Shelf>('/api/v1/shelves', {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  updateShelf: (id: string, body: { name?: string; is_shared?: boolean }) =>
    request<Shelf>(`/api/v1/shelves/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),

  deleteShelf: (id: string) =>
    request<void>(`/api/v1/shelves/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  addBookToShelf: (shelfId: string, bookId: string) =>
    request<void>(
      `/api/v1/shelves/${encodeURIComponent(shelfId)}/books/${encodeURIComponent(bookId)}`,
      { method: 'PUT' },
    ),

  removeBookFromShelf: (shelfId: string, bookId: string) =>
    request<void>(
      `/api/v1/shelves/${encodeURIComponent(shelfId)}/books/${encodeURIComponent(bookId)}`,
      { method: 'DELETE' },
    ),

  // Hardcover
  searchHardcover: (q: string) =>
    request<{ books: HardcoverBook[] | null }>(`/api/v1/hardcover/search${buildQuery({ q })}`).then(
      (res) => res.books ?? [],
    ),

  getHardcoverBook: (id: number) => request<HardcoverBook>(`/api/v1/hardcover/books/${id}`),

  getHardcoverWTR: () =>
    request<{ items: HardcoverWTRItem[] | null }>('/api/v1/hardcover/wtr').then(
      (res) => res.items ?? [],
    ),

  // Acquire (Prowlarr + qBittorrent)
  acquireStatus: () => request<AcquireStatusResponse>('/api/v1/acquire/status'),

  acquireSearch: (params: { q: string; hardcover_id?: number }) =>
    request<{ releases: ProwlarrRelease[] | null }>(
      `/api/v1/acquire/search${buildQuery({
        q: params.q,
        hardcover_id: params.hardcover_id,
      })}`,
    ).then((res) => res.releases ?? []),

  startDownload: (body: {
    release_title: string
    indexer_name: string
    prowlarr_guid: string
    download_url: string
    hardcover_id?: number
    hardcover_edition_id?: number
    hardcover_title?: string
    target_shelf_id?: string
  }) =>
    request<Download>('/api/v1/acquire/download', {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  listDownloads: () =>
    request<{ downloads: Download[] | null }>('/api/v1/acquire/downloads').then(
      (res) => res.downloads ?? [],
    ),

  importDownload: (
    downloadId: string,
    selections: {
      path: string
      hardcover_id?: number
      hardcover_edition_id?: number
      shelf_id?: string
    }[],
  ) =>
    request<Download>(`/api/v1/acquire/downloads/${encodeURIComponent(downloadId)}/import`, {
      method: 'POST',
      body: JSON.stringify({ selections }),
    }),

  deleteDownload: (downloadId: string) =>
    request<void>(`/api/v1/acquire/downloads/${encodeURIComponent(downloadId)}`, {
      method: 'DELETE',
    }),
}
