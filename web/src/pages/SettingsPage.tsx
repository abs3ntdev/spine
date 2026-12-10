import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertCircle,
  BookOpen,
  Check,
  CheckCircle2,
  Copy,
  Download,
  FolderInput,
  KeyRound,
  Link2,
  Loader2,
  RefreshCw,
  RotateCcw,
  Search,
  Shield,
  Sparkles,
  Tablet,
  Trash2,
  UserPlus,
  Users,
  X,
} from 'lucide-react'
import { HardcoverPicker, type HardcoverSelection } from '../components/HardcoverPicker'
import { Modal } from '../components/Modal'
import { api } from '../lib/api'
import {
  formatAuthors,
  formatBytes,
  formatDateTime,
  formatPercent,
  formatRelativeTime,
} from '../lib/format'
import type {
  BookDetail,
  HardcoverImportStatusResponse,
  RiverJob,
  ScanCandidate,
  UnlinkedKOSyncProgress,
  User,
} from '../lib/types'

interface SettingsPageProps {
  user: User
}

export function SettingsPage({ user }: SettingsPageProps) {
  const qc = useQueryClient()
  const isAdmin = user.role === 'admin'

  // Queries
  const meQuery = useQuery({
    queryKey: ['me'],
    queryFn: api.me,
  })

  const hcStatusQuery = useQuery({
    queryKey: ['me', 'hardcover', 'status'],
    queryFn: api.hardcoverStatus,
  })

  const shelvesQuery = useQuery({
    queryKey: ['shelves'],
    queryFn: api.listShelves,
  })

  const usersQuery = useQuery({
    queryKey: ['admin', 'users'],
    queryFn: api.listUsers,
    enabled: isAdmin,
  })

  const unlinkedQuery = useQuery({
    queryKey: ['kosync', 'unlinked'],
    queryFn: api.listUnlinkedKOSync,
  })

  const unlinkedItems = unlinkedQuery.data?.items ?? []

  const libraryBooksQuery = useQuery({
    queryKey: ['books', 'link-options'],
    queryFn: () => api.listBooks({ limit: 500 }),
    enabled: unlinkedItems.length > 0,
  })

  const adminHealthQuery = useQuery({
    queryKey: ['admin', 'health'],
    queryFn: api.getAdminHealth,
    enabled: isAdmin,
  })

  const adminJobsQuery = useQuery({
    queryKey: ['admin', 'jobs'],
    queryFn: api.listAdminJobs,
    enabled: isAdmin,
  })

  // Device sync password form
  const [kosyncPassword, setKosyncPassword] = useState('')
  const [kosyncSaved, setKosyncSaved] = useState(false)

  // spine.koplugin download optional pre-baked password
  const [kopluginPassword, setKopluginPassword] = useState('')

  // Unlinked sideload progress feedback
  const [unlinkedBanner, setUnlinkedBanner] = useState<string | null>(null)

  // Profile form
  const [displayName, setDisplayName] = useState(user.display_name)
  const [newPassword, setNewPassword] = useState('')
  const [profileSaved, setProfileSaved] = useState(false)

  // Hardcover token & status import
  const [hcToken, setHcToken] = useState('')
  const [hcSaved, setHcSaved] = useState(false)
  const [hcImportResult, setHcImportResult] = useState<HardcoverImportStatusResponse | null>(null)

  // Library scan / migration
  const [scanDir, setScanDir] = useState('')
  const [candidates, setCandidates] = useState<ScanCandidate[] | null>(null)
  const [selectedPaths, setSelectedPaths] = useState<Record<string, boolean>>({})
  const [matchedHardcover, setMatchedHardcover] = useState<Record<string, HardcoverSelection>>({})
  const [matchingCandidate, setMatchingCandidate] = useState<ScanCandidate | null>(null)
  const [importShelfId, setImportShelfId] = useState('')
  const [importSummary, setImportSummary] = useState<string | null>(null)

  // Admin create user form
  const [newUserUsername, setNewUserUsername] = useState('')
  const [newUserDisplay, setNewUserDisplay] = useState('')
  const [newUserPassword, setNewUserPassword] = useState('')
  const [newUserRole, setNewUserRole] = useState<'member' | 'admin'>('member')

  const updateKosyncMutation = useMutation({
    mutationFn: () => api.updateMe({ kosync_password: kosyncPassword }),
    onSuccess: () => {
      setKosyncPassword('')
      setKosyncSaved(true)
      window.setTimeout(() => setKosyncSaved(false), 3000)
    },
  })

  const downloadPluginMutation = useMutation({
    mutationFn: () => api.downloadKOPluginZip(kopluginPassword || undefined),
    onSuccess: () => {
      setKopluginPassword('')
    },
  })

  const updateProfileMutation = useMutation({
    mutationFn: () =>
      api.updateMe({
        display_name: displayName.trim() || undefined,
        password: newPassword || undefined,
      }),
    onSuccess: () => {
      setNewPassword('')
      setProfileSaved(true)
      void qc.invalidateQueries({ queryKey: ['me'] })
      void qc.invalidateQueries({ queryKey: ['auth', 'status'] })
      window.setTimeout(() => setProfileSaved(false), 3000)
    },
  })

  const rotateOpdsMutation = useMutation({
    mutationFn: api.rotateOpdsToken,
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['me'] })
    },
  })

  const updateHardcoverMutation = useMutation({
    mutationFn: () => api.updateMe({ hardcover_token: hcToken.trim() }),
    onSuccess: () => {
      setHcToken('')
      setHcSaved(true)
      void qc.invalidateQueries({ queryKey: ['me'] })
      void qc.invalidateQueries({ queryKey: ['me', 'hardcover', 'status'] })
      void qc.invalidateQueries({ queryKey: ['hardcover', 'wtr'] })
      void qc.invalidateQueries({ queryKey: ['admin', 'health'] })
      window.setTimeout(() => setHcSaved(false), 3000)
    },
  })

  const importHardcoverStatusMutation = useMutation({
    mutationFn: api.importHardcoverStatus,
    onSuccess: (res) => {
      setHcImportResult(res)
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
      void qc.invalidateQueries({ queryKey: ['book'] })
    },
  })

  const linkUnlinkedMutation = useMutation({
    mutationFn: ({ hash, bookId }: { hash: string; bookId: string }) =>
      api.linkUnlinkedKOSync(hash, bookId),
    onSuccess: () => {
      setUnlinkedBanner('Linked sideloaded progress to your library volume.')
      void qc.invalidateQueries({ queryKey: ['kosync', 'unlinked'] })
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
      void qc.invalidateQueries({ queryKey: ['book'] })
    },
  })

  const deleteUnlinkedMutation = useMutation({
    mutationFn: (hash: string) => api.deleteUnlinkedKOSync(hash),
    onSuccess: () => {
      setUnlinkedBanner(null)
      void qc.invalidateQueries({ queryKey: ['kosync', 'unlinked'] })
    },
  })

  const retryJobMutation = useMutation({
    mutationFn: (id: number) => api.retryAdminJob(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['admin', 'jobs'] })
    },
  })

  const scanMutation = useMutation({
    mutationFn: () => api.scanLibrary(scanDir.trim()),
    onSuccess: (found) => {
      setCandidates(found)
      setImportSummary(null)
      const initial: Record<string, boolean> = {}
      const validPaths = new Set<string>()
      for (const c of found) {
        if (!c.already_imported) {
          initial[c.path] = true
          validPaths.add(c.path)
        }
      }
      setSelectedPaths(initial)
      setMatchedHardcover((prev) => {
        const next: Record<string, HardcoverSelection> = {}
        for (const [path, sel] of Object.entries(prev)) {
          if (validPaths.has(path)) {
            next[path] = sel
          }
        }
        return next
      })
    },
  })

  const bulkImportMutation = useMutation({
    mutationFn: () => {
      const items = (candidates ?? [])
        .filter((c) => !c.already_imported && selectedPaths[c.path])
        .map((c) => {
          const hc = matchedHardcover[c.path]
          return {
            path: c.path,
            hardcover_id: hc?.book.id,
            hardcover_edition_id: hc?.edition?.id,
            shelf_id: importShelfId || undefined,
          }
        })
      return api.importScannedLibrary(items)
    },
    onSuccess: (res) => {
      const count = res?.imported ?? res?.books?.length ?? selectedCount
      setImportSummary(`Imported ${count} ${count === 1 ? 'book' : 'books'} into your library.`)
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      // Refresh scan results to mark imported books
      if (scanDir.trim()) {
        scanMutation.mutate()
      }
    },
  })

  const createUserMutation = useMutation({
    mutationFn: () =>
      api.createUser({
        username: newUserUsername.trim(),
        display_name: newUserDisplay.trim() || newUserUsername.trim(),
        password: newUserPassword,
        role: newUserRole,
      }),
    onSuccess: () => {
      setNewUserUsername('')
      setNewUserDisplay('')
      setNewUserPassword('')
      setNewUserRole('member')
      void qc.invalidateQueries({ queryKey: ['admin', 'users'] })
    },
  })

  const deleteUserMutation = useMutation({
    mutationFn: (id: string) => api.deleteUser(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['admin', 'users'] })
    },
  })

  const me = meQuery.data
  const shelves = shelvesQuery.data ?? []
  const libraryBooks = libraryBooksQuery.data?.books ?? []
  const adminJobs = adminJobsQuery.data?.jobs ?? []
  const hardcoverConnected = Boolean(
    hcStatusQuery.isSuccess ? hcStatusQuery.data.connected : me?.user.hardcover_connected,
  )
  const importableCandidates = (candidates ?? []).filter((c) => !c.already_imported)
  const selectedCount = importableCandidates.filter((c) => selectedPaths[c.path]).length

  const handleScan = (e: FormEvent) => {
    e.preventDefault()
    if (!scanDir.trim()) return
    scanMutation.mutate()
  }

  return (
    <div className="space-y-10 max-w-4xl">
      <header className="border-b border-rule pb-5 space-y-1">
        <h1 className="font-serif text-3xl sm:text-4xl font-medium tracking-[-0.02em] text-ink">
          Settings
        </h1>
        <p className="text-sm text-ink-muted">
          Configure e-ink reader sync, OPDS feeds, Hardcover metadata, and library migration.
        </p>
      </header>

      {/* 1. DEVICES & SYNC */}
      <section className="space-y-5">
        <div className="flex flex-wrap items-baseline justify-between gap-3">
          <div>
            <h2 className="font-serif text-2xl font-medium text-ink">Devices & sync</h2>
            <p className="text-sm text-ink-muted">
              Copy these credentials directly into KOReader or CrossPoint to sync reading progress
              and browse your catalog over OPDS.
            </p>
          </div>
          <button
            type="button"
            disabled={rotateOpdsMutation.isPending}
            onClick={() => {
              if (
                window.confirm(
                  'Rotate your OPDS token? Existing OPDS URLs on your devices will need to be updated.',
                )
              ) {
                rotateOpdsMutation.mutate()
              }
            }}
            className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink-muted hover:border-rule-strong hover:text-ink transition-colors cursor-pointer"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${rotateOpdsMutation.isPending ? 'animate-spin' : ''}`} />
            Rotate OPDS token
          </button>
        </div>

        <div className="grid gap-5 md:grid-cols-2">
          {/* KOReader Card */}
          <div className="rounded-lg border border-rule bg-card p-5 space-y-4 flex flex-col justify-between">
            <div className="space-y-4">
              <div className="flex items-start gap-3">
                <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-md bg-cloth-soft text-cloth">
                  <BookOpen className="h-4 w-4" />
                </div>
                <div className="space-y-1.5 min-w-0">
                  <div>
                    <h3 className="font-serif text-lg font-medium text-ink">KOReader</h3>
                    <p className="text-xs text-ink-muted">Kobo Libra Colour & full-color readers</p>
                  </div>
                  <div className="flex flex-wrap gap-1">
                    {(['Progress', 'Highlights · Bookmarks', 'Sessions'] as const).map((cap) => (
                      <span
                        key={cap}
                        className="rounded-full border border-rule bg-surface px-2 py-0.5 text-[10px] font-medium text-ink-muted"
                      >
                        {cap}
                      </span>
                    ))}
                    <span className="rounded-full border border-cloth/30 bg-cloth-soft px-2 py-0.5 text-[10px] font-medium text-cloth">
                      Shelf Sync · Library
                    </span>
                  </div>
                </div>
              </div>

              {/* Primary all-in-one spine.koplugin Download Box */}
              <div className="rounded-md border border-cloth/25 bg-paper p-3.5 space-y-2.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono text-xs font-medium text-ink">spine.koplugin</span>
                  <span className="rounded-full bg-cloth-soft px-2 py-0.5 text-[10px] font-medium text-cloth">
                    All-in-one setup
                  </span>
                </div>
                <p className="text-[11px] leading-relaxed text-ink-muted">
                  Unzip into <code className="font-mono text-ink">koreader/plugins/</code> on your
                  Kobo and restart KOReader. Handles 2-way progress, highlights/bookmarks, and
                  reading sessions sync, automatic shelf sync (
                  <code className="font-mono text-ink">Kobo</code> shelf) to your Kobo, and
                  in-plugin library browsing &amp; downloading.
                </p>
                <input
                  type="password"
                  value={kopluginPassword}
                  onChange={(e) => setKopluginPassword(e.target.value)}
                  placeholder="Optional sync password to pre-bake credentials"
                  aria-label="Optional KOSync password for plugin"
                  className="w-full rounded-md border border-rule bg-card px-2.5 py-1.5 text-xs text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                />
                <button
                  type="button"
                  disabled={downloadPluginMutation.isPending}
                  onClick={() => downloadPluginMutation.mutate()}
                  className="flex w-full items-center justify-center gap-1.5 rounded-md bg-cloth px-3 py-2 text-xs font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
                >
                  {downloadPluginMutation.isPending ? (
                    <>
                      <Loader2 className="h-3.5 w-3.5 animate-spin" />
                      Preparing plugin...
                    </>
                  ) : (
                    <>
                      <Download className="h-3.5 w-3.5" />
                      Download spine.koplugin.zip
                    </>
                  )}
                </button>
                {downloadPluginMutation.isError && (
                  <p className="text-[11px] text-wax">{downloadPluginMutation.error.message}</p>
                )}
              </div>
            </div>

            <div className="border-t border-rule pt-4 space-y-3">
              <p className="text-[11px] font-medium uppercase tracking-[0.06em] text-ink-faint">
                Manual reference
              </p>
              <CopyField label="KOSync Server URL" value={me?.kosync_url ?? ''} />
              <CopyField
                label="Sync Username"
                value={me?.user.kosync_username ?? user.kosync_username}
              />
              <CopyField label="OPDS Standard Catalog URL" value={me?.opds_url ?? ''} />
            </div>
          </div>

          {/* CrossPoint Card (Native v2) */}
          <div className="rounded-lg border border-rule bg-card p-5 space-y-4">
            <div className="flex items-start gap-3">
              <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-md bg-gilt-soft text-gilt">
                <Tablet className="h-4 w-4" />
              </div>
              <div className="space-y-1.5 min-w-0">
                <div>
                  <h3 className="font-serif text-lg font-medium text-ink">CrossPoint</h3>
                  <p className="text-xs text-ink-muted">BOOX Picco & compact e-ink readers</p>
                </div>
                <div className="flex flex-wrap gap-1">
                  {(['Rich Progress', 'Clippings', 'Bookmarks'] as const).map((cap) => (
                    <span
                      key={cap}
                      className="rounded-full border border-rule bg-surface px-2 py-0.5 text-[10px] font-medium text-ink-muted"
                    >
                      {cap}
                    </span>
                  ))}
                  <span className="rounded-full border border-gilt/30 bg-gilt-soft px-2 py-0.5 text-[10px] font-medium text-gilt">
                    Sessions · v2
                  </span>
                </div>
              </div>
            </div>

            <div className="space-y-3">
              <CopyField
                label="CrossPoint Sync Server URL"
                value={me?.crosspoint_url || me?.kosync_url || ''}
              />
              <CopyField
                label="Sync Username"
                value={me?.user.kosync_username ?? user.kosync_username}
              />
              <CopyField
                label="OPDS Picco-Optimized URL"
                value={me?.opds_picco_url ?? ''}
                hint="Serves lightweight Picco EPUB variants with resized covers"
              />
            </div>
          </div>
        </div>

        {/* Device Sync Password Form */}
        <form
          onSubmit={(e) => {
            e.preventDefault()
            if (!kosyncPassword) return
            updateKosyncMutation.mutate()
          }}
          className="rounded-lg border border-rule bg-card p-5 space-y-3"
        >
          <div className="flex items-center gap-2">
            <KeyRound className="h-4 w-4 text-cloth" />
            <h3 className="text-sm font-medium text-ink">Device sync password (KOSync)</h3>
          </div>
          <p className="text-xs text-ink-muted">
            Separate from your web login password. Used by spine.koplugin on KOReader (pre-baked on
            download or configured in plugin settings) and CrossPoint sync settings.
          </p>
          <div className="flex flex-col sm:flex-row gap-2.5 pt-1">
            <input
              type="password"
              value={kosyncPassword}
              onChange={(e) => setKosyncPassword(e.target.value)}
              placeholder="Set or update device sync password..."
              className="flex-1 rounded-md border border-rule bg-paper px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
            />
            <button
              type="submit"
              disabled={!kosyncPassword || updateKosyncMutation.isPending}
              className="inline-flex items-center justify-center gap-1.5 rounded-md bg-cloth px-4 py-2 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
            >
              {updateKosyncMutation.isPending ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : kosyncSaved ? (
                <>
                  <Check className="h-4 w-4" />
                  Saved
                </>
              ) : (
                'Update sync password'
              )}
            </button>
          </div>
          {updateKosyncMutation.isError && (
            <p className="text-xs text-wax">{updateKosyncMutation.error.message}</p>
          )}
        </form>
      </section>

      {/* 1B. UNLINKED SIDELOAD PROGRESS */}
      <section className="space-y-4 border-t border-rule pt-8">
        <div className="flex flex-wrap items-baseline justify-between gap-3">
          <div>
            <div className="flex items-center gap-2">
              <h2 className="font-serif text-2xl font-medium text-ink">
                Unlinked sideload progress
              </h2>
              {unlinkedItems.length > 0 && (
                <span className="rounded-full bg-gilt-soft px-2.5 py-0.5 font-mono text-xs font-medium text-gilt tabular-nums">
                  {unlinkedItems.length}
                </span>
              )}
            </div>
            <p className="text-sm text-ink-muted">
              Reading progress synced from sideloaded EPUBs whose file hash isn’t matched to a Spine
              volume yet.
            </p>
          </div>
          <button
            type="button"
            disabled={unlinkedQuery.isFetching}
            onClick={() => void unlinkedQuery.refetch()}
            className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink-muted hover:border-rule-strong hover:text-ink transition-colors cursor-pointer"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${unlinkedQuery.isFetching ? 'animate-spin' : ''}`} />
            Refresh
          </button>
        </div>

        {unlinkedBanner && (
          <p className="rounded-md border border-cloth/30 bg-cloth-soft px-3.5 py-2.5 text-sm text-cloth">
            {unlinkedBanner}
          </p>
        )}

        {(linkUnlinkedMutation.isError || deleteUnlinkedMutation.isError || unlinkedQuery.isError) && (
          <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
            {linkUnlinkedMutation.error?.message ||
              deleteUnlinkedMutation.error?.message ||
              unlinkedQuery.error?.message}
          </p>
        )}

        {unlinkedQuery.isLoading ? (
          <div className="rounded-lg border border-rule bg-card p-5 text-sm text-ink-muted flex items-center gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Checking unlinked sideload progress...
          </div>
        ) : unlinkedItems.length === 0 ? (
          <div className="rounded-lg border border-rule bg-card px-5 py-4 text-sm text-ink-muted">
            No unlinked progress yet. Sideloaded books synced from KOReader or CrossPoint appear
            here automatically so you can link them to a book in your library.
          </div>
        ) : (
          <div className="rounded-lg border border-rule bg-card divide-y divide-rule">
            {unlinkedItems.map((item) => (
              <UnlinkedKOSyncRow
                key={item.document_hash}
                item={item}
                books={libraryBooks}
                booksLoading={libraryBooksQuery.isLoading}
                linking={
                  linkUnlinkedMutation.isPending &&
                  linkUnlinkedMutation.variables?.hash === item.document_hash
                }
                deleting={
                  deleteUnlinkedMutation.isPending &&
                  deleteUnlinkedMutation.variables === item.document_hash
                }
                onLink={(bookId) =>
                  linkUnlinkedMutation.mutate({ hash: item.document_hash, bookId })
                }
                onDelete={() => deleteUnlinkedMutation.mutate(item.document_hash)}
              />
            ))}
          </div>
        )}
      </section>

      {/* 2. HARDCOVER INTEGRATION */}
      <section className="space-y-4 border-t border-rule pt-8">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="font-serif text-2xl font-medium text-ink">Hardcover integration</h2>
            <p className="text-sm text-ink-muted">
              Connect your personal Hardcover API token for edition matching and Want to Read sync.
            </p>
          </div>

          <div className="flex items-center gap-2">
            {hcStatusQuery.isFetching ? (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-surface px-3 py-1 text-xs text-ink-muted">
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                Checking...
              </span>
            ) : hcStatusQuery.data?.connected ? (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-cloth-soft px-3 py-1 text-xs font-medium text-cloth">
                <CheckCircle2 className="h-3.5 w-3.5" />
                Connected{hcStatusQuery.data.username ? ` as @${hcStatusQuery.data.username}` : ''}
              </span>
            ) : (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-surface border border-rule px-3 py-1 text-xs text-ink-muted">
                <AlertCircle className="h-3.5 w-3.5 text-ink-faint" />
                Not connected
              </span>
            )}
            <button
              type="button"
              onClick={() => void hcStatusQuery.refetch()}
              className="rounded-md border border-rule bg-card px-2.5 py-1 text-xs font-medium text-ink-muted hover:text-ink cursor-pointer"
            >
              Test
            </button>
          </div>
        </div>

        <div className="rounded-lg border border-rule bg-card p-5 space-y-5">
          <form
            onSubmit={(e) => {
              e.preventDefault()
              if (!hcToken.trim()) return
              updateHardcoverMutation.mutate()
            }}
            className="space-y-3"
          >
            <label
              className="flex items-center gap-2 text-sm font-medium text-ink"
              htmlFor="hc-token"
            >
              <Sparkles className="h-4 w-4 text-cloth" />
              Personal Hardcover API token
            </label>
            <p className="text-xs text-ink-muted">
              Stored encrypted at rest (AES-256-GCM). Copy the Bearer token from your Hardcover
              account API settings.
            </p>
            <div className="flex flex-col sm:flex-row gap-2.5">
              <input
                id="hc-token"
                type="password"
                value={hcToken}
                onChange={(e) => setHcToken(e.target.value)}
                placeholder={
                  me?.user.hardcover_connected
                    ? 'Token saved — paste a new token to replace it'
                    : 'Paste your Hardcover API token...'
                }
                className="flex-1 rounded-md border border-rule bg-paper px-3 py-2 font-mono text-xs text-ink placeholder:font-sans placeholder:text-sm placeholder:text-ink-faint focus:border-cloth focus:outline-none"
              />
              <button
                type="submit"
                disabled={!hcToken.trim() || updateHardcoverMutation.isPending}
                className="inline-flex items-center justify-center gap-1.5 rounded-md bg-cloth px-4 py-2 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                {updateHardcoverMutation.isPending ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : hcSaved ? (
                  <>
                    <Check className="h-4 w-4" />
                    Saved
                  </>
                ) : (
                  'Save token'
                )}
              </button>
            </div>
            {hcStatusQuery.data?.error && !hcStatusQuery.data.connected && (
              <p className="text-xs text-wax">{hcStatusQuery.data.error}</p>
            )}
            {updateHardcoverMutation.isError && (
              <p className="text-xs text-wax">{updateHardcoverMutation.error.message}</p>
            )}
          </form>

          <div className="border-t border-rule pt-4 space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h3 className="text-sm font-medium text-ink">Import reading status</h3>
                <p className="text-xs text-ink-muted">
                  Pull Currently Reading and Finished statuses from Hardcover for matched books in
                  your library without overwriting active device progress.
                </p>
              </div>
              <button
                type="button"
                disabled={!hardcoverConnected || importHardcoverStatusMutation.isPending}
                onClick={() => importHardcoverStatusMutation.mutate()}
                className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-paper px-3.5 py-2 text-xs font-medium text-ink hover:border-cloth hover:text-cloth disabled:opacity-50 transition-colors cursor-pointer shrink-0"
              >
                {importHardcoverStatusMutation.isPending ? (
                  <>
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    Importing...
                  </>
                ) : (
                  <>
                    <Download className="h-3.5 w-3.5" />
                    Import Reading Status
                  </>
                )}
              </button>
            </div>

            {hcImportResult && (
              <div className="flex items-center gap-2 rounded-md border border-cloth/30 bg-cloth-soft px-3.5 py-2.5 text-sm text-cloth">
                <CheckCircle2 className="h-4 w-4 shrink-0" />
                <span>
                  {hcImportResult.matched === 0
                    ? 'Matched 0 books — no Hardcover reading statuses matched volumes in your library.'
                    : `Matched ${hcImportResult.matched} ${hcImportResult.matched === 1 ? 'book' : 'books'} — updated ${hcImportResult.updated}, skipped ${hcImportResult.skipped} already in progress`}
                </span>
              </div>
            )}

            {importHardcoverStatusMutation.isError && (
              <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-xs text-wax">
                {importHardcoverStatusMutation.error.message}
              </p>
            )}
          </div>
        </div>
      </section>

      {/* 3. IMPORT EXISTING LIBRARY (BOOKORBIT MIGRATION) */}
      <section className="space-y-4 border-t border-rule pt-8">
        <div>
          <h2 className="font-serif text-2xl font-medium text-ink">
            Import existing library
          </h2>
          <p className="text-sm text-ink-muted">
            Migrate books from an existing BookOrbit or Calibre folder on the server. Already
            imported files are detected by hash and skipped automatically.
          </p>
        </div>

        <div className="rounded-lg border border-rule bg-card p-5 space-y-4">
          <form onSubmit={handleScan} className="flex flex-col sm:flex-row gap-2.5">
            <div className="relative flex-1">
              <FolderInput className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-ink-faint" />
              <input
                type="text"
                value={scanDir}
                onChange={(e) => setScanDir(e.target.value)}
                placeholder="/data/bookorbit/books"
                className="w-full rounded-md border border-rule bg-paper py-2 pl-9 pr-3 font-mono text-xs text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
              />
            </div>
            <button
              type="submit"
              disabled={!scanDir.trim() || scanMutation.isPending}
              className="inline-flex items-center justify-center gap-2 rounded-md bg-cloth px-4 py-2 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
            >
              {scanMutation.isPending ? (
                <>
                  <Loader2 className="h-4 w-4 animate-spin" />
                  Scanning...
                </>
              ) : (
                'Scan directory'
              )}
            </button>
          </form>

          {scanMutation.isError && (
            <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
              {scanMutation.error.message}
            </p>
          )}

          {importSummary && (
            <p className="rounded-md border border-cloth/30 bg-cloth-soft px-3.5 py-2.5 text-sm text-cloth">
              {importSummary}
            </p>
          )}

          {bulkImportMutation.isError && (
            <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
              {bulkImportMutation.error.message}
            </p>
          )}

          {candidates !== null && (
            <div className="space-y-3 pt-2">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <p className="text-xs text-ink-muted">
                  Found <span className="font-mono font-medium text-ink">{candidates.length}</span>{' '}
                  EPUBs ({importableCandidates.length} new,{' '}
                  {candidates.length - importableCandidates.length} already imported)
                </p>

                {importableCandidates.length > 0 && (
                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      type="button"
                      onClick={() => {
                        const allSelected = selectedCount === importableCandidates.length
                        const next: Record<string, boolean> = {}
                        for (const c of importableCandidates) {
                          next[c.path] = !allSelected
                        }
                        setSelectedPaths(next)
                      }}
                      className="text-xs font-medium text-cloth hover:underline cursor-pointer"
                    >
                      {selectedCount === importableCandidates.length
                        ? 'Deselect all'
                        : 'Select all new'}
                    </button>

                    <select
                      aria-label="Target shelf for import"
                      value={importShelfId}
                      onChange={(e) => setImportShelfId(e.target.value)}
                      className="rounded-md border border-rule bg-paper px-2.5 py-1 text-xs text-ink focus:border-cloth focus:outline-none"
                    >
                      <option value="">No shelf</option>
                      {shelves.map((s) => (
                        <option key={s.id} value={s.id}>
                          {s.name}
                        </option>
                      ))}
                    </select>

                    <button
                      type="button"
                      disabled={selectedCount === 0 || bulkImportMutation.isPending}
                      onClick={() => bulkImportMutation.mutate()}
                      className="inline-flex items-center gap-1.5 rounded-md bg-cloth px-3 py-1.5 text-xs font-medium text-white hover:bg-cloth-hover disabled:opacity-50 cursor-pointer"
                    >
                      {bulkImportMutation.isPending && (
                        <Loader2 className="h-3.5 w-3.5 animate-spin" />
                      )}
                      Import {selectedCount} selected
                    </button>
                  </div>
                )}
              </div>

              {candidates.length === 0 ? (
                <p className="text-sm text-ink-muted py-4 text-center">
                  No .epub files were found in that directory.
                </p>
              ) : (
                <div className="max-h-96 overflow-y-auto rounded-md border border-rule divide-y divide-rule">
                  {candidates.map((c) => {
                    const checked = !c.already_imported && Boolean(selectedPaths[c.path])
                    const hcMatch = matchedHardcover[c.path]
                    return (
                      <div
                        key={c.path}
                        className={`flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5 text-sm ${
                          c.already_imported
                            ? 'opacity-55 bg-surface/40'
                            : 'hover:bg-surface/40'
                        }`}
                      >
                        <label
                          className={`flex items-center gap-3 min-w-0 flex-1 ${
                            c.already_imported ? '' : 'cursor-pointer'
                          }`}
                        >
                          <input
                            type="checkbox"
                            disabled={c.already_imported}
                            checked={checked}
                            onChange={(e) =>
                              setSelectedPaths((prev) => ({
                                ...prev,
                                [c.path]: e.target.checked,
                              }))
                            }
                            className="h-4 w-4 rounded accent-cloth shrink-0"
                          />
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                              <p className="font-medium text-ink truncate">
                                {c.title || c.file_name}
                              </p>
                              {hcMatch && !c.already_imported && (
                                <span className="inline-flex items-center gap-1 rounded-full bg-cloth-soft px-2 py-0.5 text-[11px] font-medium text-cloth max-w-[260px]">
                                  <Sparkles className="h-3 w-3 shrink-0" />
                                  <span className="truncate">{hcMatch.book.title}</span>
                                  {hcMatch.edition && (
                                    <span className="font-mono text-[10px] opacity-80 shrink-0">
                                      #{hcMatch.edition.id}
                                    </span>
                                  )}
                                  <button
                                    type="button"
                                    aria-label={`Clear Hardcover match for ${c.title || c.file_name}`}
                                    onClick={(e) => {
                                      e.preventDefault()
                                      e.stopPropagation()
                                      setMatchedHardcover((prev) => {
                                        const next = { ...prev }
                                        delete next[c.path]
                                        return next
                                      })
                                    }}
                                    className="ml-0.5 rounded-full p-0.5 hover:bg-cloth/15 cursor-pointer"
                                  >
                                    <X className="h-2.5 w-2.5" />
                                  </button>
                                </span>
                              )}
                            </div>
                            <p className="text-xs text-ink-muted truncate">
                              {(c.authors ?? []).join(', ') || c.file_name}
                              {c.isbn13 ? ` · ${c.isbn13}` : ''}
                            </p>
                          </div>
                        </label>

                        <div className="flex items-center gap-2.5 shrink-0">
                          <span className="font-mono text-xs text-ink-faint tabular-nums">
                            {formatBytes(c.size_bytes)}
                          </span>
                          {c.already_imported ? (
                            <span className="rounded-full bg-surface border border-rule px-2 py-0.5 text-[11px] text-ink-muted">
                              Imported
                            </span>
                          ) : (
                            <button
                              type="button"
                              onClick={() => setMatchingCandidate(c)}
                              className={`inline-flex items-center gap-1 rounded-md border px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                                hcMatch
                                  ? 'border-cloth/40 bg-cloth-soft/60 text-cloth hover:bg-cloth-soft'
                                  : 'border-rule bg-paper text-ink-muted hover:border-rule-strong hover:text-ink'
                              }`}
                            >
                              <Sparkles className="h-3 w-3" />
                              {hcMatch ? 'Change match' : 'Match Hardcover'}
                            </button>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      </section>

      {/* 4. ACCOUNT PROFILE */}
      <section className="space-y-4 border-t border-rule pt-8">
        <div>
          <h2 className="font-serif text-2xl font-medium text-ink">Account</h2>
          <p className="text-sm text-ink-muted">Update your display name or web login password.</p>
        </div>

        <form
          onSubmit={(e) => {
            e.preventDefault()
            updateProfileMutation.mutate()
          }}
          className="rounded-lg border border-rule bg-card p-5 space-y-4"
        >
          <div className="grid gap-4 sm:grid-cols-2">
            <div>
              <label
                className="block text-xs font-medium text-ink-muted mb-1"
                htmlFor="profile-display-name"
              >
                Display name
              </label>
              <input
                id="profile-display-name"
                type="text"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
                className="w-full rounded-md border border-rule bg-paper px-3 py-2 text-sm text-ink focus:border-cloth focus:outline-none"
              />
            </div>

            <div>
              <label
                className="block text-xs font-medium text-ink-muted mb-1"
                htmlFor="profile-password"
              >
                New web password (leave blank to keep)
              </label>
              <input
                id="profile-password"
                type="password"
                value={newPassword}
                onChange={(e) => setNewPassword(e.target.value)}
                placeholder="••••••••"
                className="w-full rounded-md border border-rule bg-paper px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
              />
            </div>
          </div>

          {updateProfileMutation.isError && (
            <p className="text-xs text-wax">{updateProfileMutation.error.message}</p>
          )}

          <div className="flex justify-end">
            <button
              type="submit"
              disabled={updateProfileMutation.isPending}
              className="inline-flex items-center gap-1.5 rounded-md bg-cloth px-4 py-2 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
            >
              {updateProfileMutation.isPending ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : profileSaved ? (
                <>
                  <Check className="h-4 w-4" />
                  Saved
                </>
              ) : (
                'Save account'
              )}
            </button>
          </div>
        </form>
      </section>

      {/* 5. SYSTEM HEALTH & BACKGROUND JOBS (ADMIN ONLY) */}
      {isAdmin && (
        <section className="space-y-6 border-t border-rule pt-8">
          <div className="space-y-4">
            <div className="flex flex-wrap items-baseline justify-between gap-3">
              <div className="flex items-center gap-2">
                <Activity className="h-5 w-5 text-cloth" />
                <div>
                  <h2 className="font-serif text-2xl font-medium text-ink">System health</h2>
                  <p className="text-sm text-ink-muted">
                    Live connectivity checks for database, acquisition indexers, download client,
                    and Hardcover.
                  </p>
                </div>
              </div>
              <button
                type="button"
                disabled={adminHealthQuery.isFetching}
                onClick={() => void adminHealthQuery.refetch()}
                className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink-muted hover:border-rule-strong hover:text-ink transition-colors cursor-pointer"
              >
                <RefreshCw
                  className={`h-3.5 w-3.5 ${adminHealthQuery.isFetching ? 'animate-spin' : ''}`}
                />
                Refresh
              </button>
            </div>

            {adminHealthQuery.isError ? (
              <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
                Failed to check system health: {adminHealthQuery.error.message}
              </p>
            ) : adminHealthQuery.isLoading || !adminHealthQuery.data ? (
              <div className="rounded-lg border border-rule bg-card p-5 text-sm text-ink-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Checking service health...
              </div>
            ) : (
              <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                <HealthTile
                  name="PostgreSQL"
                  tone={adminHealthQuery.data.database.ok ? 'green' : 'red'}
                  statusLabel={adminHealthQuery.data.database.ok ? 'Healthy' : 'Error'}
                  detail={
                    adminHealthQuery.data.database.ok
                      ? adminHealthQuery.data.database.version || 'Connected'
                      : adminHealthQuery.data.database.error || 'Unavailable'
                  }
                />
                <HealthTile
                  name="Prowlarr"
                  tone={
                    !adminHealthQuery.data.prowlarr.configured
                      ? 'amber'
                      : adminHealthQuery.data.prowlarr.ok
                        ? 'green'
                        : 'red'
                  }
                  statusLabel={
                    !adminHealthQuery.data.prowlarr.configured
                      ? 'Unconfigured'
                      : adminHealthQuery.data.prowlarr.ok
                        ? 'Healthy'
                        : 'Error'
                  }
                  detail={
                    !adminHealthQuery.data.prowlarr.configured
                      ? 'Not configured'
                      : adminHealthQuery.data.prowlarr.ok
                        ? 'Connected'
                        : adminHealthQuery.data.prowlarr.error || 'Connection failed'
                  }
                />
                <HealthTile
                  name="qBittorrent"
                  tone={
                    !adminHealthQuery.data.qbittorrent.configured
                      ? 'amber'
                      : adminHealthQuery.data.qbittorrent.ok
                        ? 'green'
                        : 'red'
                  }
                  statusLabel={
                    !adminHealthQuery.data.qbittorrent.configured
                      ? 'Unconfigured'
                      : adminHealthQuery.data.qbittorrent.ok
                        ? 'Healthy'
                        : 'Error'
                  }
                  detail={
                    !adminHealthQuery.data.qbittorrent.configured
                      ? 'Not configured'
                      : adminHealthQuery.data.qbittorrent.ok
                        ? adminHealthQuery.data.qbittorrent.version || 'Connected'
                        : adminHealthQuery.data.qbittorrent.error || 'Connection failed'
                  }
                />
                <HealthTile
                  name="Hardcover"
                  tone={
                    !adminHealthQuery.data.hardcover.configured
                      ? 'amber'
                      : adminHealthQuery.data.hardcover.ok
                        ? 'green'
                        : 'red'
                  }
                  statusLabel={
                    !adminHealthQuery.data.hardcover.configured
                      ? 'Unconfigured'
                      : adminHealthQuery.data.hardcover.ok
                        ? 'Healthy'
                        : 'Error'
                  }
                  detail={
                    !adminHealthQuery.data.hardcover.configured
                      ? 'Not configured'
                      : adminHealthQuery.data.hardcover.ok
                        ? adminHealthQuery.data.hardcover.username
                          ? `@${adminHealthQuery.data.hardcover.username}`
                          : 'Connected'
                        : adminHealthQuery.data.hardcover.error || 'Connection failed'
                  }
                />
              </div>
            )}
          </div>

          {/* Background Jobs (River) */}
          <div className="space-y-3">
            <div className="flex flex-wrap items-baseline justify-between gap-3">
              <div>
                <h3 className="font-serif text-xl font-medium text-ink">
                  Background jobs (River)
                </h3>
                <p className="text-xs text-ink-muted">
                  Recent queued, running, completed, and failed background tasks.
                </p>
              </div>
              <div className="flex items-center gap-2.5">
                <span className="font-mono text-xs text-ink-faint tabular-nums">
                  {adminJobs.length} {adminJobs.length === 1 ? 'job' : 'jobs'}
                </span>
                <button
                  type="button"
                  disabled={adminJobsQuery.isFetching}
                  onClick={() => void adminJobsQuery.refetch()}
                  className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink-muted hover:border-rule-strong hover:text-ink transition-colors cursor-pointer"
                >
                  <RefreshCw
                    className={`h-3.5 w-3.5 ${adminJobsQuery.isFetching ? 'animate-spin' : ''}`}
                  />
                  Refresh
                </button>
              </div>
            </div>

            {retryJobMutation.isError && (
              <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2 text-xs text-wax">
                Failed to retry job: {retryJobMutation.error.message}
              </p>
            )}

            {adminJobsQuery.isLoading ? (
              <div className="rounded-lg border border-rule bg-card p-5 text-sm text-ink-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Loading background jobs...
              </div>
            ) : adminJobsQuery.isError ? (
              <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
                Could not load background jobs: {adminJobsQuery.error.message}
              </p>
            ) : adminJobs.length === 0 ? (
              <div className="rounded-lg border border-rule bg-card px-5 py-6 text-center text-sm text-ink-muted">
                No recent background jobs recorded.
              </div>
            ) : (
              <div className="overflow-x-auto rounded-lg border border-rule bg-card">
                <table className="w-full text-left text-xs">
                  <thead>
                    <tr className="border-b border-rule bg-surface/60 font-medium text-ink-muted">
                      <th className="px-3.5 py-2.5">Kind</th>
                      <th className="px-3.5 py-2.5">State</th>
                      <th className="px-3.5 py-2.5">Attempts</th>
                      <th className="px-3.5 py-2.5">Timestamp</th>
                      <th className="px-3.5 py-2.5">Error</th>
                      <th className="px-3.5 py-2.5 text-right">Action</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-rule">
                    {adminJobs.map((job) => {
                      const canRetry =
                        job.state === 'discarded' ||
                        job.state === 'retryable' ||
                        job.state === 'cancelled'
                      const retrying =
                        retryJobMutation.isPending && retryJobMutation.variables === job.id
                      const latestError =
                        job.errors && job.errors.length > 0
                          ? job.errors[job.errors.length - 1]
                          : ''
                      const ts = job.finalized_at || job.attempted_at || job.created_at
                      return (
                        <tr key={job.id} className="hover:bg-surface/40">
                          <td className="px-3.5 py-2.5 whitespace-nowrap">
                            <span className="font-mono font-medium text-ink">{job.kind}</span>
                            <span className="ml-1.5 font-mono text-[11px] text-ink-faint">
                              #{job.id}
                            </span>
                          </td>
                          <td className="px-3.5 py-2.5 whitespace-nowrap">
                            <JobStateBadge state={job.state} />
                          </td>
                          <td className="px-3.5 py-2.5 font-mono text-ink-muted tabular-nums whitespace-nowrap">
                            {job.attempt}/{job.max_attempts}
                          </td>
                          <td
                            title={formatDateTime(ts)}
                            className="px-3.5 py-2.5 font-mono text-ink-muted tabular-nums whitespace-nowrap"
                          >
                            {formatRelativeTime(ts) || '—'}
                          </td>
                          <td className="px-3.5 py-2.5 max-w-[240px]">
                            {latestError ? (
                              <span
                                title={latestError}
                                className="block truncate font-mono text-[11px] text-wax"
                              >
                                {latestError}
                              </span>
                            ) : (
                              <span className="text-ink-faint">—</span>
                            )}
                          </td>
                          <td className="px-3.5 py-2.5 text-right whitespace-nowrap">
                            {canRetry ? (
                              <button
                                type="button"
                                disabled={retrying}
                                onClick={() => retryJobMutation.mutate(job.id)}
                                className="inline-flex items-center gap-1 rounded-md border border-rule bg-paper px-2.5 py-1 text-[11px] font-medium text-ink hover:border-cloth hover:text-cloth disabled:opacity-50 transition-colors cursor-pointer"
                              >
                                {retrying ? (
                                  <Loader2 className="h-3 w-3 animate-spin" />
                                ) : (
                                  <RotateCcw className="h-3 w-3" />
                                )}
                                Retry
                              </button>
                            ) : (
                              <span className="text-ink-faint">—</span>
                            )}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </section>
      )}

      {/* 6. USERS (ADMIN ONLY) */}
      {isAdmin && (
        <section className="space-y-5 border-t border-rule pt-8">
          <div className="flex items-center gap-2">
            <Users className="h-5 w-5 text-cloth" />
            <div>
              <h2 className="font-serif text-2xl font-medium text-ink">Household users</h2>
              <p className="text-sm text-ink-muted">
                Each person gets their own reading progress, KOSync credentials, OPDS feed, and
                personal shelves while sharing the book catalog.
              </p>
            </div>
          </div>

          <div className="rounded-lg border border-rule bg-card overflow-hidden">
            {usersQuery.isLoading ? (
              <div className="p-6 text-sm text-ink-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Loading users...
              </div>
            ) : (
              <div className="divide-y divide-rule">
                {(usersQuery.data ?? []).map((u) => (
                  <div
                    key={u.id}
                    className="flex flex-wrap items-center justify-between gap-3 px-5 py-3.5"
                  >
                    <div className="flex items-center gap-3 min-w-0">
                      <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-surface border border-rule text-xs font-semibold text-ink">
                        {(u.display_name || u.username).slice(0, 1).toUpperCase()}
                      </div>
                      <div className="min-w-0">
                        <div className="flex items-center gap-2">
                          <p className="text-sm font-medium text-ink truncate">
                            {u.display_name || u.username}
                          </p>
                          <span className="text-xs text-ink-faint">@{u.username}</span>
                          {u.role === 'admin' && (
                            <span className="inline-flex items-center gap-1 rounded-full bg-cloth-soft px-2 py-0.5 text-[11px] font-medium text-cloth">
                              <Shield className="h-3 w-3" />
                              Admin
                            </span>
                          )}
                        </div>
                        <p className="font-mono text-[11px] text-ink-faint">
                          KOSync: {u.kosync_username}
                          {u.hardcover_connected ? ' · Hardcover linked' : ''}
                        </p>
                      </div>
                    </div>

                    {u.id !== user.id && (
                      <button
                        type="button"
                        disabled={deleteUserMutation.isPending}
                        onClick={() => {
                          if (
                            window.confirm(
                              `Delete user "${u.display_name || u.username}"? Their reading progress and private shelves will be removed.`,
                            )
                          ) {
                            deleteUserMutation.mutate(u.id)
                          }
                        }}
                        className="inline-flex items-center gap-1 rounded-md border border-rule bg-paper px-2.5 py-1.5 text-xs font-medium text-ink-muted hover:border-wax/40 hover:text-wax transition-colors cursor-pointer"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                        Remove
                      </button>
                    )}
                  </div>
                ))}
              </div>
            )}
          </div>

          <form
            onSubmit={(e) => {
              e.preventDefault()
              if (!newUserUsername.trim() || !newUserPassword) return
              createUserMutation.mutate()
            }}
            className="rounded-lg border border-rule bg-card p-5 space-y-4"
          >
            <div className="flex items-center gap-2">
              <UserPlus className="h-4 w-4 text-cloth" />
              <h3 className="text-sm font-medium text-ink">Add household member</h3>
            </div>

            <div className="grid gap-3.5 sm:grid-cols-2">
              <div>
                <label className="block text-xs font-medium text-ink-muted mb-1" htmlFor="nu-user">
                  Username
                </label>
                <input
                  id="nu-user"
                  type="text"
                  required
                  value={newUserUsername}
                  onChange={(e) => setNewUserUsername(e.target.value)}
                  placeholder="partner"
                  className="w-full rounded-md border border-rule bg-paper px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                />
              </div>

              <div>
                <label
                  className="block text-xs font-medium text-ink-muted mb-1"
                  htmlFor="nu-display"
                >
                  Display name
                </label>
                <input
                  id="nu-display"
                  type="text"
                  value={newUserDisplay}
                  onChange={(e) => setNewUserDisplay(e.target.value)}
                  placeholder="Sam"
                  className="w-full rounded-md border border-rule bg-paper px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                />
              </div>

              <div>
                <label className="block text-xs font-medium text-ink-muted mb-1" htmlFor="nu-pass">
                  Password
                </label>
                <input
                  id="nu-pass"
                  type="password"
                  required
                  value={newUserPassword}
                  onChange={(e) => setNewUserPassword(e.target.value)}
                  placeholder="Minimum 8 characters"
                  className="w-full rounded-md border border-rule bg-paper px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                />
              </div>

              <div>
                <label className="block text-xs font-medium text-ink-muted mb-1" htmlFor="nu-role">
                  Role
                </label>
                <select
                  id="nu-role"
                  value={newUserRole}
                  onChange={(e) => setNewUserRole(e.target.value as 'member' | 'admin')}
                  className="w-full rounded-md border border-rule bg-paper px-3 py-2 text-sm text-ink focus:border-cloth focus:outline-none"
                >
                  <option value="member">Member</option>
                  <option value="admin">Admin</option>
                </select>
              </div>
            </div>

            {createUserMutation.isError && (
              <p className="text-xs text-wax">{createUserMutation.error.message}</p>
            )}

            <div className="flex justify-end">
              <button
                type="submit"
                disabled={
                  !newUserUsername.trim() || !newUserPassword || createUserMutation.isPending
                }
                className="inline-flex items-center gap-1.5 rounded-md bg-cloth px-4 py-2 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                {createUserMutation.isPending && <Loader2 className="h-4 w-4 animate-spin" />}
                Create user
              </button>
            </div>
          </form>
        </section>
      )}

      {/* Hardcover Picker Modal for BookOrbit Scan Candidates */}
      <Modal
        open={Boolean(matchingCandidate)}
        onClose={() => setMatchingCandidate(null)}
        title="Match Hardcover edition"
        subtitle={
          matchingCandidate
            ? `${matchingCandidate.title || matchingCandidate.file_name}${(matchingCandidate.authors ?? []).length > 0 ? ` — ${(matchingCandidate.authors ?? []).join(', ')}` : ''}`
            : undefined
        }
        maxWidth="lg"
      >
        {matchingCandidate && (
          <HardcoverPicker
            key={matchingCandidate.path}
            initialQuery={guessQueryFromScanCandidate(matchingCandidate)}
            selected={matchedHardcover[matchingCandidate.path] ?? null}
            onSelect={(sel) => {
              const path = matchingCandidate.path
              if (sel) {
                setMatchedHardcover((prev) => ({ ...prev, [path]: sel }))
                setSelectedPaths((prev) => ({ ...prev, [path]: true }))
                setMatchingCandidate(null)
              } else {
                setMatchedHardcover((prev) => {
                  const next = { ...prev }
                  delete next[path]
                  return next
                })
              }
            }}
          />
        )}
      </Modal>
    </div>
  )
}

function guessQueryFromScanCandidate(candidate: ScanCandidate): string {
  if (candidate.title && candidate.title.trim()) {
    return candidate.title.trim()
  }
  return candidate.file_name
    .replace(/\.epub$/i, '')
    .replace(/[_-]+/g, ' ')
    .replace(/\([^)]*\)|\[[^\]]*\]/g, '')
    .trim()
}

function UnlinkedKOSyncRow({
  item,
  books,
  booksLoading,
  linking,
  deleting,
  onLink,
  onDelete,
}: {
  item: UnlinkedKOSyncProgress
  books: BookDetail[]
  booksLoading: boolean
  linking: boolean
  deleting: boolean
  onLink: (bookId: string) => void
  onDelete: () => void
}) {
  const [filter, setFilter] = useState('')
  const [selectedBookId, setSelectedBookId] = useState(item.suggested_book_id ?? '')

  useEffect(() => {
    if (item.suggested_book_id && !selectedBookId) {
      setSelectedBookId(item.suggested_book_id)
    }
    // Only pre-fill when a suggestion becomes available and user hasn't picked one yet
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [item.suggested_book_id])

  const filteredBooks = useMemo(() => {
    const q = filter.trim().toLowerCase()
    if (!q) return books
    return books.filter((b) => {
      const title = b.book.title.toLowerCase()
      const authors = formatAuthors(b.book).toLowerCase()
      return title.includes(q) || authors.includes(q)
    })
  }, [books, filter])

  const effectiveBookId =
    selectedBookId && filteredBooks.some((b) => b.book.id === selectedBookId)
      ? selectedBookId
      : ''
  const isSuggestedSelected =
    Boolean(item.suggested_book_id) && effectiveBookId === item.suggested_book_id

  return (
    <div className="p-4 space-y-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="space-y-1.5 min-w-0">
          {(item.title_hint || item.authors_hint) && (
            <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
              {item.title_hint && (
                <p className="font-serif text-base font-medium text-ink leading-snug">
                  {item.title_hint}
                </p>
              )}
              {item.authors_hint && (
                <p className="text-xs text-ink-muted">{item.authors_hint}</p>
              )}
            </div>
          )}

          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 min-w-0">
            <code
              title={item.document_hash}
              className="rounded bg-surface border border-rule px-2 py-0.5 font-mono text-xs text-ink"
            >
              {item.document_hash.slice(0, 12)}
            </code>
            <span className="text-sm font-medium text-ink">
              {item.device || item.device_id || 'Unknown device'}
            </span>
            <span className="font-mono text-xs font-medium text-cloth tabular-nums">
              {formatPercent(item.percentage)}
            </span>
            <span
              title={formatDateTime(item.updated_at)}
              className="font-mono text-xs text-ink-faint tabular-nums"
            >
              {formatRelativeTime(item.updated_at) || '—'}
            </span>
            {item.suggested_book_id && (
              <span
                title={
                  item.suggested_book_title
                    ? `Suggested match: ${item.suggested_book_title}`
                    : 'Suggested library match'
                }
                className="inline-flex items-center gap-1 rounded-full bg-cloth-soft px-2 py-0.5 text-[11px] font-medium text-cloth"
              >
                <Sparkles className="h-3 w-3 shrink-0" />
                Suggested match
                {item.suggested_book_title ? `: ${item.suggested_book_title}` : ''}
              </span>
            )}
          </div>
        </div>

        <button
          type="button"
          disabled={deleting || linking}
          onClick={onDelete}
          aria-label={`Delete unlinked progress ${item.document_hash.slice(0, 12)}`}
          className="inline-flex items-center gap-1 rounded-md border border-rule bg-paper px-2 py-1 text-xs font-medium text-ink-muted hover:border-wax/40 hover:text-wax disabled:opacity-50 transition-colors cursor-pointer"
        >
          {deleting ? (
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
          ) : (
            <Trash2 className="h-3.5 w-3.5" />
          )}
          Delete
        </button>
      </div>

      <div className="flex flex-col sm:flex-row gap-2">
        <div className="relative sm:w-48">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-ink-faint" />
          <input
            type="text"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="Filter books..."
            aria-label="Filter library books"
            className="w-full rounded-md border border-rule bg-paper py-1.5 pl-8 pr-2.5 text-xs text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
          />
        </div>

        <select
          aria-label="Choose a book to link"
          value={effectiveBookId}
          onChange={(e) => setSelectedBookId(e.target.value)}
          disabled={booksLoading || linking}
          className={`flex-1 min-w-0 rounded-md border bg-paper px-2.5 py-1.5 text-xs text-ink focus:border-cloth focus:outline-none ${
            isSuggestedSelected ? 'border-cloth/50' : 'border-rule'
          }`}
        >
          <option value="">
            {booksLoading
              ? 'Loading library...'
              : filteredBooks.length === 0
                ? 'No matching books'
                : `Select a book (${filteredBooks.length})...`}
          </option>
          {filteredBooks.map((b) => (
            <option key={b.book.id} value={b.book.id}>
              {b.book.id === item.suggested_book_id ? '★ ' : ''}
              {b.book.title} — {formatAuthors(b.book)}
            </option>
          ))}
        </select>

        <button
          type="button"
          disabled={!effectiveBookId || linking}
          onClick={() => onLink(effectiveBookId)}
          className="inline-flex items-center justify-center gap-1.5 rounded-md bg-cloth px-3 py-1.5 text-xs font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer shrink-0"
        >
          {linking ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Link2 className="h-3.5 w-3.5" />}
          Link to Book
        </button>
      </div>
    </div>
  )
}

function HealthTile({
  name,
  tone,
  statusLabel,
  detail,
}: {
  name: string
  tone: 'green' | 'amber' | 'red'
  statusLabel: string
  detail: string
}) {
  const dotClass =
    tone === 'green'
      ? 'bg-emerald-600 dark:bg-emerald-400'
      : tone === 'amber'
        ? 'bg-amber-500 dark:bg-amber-400'
        : 'bg-red-600 dark:bg-red-400'

  const labelClass =
    tone === 'green'
      ? 'text-cloth'
      : tone === 'amber'
        ? 'text-gilt'
        : 'text-wax'

  return (
    <div className="rounded-lg border border-rule bg-card p-4 space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <span className="font-serif text-base font-medium text-ink">{name}</span>
        <span className={`inline-flex items-center gap-1.5 text-[11px] font-medium ${labelClass}`}>
          <span className={`h-2 w-2 rounded-full ${dotClass}`} />
          {statusLabel}
        </span>
      </div>
      <p title={detail} className="break-words font-mono text-xs leading-relaxed text-ink-muted">
        {detail}
      </p>
    </div>
  )
}

function JobStateBadge({ state }: { state: RiverJob['state'] }) {
  const cls =
    state === 'completed'
      ? 'bg-cloth-soft text-cloth'
      : state === 'discarded' || state === 'cancelled'
        ? 'bg-wax-soft text-wax'
        : 'bg-gilt-soft text-gilt'

  return (
    <span className={`inline-flex rounded-full px-2 py-0.5 text-[11px] font-medium ${cls}`}>
      {state}
    </span>
  )
}

function CopyField({
  label,
  value,
  hint,
}: {
  label: string
  value: string
  hint?: string
}) {
  const [copied, setCopied] = useState(false)

  const handleCopy = async () => {
    if (!value) return
    try {
      await navigator.clipboard.writeText(value)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1800)
    } catch {
      // ignore clipboard errors
    }
  }

  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between">
        <span className="text-xs font-medium text-ink-muted">{label}</span>
        {copied && <span className="text-[11px] font-medium text-cloth">Copied</span>}
      </div>
      <div className="flex items-center gap-1.5 rounded-md border border-rule bg-paper px-2.5 py-1.5">
        <code className="flex-1 truncate font-mono text-xs text-ink select-all">
          {value || '—'}
        </code>
        <button
          type="button"
          onClick={handleCopy}
          disabled={!value}
          aria-label={`Copy ${label}`}
          className="rounded p-1 text-ink-faint hover:bg-surface hover:text-ink disabled:opacity-40 transition-colors cursor-pointer"
        >
          {copied ? <Check className="h-3.5 w-3.5 text-cloth" /> : <Copy className="h-3.5 w-3.5" />}
        </button>
      </div>
      {hint && <p className="text-[11px] text-ink-faint">{hint}</p>}
    </div>
  )
}
