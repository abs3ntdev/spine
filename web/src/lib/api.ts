import type {
  AcquireStatusResponse,
  AdminHealthResponse,
  AdminJobsResponse,
  AuthStatusResponse,
  BookDetail,
  BooksListParams,
  Download,
  HardcoverBook,
  HardcoverImportStatusResponse,
  HardcoverStatusResponse,
  HardcoverWTRItem,
  MeResponse,
  ProgressEvent,
  ProwlarrRelease,
  ReadingProgress,
  RiverJob,
  ScanCandidate,
  SeriesSummary,
  Shelf,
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

  deleteBook: (id: string) =>
    request<void>(`/api/v1/books/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  updateProgress: (
    bookId: string,
    body: { percentage: number; status?: string; force?: boolean },
  ) =>
    request<ReadingProgress>(`/api/v1/books/${encodeURIComponent(bookId)}/progress`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  getProgressEvents: (bookId: string) =>
    request<{ events: ProgressEvent[] | null }>(
      `/api/v1/books/${encodeURIComponent(bookId)}/progress/events`,
    ).then((res) => res.events ?? []),

  // Series
  listSeries: () =>
    request<{ series: SeriesSummary[] | null }>('/api/v1/series').then((res) => res.series ?? []),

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
