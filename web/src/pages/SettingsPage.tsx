import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertCircle,
  AlertTriangle,
  Check,
  CheckCircle2,
  Copy,
  Download,
  FolderInput,
  Link2,
  Loader2,
  RefreshCw,
  RotateCcw,
  Search,
  Shield,
  ShieldAlert,
  Sparkles,
  Trash2,
  X,
} from 'lucide-react'
import { HardcoverPicker, type HardcoverSelection } from '../components/HardcoverPicker'
import { Modal } from '../components/Modal'
import { DeviceActivity } from '../components/DeviceActivity'
import { api } from '../lib/api'
import { invalidateBooks } from '../lib/bookCache'
import { refreshSession } from '../lib/session'
import {
  formatAuthors,
  formatBytes,
  formatDateTime,
  formatPercent,
  formatRelativeTime,
} from '../lib/format'
import type {
  HardcoverImportStatusResponse,
  RiverJob,
  ScanCandidate,
  SyncEvent,
  UnlinkedKOSyncProgress,
  User,
} from '../lib/types'

interface SettingsPageProps {
  user: User
}

function SettingsSection({
  title,
  description,
  action,
  count,
  children,
}: {
  title: string
  description?: string
  action?: ReactNode
  count?: number
  children: ReactNode
}) {
  return (
    <section className="space-y-4 border-t border-border pt-7">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
          <h2 className="text-lg font-semibold text-fg">
            {title}
            {count != null && <span className="ml-2 text-sm font-normal text-fg-muted tabular-nums">{count}</span>}
          </h2>
          {action}
        </div>
        {description && <p className="max-w-prose text-sm text-fg-muted">{description}</p>}
      </div>
      {children}
    </section>
  )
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

  const syncEventsQuery = useQuery({
    queryKey: ['sync', 'events', 'recent', user.id],
    queryFn: () => api.listSyncEvents({ limit: 25 }),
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
      refreshSession()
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
      invalidateBooks(qc)
    },
  })

  const linkUnlinkedMutation = useMutation({
    mutationFn: ({ hash, bookId }: { hash: string; bookId: string }) =>
      api.linkUnlinkedKOSync(hash, bookId),
    onSuccess: () => {
      setUnlinkedBanner('Linked reading progress to the book in your library.')
      void qc.invalidateQueries({ queryKey: ['kosync', 'unlinked'] })
      invalidateBooks(qc)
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
    onSuccess: () => {
      invalidateBooks(qc)
      void qc.invalidateQueries({ queryKey: ['shelves'] })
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
  const syncEvents = syncEventsQuery.data ?? []
  const adminJobs = adminJobsQuery.data?.jobs ?? []
  const hardcoverConnected = Boolean(
    hcStatusQuery.isSuccess ? hcStatusQuery.data.connected : me?.user.hardcover_connected,
  )
  const importableCandidates = (candidates ?? []).filter((c) => !c.already_imported)
  const selectedCount = importableCandidates.filter((c) => selectedPaths[c.path]).length

  const handleScan = (e: FormEvent) => {
    e.preventDefault()
    if (!scanDir.trim()) return
    bulkImportMutation.reset()
    scanMutation.mutate()
  }

  const imported = bulkImportMutation.data?.imported ?? bulkImportMutation.data?.books?.length
  const importErrors = bulkImportMutation.data?.errors ?? []

  return (
    <div className="max-w-[960px] space-y-8">
      <header>
        <h1 className="font-display font-semibold text-3xl sm:text-[34px] leading-tight tracking-tight">
          Settings
        </h1>
      </header>

      <DeviceActivity userId={user.id} />

      {/* 1. DEVICES & SYNC */}
      <SettingsSection
        title="Devices & sync"
        action={
          <button
            type="button"
            disabled={rotateOpdsMutation.isPending}
            onClick={() => {
              if (
                window.confirm(
                  'Replace your OPDS token? You’ll need to update the OPDS URLs on all your devices.',
                )
              ) {
                rotateOpdsMutation.mutate()
              }
            }}
            className="inline-flex cursor-pointer items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline"
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${rotateOpdsMutation.isPending ? 'animate-spin' : ''}`}
            />
            Replace OPDS token
          </button>
        }
      >
        {rotateOpdsMutation.isError && (
          <p role="alert" className="text-sm text-danger-fg">{rotateOpdsMutation.error.message}</p>
        )}
        {/* KOReader + CrossPoint Row */}
        <div className="grid grid-cols-1 gap-8 text-sm text-fg-muted md:grid-cols-2 md:gap-x-10 md:gap-y-5">
          {/* KOReader Column */}
          <div id="spine-plugin" className="grid min-w-0 grid-cols-1 scroll-mt-20 gap-5 md:row-span-2 md:grid-rows-subgrid">
            <div className="space-y-3">
              <div className="space-y-1">
                <h3 className="text-base font-semibold text-fg">KOReader</h3>
                <p>
                  Use the Spine plugin on Kobo Libra Colour and other full-color readers to download
                  books and sync progress both ways. It saves highlights, bookmarks and sessions and
                  updates your Kobo shelf automatically.
                </p>
              </div>

              <div className="space-y-2.5">
                <label htmlFor="plugin-password" className="block text-xs font-medium text-fg">
                  Include your sync password in the download (optional)
                </label>
                <input
                  id="plugin-password"
                  type="password"
                  value={kopluginPassword}
                  onChange={(e) => setKopluginPassword(e.target.value)}
                  placeholder="KOSync password"
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-primary"
                />
                <button
                  type="button"
                  disabled={downloadPluginMutation.isPending}
                  onClick={() => downloadPluginMutation.mutate()}
                  className="inline-flex items-center gap-2 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
                >
                  {downloadPluginMutation.isPending ? (
                    <>
                      <Loader2 className="h-3.5 w-3.5 animate-spin" />
                      Preparing plugin…
                    </>
                  ) : (
                    <>
                      <Download className="h-3.5 w-3.5" />
                      Download spine.koplugin.zip
                    </>
                  )}
                </button>
                {downloadPluginMutation.isError && (
                  <p role="alert" className="text-sm text-danger-fg">
                    {downloadPluginMutation.error.message}
                  </p>
                )}
              </div>
              <p>
                Unzip the download into <code className="text-xs text-fg">koreader/plugins/</code> on
                your reader. Restart KOReader, then open Tools → Spine Sync to test the connection.
              </p>
            </div>

            <div className="space-y-3">
              <h4 className="font-semibold text-fg">Manual setup without the plugin</h4>
              <CopyField label="KOSync server URL" value={me?.kosync_url ?? ''} />
              <CopyField
                label="Sync username"
                value={me?.user.kosync_username ?? user.kosync_username}
              />
              <CopyField
                label="Standard OPDS catalog URL"
                value={me?.opds_url ?? ''}
                hint="Add this catalog in KOReader to browse and download books."
              />
            </div>
          </div>

          {/* CrossPoint Column */}
          <div className="grid min-w-0 grid-cols-1 gap-5 md:row-span-2 md:grid-rows-subgrid">
            <div className="space-y-3">
              <div className="space-y-1">
                <h3 className="text-base font-semibold text-fg">CrossPoint</h3>
                <p>
                  Sync detailed reading progress, clippings, bookmarks and sessions (v2) on BOOX
                  Picco and other compact e-ink readers.
                </p>
              </div>
              <ol className="list-decimal space-y-2 pl-5 marker:text-primary">
                <li>Open Settings → Connectivity → CrossPoint Sync and enter the server URL below.</li>
                <li>Choose CrossPoint or Other for the server type and Binary for document matching.</li>
                <li>Enter your sync username and password, then select Authenticate, not Sign Up.</li>
                <li>Enable Sync Clippings, then open a book and choose Sync Progress.</li>
                <li>To browse books, add the Picco catalog under Settings → Connectivity → OPDS.</li>
              </ol>
              <h3 className="text-base font-semibold text-fg">CrossInk v2.1.0</h3>
              <ol className="list-decimal space-y-2 pl-5 marker:text-primary">
                <li>
                  Open Settings → System → Sync Server. Use the same CrossPoint server URL below.
                  Set Server Type to CrossPoint and Document Matching to Binary.
                </li>
                <li>
                  Enter your sync username and device sync password. Select Authenticate, not Sign Up.
                  Under What to Sync, enable Reading Stats (off by default) and optionally Clippings.
                </li>
                <li>
                  In File Transfer → Sync Server, <strong>Sync Reading Stats</strong> uploads stats
                  without moving your position. <strong>Sync Books</strong> syncs the full library,
                  including progress, then only changes. It doesn’t download EPUBs. Nearby Device
                  syncs directly between readers, not with Spine.
                </li>
              </ol>
            </div>

            <div className="space-y-3">
              <h4 className="font-semibold text-fg">CrossPoint and CrossInk settings</h4>
              <CopyField
                label="CrossPoint sync server URL"
                value={me?.crosspoint_url || me?.kosync_url || ''}
              />
              <CopyField
                label="Sync username"
                value={me?.user.kosync_username ?? user.kosync_username}
              />
              <CopyField
                label="Picco OPDS catalog URL"
                value={me?.opds_picco_url ?? ''}
                hint="Smaller EPUBs with covers resized for Picco."
              />
            </div>
          </div>
        </div>

        {/* Device Sync Password Row */}
        <form
          onSubmit={(e) => {
            e.preventDefault()
            if (!kosyncPassword) return
            updateKosyncMutation.mutate()
          }}
          className="space-y-3 pt-3"
        >
          <div className="space-y-1">
            <h3 className="text-base font-semibold text-fg">
              <label htmlFor="sync-password">Device sync password (KOSync)</label>
            </h3>
            <p className="text-sm text-fg-muted">
              Use this password for KOReader, CrossPoint and CrossInk. It’s separate from your Spine
              login. Each person should use a separate Spine account.
            </p>
          </div>
          <div className="flex flex-col sm:flex-row gap-2.5">
            <input
              id="sync-password"
              type="password"
              value={kosyncPassword}
              onChange={(e) => setKosyncPassword(e.target.value)}
              placeholder="New sync password"
              className="flex-1 rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
            />
            <button
              type="submit"
              disabled={!kosyncPassword || updateKosyncMutation.isPending}
              className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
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
            <p className="text-xs text-danger-fg">{updateKosyncMutation.error.message}</p>
          )}
        </form>
      </SettingsSection>

      {/* 2. UNLINKED SIDELOAD PROGRESS */}
      <SettingsSection
        title="Unlinked reading progress"
        description={unlinkedItems.length ? 'Match each sideloaded EPUB to a book in your library to save its reading progress.' : undefined}
        count={unlinkedItems.length || undefined}
        action={
          <button
            type="button"
            disabled={unlinkedQuery.isFetching}
            onClick={() => void unlinkedQuery.refetch()}
            className="inline-flex cursor-pointer items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline"
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${unlinkedQuery.isFetching ? 'animate-spin' : ''}`}
            />
            Refresh
          </button>
        }
      >
        {(unlinkedBanner ||
          linkUnlinkedMutation.isError ||
          deleteUnlinkedMutation.isError ||
          unlinkedQuery.isError) && (
          <div className="space-y-2">
            {unlinkedBanner && (
              <p className="rounded-lg border border-success-border bg-success-soft px-3.5 py-2 text-xs text-success-fg">
                {unlinkedBanner}
              </p>
            )}
            {(linkUnlinkedMutation.isError ||
              deleteUnlinkedMutation.isError ||
              unlinkedQuery.isError) && (
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2 text-xs text-danger-fg">
                {linkUnlinkedMutation.error?.message ||
                  deleteUnlinkedMutation.error?.message ||
                  unlinkedQuery.error?.message}
              </p>
            )}
          </div>
        )}

        {unlinkedQuery.isLoading ? (
          <div className="text-sm text-fg-muted flex items-center gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Checking for unlinked progress…
          </div>
        ) : unlinkedItems.length === 0 ? (
          <p className="text-sm text-fg-muted">
            No books to match. Sideloaded EPUBs that Spine can’t identify appear here after a sync.
          </p>
        ) : (
          unlinkedItems.map((item) => (
            <UnlinkedKOSyncRow
              key={item.document_hash}
              item={item}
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
          ))
        )}
      </SettingsSection>

      {/* 2B. RECENT DEVICE SYNCS */}
      <SettingsSection
        title="Recent device syncs"
        description="Reading progress from KOReader, CrossPoint, CrossInk and the web."
        count={syncEvents.length || undefined}
        action={
          <button
            type="button"
            disabled={syncEventsQuery.isFetching}
            onClick={() => void syncEventsQuery.refetch()}
            className="inline-flex cursor-pointer items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline"
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${syncEventsQuery.isFetching ? 'animate-spin' : ''}`}
            />
            Refresh
          </button>
        }
      >
        {syncEventsQuery.isLoading ? (
          <div className="text-sm text-fg-muted flex items-center gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading recent device syncs...
          </div>
        ) : syncEventsQuery.isError ? (
          <div>
            <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
              Could not load recent device syncs: {syncEventsQuery.error.message}
            </p>
          </div>
        ) : syncEvents.length === 0 ? (
          <div className="text-sm text-fg-muted flex items-center gap-2">
            <Activity className="h-4 w-4 text-fg-subtle shrink-0" />
            <span>No device sync events recorded yet.</span>
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs [&_tr>:first-child]:pl-0 [&_tr>:last-child]:pr-0">
              <thead>
                <tr className="border-b border-border font-medium text-fg-muted">
                  <th className="px-4 py-2.5">Status</th>
                  <th className="px-4 py-2.5">Book</th>
                  <th className="px-4 py-2.5">Device</th>
                  <th className="px-4 py-2.5 text-right">Progress</th>
                  <th className="px-4 py-2.5 text-right">Time</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border">
                {syncEvents.map((ev) => (
                  <SyncEventTableRow key={ev.id} ev={ev} />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </SettingsSection>

      {/* 3. HARDCOVER INTEGRATION */}
      <SettingsSection
        title="Hardcover"
        description="Connect Hardcover to match editions, find covers and sync your Want to Read shelf."
        action={
          <div className="flex items-center gap-2">
            {hcStatusQuery.isFetching ? (
              <span className="inline-flex items-center gap-1.5 text-sm text-fg-muted">
                <Loader2 className="h-3 w-3 animate-spin" />
                Checking...
              </span>
            ) : hcStatusQuery.data?.connected ? (
              <span className="inline-flex items-center gap-1.5 text-sm text-success-fg wrap-anywhere">
                <span className="h-1.5 w-1.5 rounded-full bg-success-solid" />
                Connected{hcStatusQuery.data.username ? ` · @${hcStatusQuery.data.username}` : ''}
              </span>
            ) : (
              <span className="inline-flex items-center gap-1.5 text-sm text-fg-muted">
                <AlertCircle className="h-3 w-3 text-fg-subtle" />
                Not connected
              </span>
            )}
            <button
              type="button"
              onClick={() => void hcStatusQuery.refetch()}
              className="rounded-lg border border-border bg-surface px-2.5 py-1 text-xs font-medium text-fg-muted hover:text-fg hover:border-border-strong transition-colors cursor-pointer"
            >
              Test connection
            </button>
          </div>
        }
      >
        <form
          onSubmit={(e) => {
            e.preventDefault()
            if (!hcToken.trim()) return
            updateHardcoverMutation.mutate()
          }}
          className="space-y-3"
        >
          <div className="space-y-1">
            <label className="font-semibold text-fg" htmlFor="hc-token">Personal API token</label>
            <p className="text-sm text-fg-muted">
              Copy the Bearer token from your Hardcover API settings. Spine encrypts it at rest (AES-256-GCM).
            </p>
          </div>
          <div className="flex flex-col sm:flex-row gap-2.5">
            <input
              id="hc-token"
              type="password"
              value={hcToken}
              onChange={(e) => setHcToken(e.target.value)}
              placeholder={
                me?.user.hardcover_connected
                  ? 'Token saved (paste a new token to replace)'
                  : 'Paste your Hardcover API token...'
              }
              className="flex-1 rounded-lg border border-border bg-surface px-3 py-2 font-mono text-xs text-fg placeholder:font-sans placeholder:text-sm placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
            />
            <button
              type="submit"
              disabled={!hcToken.trim() || updateHardcoverMutation.isPending}
              className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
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
            <p className="text-xs text-danger-fg">{hcStatusQuery.data.error}</p>
          )}
          {updateHardcoverMutation.isError && (
            <p className="text-xs text-danger-fg">{updateHardcoverMutation.error.message}</p>
          )}
        </form>

        <div className="space-y-3 pt-2">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="max-w-prose space-y-1">
              <h3 className="font-semibold text-fg">Reading status</h3>
              <p className="text-sm text-fg-muted">
                Import Currently Reading and Finished for matched books without replacing progress from your devices.
              </p>
            </div>
            <button
              type="button"
              disabled={!hardcoverConnected || importHardcoverStatusMutation.isPending}
              onClick={() => importHardcoverStatusMutation.mutate()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-3.5 py-2 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer shrink-0"
            >
              {importHardcoverStatusMutation.isPending ? (
                <>
                  <Loader2 className="h-3.5 w-3.5 animate-spin" />
                  Importing...
                </>
              ) : (
                <>
                  <Download className="h-3.5 w-3.5" />
                  Import reading status
                </>
              )}
            </button>
          </div>

          {hcImportResult && (
            <div className="flex items-center gap-2 rounded-lg border border-success-border bg-success-soft px-3.5 py-2.5 text-xs text-success-fg">
              <CheckCircle2 className="h-4 w-4 shrink-0" />
              <span>
                {hcImportResult.matched === 0
                  ? 'No Hardcover reading statuses matched books in your library.'
                  : `Matched ${hcImportResult.matched} ${hcImportResult.matched === 1 ? 'book' : 'books'}: updated ${hcImportResult.updated}, skipped ${hcImportResult.skipped} already in progress`}
              </span>
            </div>
          )}

          {importHardcoverStatusMutation.isError && (
            <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2 text-xs text-danger-fg">
              {importHardcoverStatusMutation.error.message}
            </p>
          )}
        </div>
      </SettingsSection>

      {/* 4. IMPORT EXISTING LIBRARY */}
      <SettingsSection
        title="Import existing library"
        description="Scan a BookOrbit or Calibre folder on the server for EPUBs. Spine checks file hashes for duplicates."
      >
        <div className="space-y-4">
          <form onSubmit={handleScan} className="flex flex-col sm:flex-row gap-2.5">
            <div className="relative flex-1">
              <FolderInput className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
              <input
                type="text"
                value={scanDir}
                onChange={(e) => setScanDir(e.target.value)}
                aria-label="Library folder on the server"
                placeholder="/data/bookorbit/books"
                className="w-full rounded-lg border border-border bg-surface py-2 pl-9 pr-3 font-mono text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
              />
            </div>
            <button
              type="submit"
              disabled={!scanDir.trim() || scanMutation.isPending || bulkImportMutation.isPending}
              className="inline-flex items-center justify-center gap-2 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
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
            <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
              {scanMutation.error.message}
            </p>
          )}

          {imported != null && (
            <p role="status" className={`rounded-lg border px-3.5 py-2.5 text-sm ${importErrors.length
              ? 'border-border bg-surface text-fg'
              : 'border-success-border bg-success-soft text-success-fg'}`}>
              Imported {imported} {imported === 1 ? 'book' : 'books'} into your library.
            </p>
          )}
          {importErrors.length > 0 && (
            <ul role="alert" className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
              {importErrors.map((error, i) => <li key={i}>{error}</li>)}
            </ul>
          )}

          {bulkImportMutation.isError && (
            <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
              {bulkImportMutation.error.message}
            </p>
          )}

          {candidates !== null && (
            <div className="space-y-3 pt-2">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <p className="text-xs text-fg-muted">
                  Found <span className="font-mono font-medium text-fg">{candidates.length}</span>{' '}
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
                      className="text-xs font-medium text-fg hover:underline cursor-pointer"
                    >
                      {selectedCount === importableCandidates.length
                        ? 'Deselect all'
                        : 'Select all new'}
                    </button>

                    <select
                      aria-label="Target shelf for import"
                      value={importShelfId}
                      onChange={(e) => setImportShelfId(e.target.value)}
                      className="max-w-full rounded-lg border border-border bg-surface px-2.5 py-1 text-xs text-fg focus:border-border-strong focus:outline-none"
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
                      disabled={selectedCount === 0 || bulkImportMutation.isPending || scanMutation.isPending}
                      onClick={() => bulkImportMutation.mutate()}
                      className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 cursor-pointer"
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
                <p className="text-sm text-fg-muted py-4 text-center">
                  No .epub files were found in that directory.
                </p>
              ) : (
                <div className="max-h-96 overflow-y-auto divide-y divide-border">
                  {candidates.map((c) => {
                    const checked = !c.already_imported && Boolean(selectedPaths[c.path])
                    const hcMatch = matchedHardcover[c.path]
                    return (
                      <div
                        key={c.path}
                        className={`flex flex-wrap items-center justify-between gap-3 py-3 text-sm ${
                          c.already_imported
                            ? 'opacity-55 bg-surface-sunken/50'
                            : 'hover:bg-fill-row-hover'
                        }`}
                      >
                        <label
                          className={`flex items-center gap-3 min-w-0 flex-1 basis-56 ${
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
                            className="h-4 w-4 rounded accent-primary shrink-0"
                          />
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                              <p className="font-medium text-fg truncate">
                                {c.title || c.file_name}
                              </p>
                              {hcMatch && !c.already_imported && (
                                <span className="inline-flex max-w-full items-center gap-1 text-xs font-medium text-primary">
                                  <Sparkles className="h-3 w-3 shrink-0" />
                                  <span className="truncate">{hcMatch.book.title}</span>
                                  {hcMatch.edition && (
                                    <span className="text-xs text-fg-muted shrink-0">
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
                                    className="ml-0.5 rounded-full p-0.5 hover:bg-fill-hover cursor-pointer"
                                  >
                                    <X className="h-2.5 w-2.5" />
                                  </button>
                                </span>
                              )}
                            </div>
                            <p className="text-xs text-fg-muted truncate">
                              {(c.authors ?? []).join(', ') || c.file_name}
                              {c.isbn13 ? ` · ${c.isbn13}` : ''}
                            </p>
                          </div>
                        </label>

                        <div className="flex items-center gap-2.5 shrink-0">
                          <span className="font-mono text-xs text-fg-subtle tabular-nums">
                            {formatBytes(c.size_bytes)}
                          </span>
                          {c.already_imported ? (
                            <span className="text-xs text-fg-muted">
                              Imported
                            </span>
                          ) : (
                            <button
                              type="button"
                              onClick={() => setMatchingCandidate(c)}
                              className={`inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                                hcMatch
                                  ? 'border-border-strong bg-fill-selected text-fg'
                                  : 'border-border bg-surface text-fg-muted hover:border-border-strong hover:text-fg'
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
      </SettingsSection>

      {/* 5. ACCOUNT PROFILE */}
      <SettingsSection title="Account">
        <form
          onSubmit={(e) => {
            e.preventDefault()
            updateProfileMutation.mutate()
          }}
          className="space-y-4"
        >
          <div className="grid gap-4 sm:grid-cols-2">
            <div>
              <label
                className="block text-xs font-medium text-fg-muted mb-1"
                htmlFor="profile-display-name"
              >
                Display name
              </label>
              <input
                id="profile-display-name"
                type="text"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
                className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg focus:border-border-strong focus:outline-none"
              />
            </div>

            <div>
              <label
                className="block text-xs font-medium text-fg-muted mb-1"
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
                className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
              />
            </div>
          </div>

          {updateProfileMutation.isError && (
            <p className="text-xs text-danger-fg">{updateProfileMutation.error.message}</p>
          )}

          <div className="flex justify-end">
            <button
              type="submit"
              disabled={updateProfileMutation.isPending}
              className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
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
      </SettingsSection>

      {/* 6. SYSTEM HEALTH (ADMIN ONLY) */}
      {isAdmin && (
        <SettingsSection
          title="System health"
          action={
            <button
              type="button"
              disabled={adminHealthQuery.isFetching}
              onClick={() => void adminHealthQuery.refetch()}
              className="inline-flex cursor-pointer items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline"
            >
              <RefreshCw
                className={`h-3.5 w-3.5 ${adminHealthQuery.isFetching ? 'animate-spin' : ''}`}
              />
              Refresh
            </button>
          }
        >
          <div>
            {adminHealthQuery.isError ? (
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
                Failed to check system health: {adminHealthQuery.error.message}
              </p>
            ) : adminHealthQuery.isLoading || !adminHealthQuery.data ? (
              <div className="text-sm text-fg-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Checking service health...
              </div>
            ) : (
              <div className="grid gap-6 sm:grid-cols-2 xl:grid-cols-4">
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
        </SettingsSection>
      )}

      {/* 7. BACKGROUND JOBS (RIVER) - ADMIN ONLY */}
      {isAdmin && (
        <SettingsSection
          title="Background jobs (River)"
          count={adminJobs.length}
          action={
            <button
              type="button"
              disabled={adminJobsQuery.isFetching}
              onClick={() => void adminJobsQuery.refetch()}
              className="inline-flex cursor-pointer items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline"
            >
              <RefreshCw
                className={`h-3.5 w-3.5 ${adminJobsQuery.isFetching ? 'animate-spin' : ''}`}
              />
              Refresh
            </button>
          }
        >
          {retryJobMutation.isError && (
            <div>
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2 text-xs text-danger-fg">
                Failed to retry job: {retryJobMutation.error.message}
              </p>
            </div>
          )}

          {adminJobsQuery.isLoading ? (
            <div className="text-sm text-fg-muted flex items-center gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Loading background jobs...
            </div>
          ) : adminJobsQuery.isError ? (
            <div>
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
                Could not load background jobs: {adminJobsQuery.error.message}
              </p>
            </div>
          ) : adminJobs.length === 0 ? (
            <div className="text-sm text-fg-muted">
              No recent background jobs recorded.
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-xs [&_tr>:first-child]:pl-0 [&_tr>:last-child]:pr-0">
                <thead>
                  <tr className="border-b border-border font-medium text-fg-muted">
                    <th className="px-4 py-2.5">Kind</th>
                    <th className="px-4 py-2.5">State</th>
                    <th className="px-4 py-2.5">Attempts</th>
                    <th className="px-4 py-2.5">Timestamp</th>
                    <th className="px-4 py-2.5">Error</th>
                    <th className="px-4 py-2.5 text-right">Action</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border">
                  {adminJobs.map((job) => {
                    const canRetry =
                      job.state === 'discarded' ||
                      job.state === 'retryable' ||
                      job.state === 'cancelled'
                    const retrying =
                      retryJobMutation.isPending && retryJobMutation.variables === job.id
                    const latestError =
                      job.errors && job.errors.length > 0 ? job.errors[job.errors.length - 1] : ''
                    const ts = job.finalized_at || job.attempted_at || job.created_at
                    return (
                      <tr key={job.id} className="hover:bg-fill-row-hover">
                        <td className="px-4 py-2.5 whitespace-nowrap">
                          <span className="font-mono font-medium text-fg">{job.kind}</span>
                          <span className="ml-1.5 font-mono text-[11px] text-fg-subtle">
                            #{job.id}
                          </span>
                        </td>
                        <td className="px-4 py-2.5 whitespace-nowrap">
                          <JobState state={job.state} />
                        </td>
                        <td className="px-4 py-2.5 font-mono text-fg-muted tabular-nums whitespace-nowrap">
                          {job.attempt}/{job.max_attempts}
                        </td>
                        <td
                          title={formatDateTime(ts)}
                          className="px-4 py-2.5 font-mono text-fg-muted tabular-nums whitespace-nowrap"
                        >
                          {formatRelativeTime(ts) || '—'}
                        </td>
                        <td className="px-4 py-2.5 max-w-[240px]">
                          {latestError ? (
                            <span
                              title={latestError}
                              className="block truncate font-mono text-[11px] text-danger-fg"
                            >
                              {latestError}
                            </span>
                          ) : (
                            <span className="text-fg-subtle">—</span>
                          )}
                        </td>
                        <td className="px-4 py-2.5 text-right whitespace-nowrap">
                          {canRetry ? (
                            <button
                              type="button"
                              disabled={retrying}
                              onClick={() => retryJobMutation.mutate(job.id)}
                              className="inline-flex items-center gap-1 rounded-lg border border-border bg-surface px-2.5 py-1 text-[11px] font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
                            >
                              {retrying ? (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              ) : (
                                <RotateCcw className="h-3 w-3" />
                              )}
                              Retry
                            </button>
                          ) : (
                            <span className="text-fg-subtle">—</span>
                          )}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}
        </SettingsSection>
      )}

      {/* 8. HOUSEHOLD USERS (ADMIN ONLY) */}
      {isAdmin && (
        <SettingsSection
          title="Household members"
          description="Everyone shares the catalog. Each member has their own reading progress, shelves, KOSync login and OPDS feed."
        >
          {deleteUserMutation.isError && (
            <p role="alert" className="text-sm text-danger-fg">{deleteUserMutation.error.message}</p>
          )}
          {usersQuery.isLoading ? (
            <div className="text-sm text-fg-muted flex items-center gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Loading users...
            </div>
          ) : (
            (usersQuery.data ?? []).map((u) => (
              <div
                key={u.id}
                className="flex flex-wrap items-center justify-between gap-3 wrap-anywhere"
              >
                <div className="flex items-center gap-3 min-w-0">
                  <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full border border-border bg-fill-muted text-xs font-semibold text-fg">
                    {(u.display_name || u.username).slice(0, 1).toUpperCase()}
                  </div>
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-x-2">
                      <p className="text-sm font-medium text-fg truncate">
                        {u.display_name || u.username}
                      </p>
                      <span className="text-xs text-fg-subtle">@{u.username}</span>
                      {u.role === 'admin' && (
                        <span className="inline-flex items-center gap-1 text-xs font-medium text-primary">
                          <Shield className="h-3 w-3" />
                          Admin
                        </span>
                      )}
                    </div>
                    <p className="text-xs text-fg-subtle">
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
                    className="inline-flex items-center gap-1 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg-muted hover:border-danger-border hover:bg-danger-soft hover:text-danger-fg transition-colors cursor-pointer"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                    Remove
                  </button>
                )}
              </div>
            ))
          )}

          {/* Add Household Member Form */}
          <form
            onSubmit={(e) => {
              e.preventDefault()
              if (!newUserUsername.trim() || !newUserPassword) return
              createUserMutation.mutate()
            }}
            className="space-y-4 pt-3"
          >
            <h3 className="font-semibold text-fg">Add a household member</h3>

            <div className="grid gap-3.5 sm:grid-cols-2">
              <div>
                <label className="block text-xs font-medium text-fg-muted mb-1" htmlFor="nu-user">
                  Username
                </label>
                <input
                  id="nu-user"
                  type="text"
                  required
                  value={newUserUsername}
                  onChange={(e) => setNewUserUsername(e.target.value)}
                  placeholder="partner"
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              <div>
                <label
                  className="block text-xs font-medium text-fg-muted mb-1"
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
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              <div>
                <label className="block text-xs font-medium text-fg-muted mb-1" htmlFor="nu-pass">
                  Password
                </label>
                <input
                  id="nu-pass"
                  type="password"
                  required
                  value={newUserPassword}
                  onChange={(e) => setNewUserPassword(e.target.value)}
                  placeholder="Minimum 8 characters"
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              <div>
                <label className="block text-xs font-medium text-fg-muted mb-1" htmlFor="nu-role">
                  Role
                </label>
                <select
                  id="nu-role"
                  value={newUserRole}
                  onChange={(e) => setNewUserRole(e.target.value as 'member' | 'admin')}
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg focus:border-border-strong focus:outline-none"
                >
                  <option value="member">Member</option>
                  <option value="admin">Admin</option>
                </select>
              </div>
            </div>

            {createUserMutation.isError && (
              <p className="text-xs text-danger-fg">{createUserMutation.error.message}</p>
            )}

            <div className="flex justify-end">
              <button
                type="submit"
                disabled={
                  !newUserUsername.trim() || !newUserPassword || createUserMutation.isPending
                }
                className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                {createUserMutation.isPending && <Loader2 className="h-4 w-4 animate-spin" />}
                Create user
              </button>
            </div>
          </form>
        </SettingsSection>
      )}

      {/* Hardcover Picker Modal for BookOrbit Scan Candidates */}
      <Modal
        open={Boolean(matchingCandidate)}
        onClose={() => setMatchingCandidate(null)}
        title="Match Hardcover edition"
        subtitle={
          matchingCandidate
            ? `${matchingCandidate.title || matchingCandidate.file_name}${(matchingCandidate.authors ?? []).length > 0 ? ` · ${(matchingCandidate.authors ?? []).join(', ')}` : ''}`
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

function SyncEventTableRow({ ev }: { ev: SyncEvent }) {
  const isWarningReject =
    !ev.accepted &&
    (ev.reject_reason?.toLowerCase().includes('0') ||
      ev.reject_reason?.toLowerCase().includes('zero') ||
      ev.reject_reason?.toLowerCase().includes('guard') ||
      ev.reject_reason?.toLowerCase().includes('stale') ||
      ev.reject_reason?.toLowerCase().includes('back'))

  return (
    <tr className="hover:bg-fill-row-hover">
      <td className="px-4 py-2.5 whitespace-nowrap">
        {ev.accepted ? (
          <span
            title="Accepted"
            className="inline-flex items-center gap-1.5 text-xs font-medium text-fg-muted"
          >
            <span className="h-2 w-2 rounded-full bg-success-solid shrink-0" />
            Accepted
          </span>
        ) : (
          <span
            title={ev.reject_reason || 'Blocked'}
            className={`inline-flex items-center gap-1 text-xs font-medium ${
              isWarningReject ? 'text-warning-fg' : 'text-danger-fg'
            }`}
          >
            {isWarningReject ? (
              <ShieldAlert className="h-3 w-3 shrink-0" />
            ) : (
              <AlertTriangle className="h-3 w-3 shrink-0" />
            )}
            <span className="max-w-[160px] truncate">{ev.reject_reason || 'Blocked'}</span>
          </span>
        )}
      </td>

      <td className="px-4 py-2.5 max-w-[260px]">
        {ev.book_id ? (
          <Link
            to={`/books/${ev.book_id}`}
            className="block truncate font-medium text-fg hover:underline"
            title={ev.book_title || 'View book'}
          >
            {ev.book_title || 'Untitled book'}
          </Link>
        ) : (
          <span className="text-fg-muted whitespace-nowrap">
            Unlinked (
            <code
              title={ev.document_hash}
              className="font-mono text-[11px] text-fg"
            >
              {ev.document_hash.slice(0, 8)}
            </code>
            )
          </span>
        )}
      </td>

      <td className="px-4 py-2.5 whitespace-nowrap">
        <span className="text-xs text-fg-muted">
          {ev.device || ev.device_id || (ev.document_hash === 'manual' ? 'Web' : 'Unknown device')}
        </span>
      </td>

      <td
        title={ev.progress_locator || undefined}
        className="px-4 py-2.5 text-right whitespace-nowrap"
      >
        <span className="font-mono text-xs font-medium text-fg tabular-nums">
          {formatPercent(ev.percentage)}
        </span>
      </td>

      <td
        title={formatDateTime(ev.created_at)}
        className="px-4 py-2.5 text-right font-mono text-xs text-fg-subtle tabular-nums whitespace-nowrap"
      >
        {formatRelativeTime(ev.created_at) || '—'}
      </td>
    </tr>
  )
}

function UnlinkedKOSyncRow({
  item,
  linking,
  deleting,
  onLink,
  onDelete,
}: {
  item: UnlinkedKOSyncProgress
  linking: boolean
  deleting: boolean
  onLink: (bookId: string) => void
  onDelete: () => void
}) {
  const [linkQuery, setLinkQuery] = useState('')
  const [debouncedQuery, setDebouncedQuery] = useState('')
  const [pickerActive, setPickerActive] = useState(false)
  const [selectedBook, setSelectedBook] = useState<{
    id: string
    title: string
    authors?: string
  } | null>(() =>
    item.suggested_book_id
      ? {
          id: item.suggested_book_id,
          title: item.suggested_book_title || 'Suggested match',
        }
      : null,
  )

  useEffect(() => {
    if (item.suggested_book_id && !selectedBook) {
      setSelectedBook({
        id: item.suggested_book_id,
        title: item.suggested_book_title || 'Suggested match',
      })
    }
    // Only pre-fill when a suggestion becomes available and user hasn't picked one yet
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [item.suggested_book_id, item.suggested_book_title])

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedQuery(linkQuery.trim())
    }, 200)
    return () => window.clearTimeout(timer)
  }, [linkQuery])

  const bookSearchQuery = useQuery({
    queryKey: ['books', 'unlinked-link-picker', debouncedQuery],
    queryFn: () => api.listBooks({ q: debouncedQuery || undefined, limit: 15 }),
    enabled: pickerActive || debouncedQuery.length > 0,
  })

  const searchResults = bookSearchQuery.data?.books ?? []
  const showResults = pickerActive || linkQuery.trim().length > 0
  const isSuggestedSelected =
    Boolean(item.suggested_book_id) && selectedBook?.id === item.suggested_book_id

  return (
    <div className="space-y-3 wrap-anywhere [&+div]:border-t [&+div]:border-border [&+div]:pt-4">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="space-y-1.5 min-w-0">
          {(item.title_hint || item.authors_hint) && (
            <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
              {item.title_hint && (
                <p className="text-sm font-medium text-fg leading-snug">{item.title_hint}</p>
              )}
              {item.authors_hint && <p className="text-xs text-fg-muted">{item.authors_hint}</p>}
            </div>
          )}

          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 min-w-0">
            <code
              title={item.document_hash}
              className="font-mono text-xs text-fg-muted"
            >
              {item.document_hash.slice(0, 12)}
            </code>
            <span className="text-xs font-medium text-fg">
              {item.device || item.device_id || 'Unknown device'}
            </span>
            <span className="font-mono text-xs font-medium text-fg tabular-nums">
              {formatPercent(item.percentage)}
            </span>
            <span
              title={formatDateTime(item.updated_at)}
              className="font-mono text-xs text-fg-subtle tabular-nums"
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
                className="inline-flex items-center gap-1 text-xs font-medium text-success-fg"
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
          className="inline-flex items-center gap-1 rounded-lg border border-border bg-surface px-2.5 py-1 text-xs font-medium text-fg-muted hover:border-danger-border hover:bg-danger-soft hover:text-danger-fg disabled:opacity-50 transition-colors cursor-pointer"
        >
          {deleting ? (
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
          ) : (
            <Trash2 className="h-3.5 w-3.5" />
          )}
          Delete
        </button>
      </div>

      {/* Selected target + lazy live-search picker */}
      <div className="space-y-2">
        <div className="flex flex-col sm:flex-row gap-2">
          <div className="relative flex-1 min-w-0">
            <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-fg-subtle" />
            <input
              type="text"
              value={linkQuery}
              onFocus={() => setPickerActive(true)}
              onChange={(e) => {
                setLinkQuery(e.target.value)
                setPickerActive(true)
              }}
              placeholder="Search library book to link..."
              aria-label="Search library book to link"
              disabled={linking}
              className="w-full rounded-lg border border-border bg-surface py-1.5 pl-8 pr-8 text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none disabled:opacity-50"
            />
            {(linkQuery || pickerActive) && (
              <button
                type="button"
                aria-label="Close book search"
                onClick={() => {
                  setLinkQuery('')
                  setPickerActive(false)
                }}
                className="absolute right-2 top-1/2 -translate-y-1/2 text-fg-subtle hover:text-fg cursor-pointer"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            )}
          </div>

          <button
            type="button"
            disabled={!selectedBook || linking}
            onClick={() => selectedBook && onLink(selectedBook.id)}
            className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer shrink-0"
          >
            {linking ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
            ) : (
              <Link2 className="h-3.5 w-3.5" />
            )}
            Link to book
          </button>
        </div>

        {selectedBook && (
          <div className="flex items-center justify-between gap-2 rounded-lg border border-border-strong bg-surface-sunken px-3 py-1.5 text-xs">
            <div className="flex items-center gap-2 min-w-0">
              {isSuggestedSelected ? (
                <Sparkles className="h-3.5 w-3.5 text-success-fg shrink-0" />
              ) : (
                <Check className="h-3.5 w-3.5 text-fg shrink-0" />
              )}
              <span className="font-medium text-fg truncate">{selectedBook.title}</span>
              {selectedBook.authors && (
                <span className="text-fg-muted truncate hidden sm:inline">
                  · {selectedBook.authors}
                </span>
              )}
            </div>
            <button
              type="button"
              onClick={() => setSelectedBook(null)}
              aria-label="Clear selected book"
              className="rounded p-0.5 text-fg-subtle hover:bg-fill-hover hover:text-fg cursor-pointer shrink-0"
            >
              <X className="h-3 w-3" />
            </button>
          </div>
        )}

        {showResults && (
          <div className="rounded-lg border border-border bg-surface overflow-hidden">
            {bookSearchQuery.isFetching && searchResults.length === 0 ? (
              <div className="flex items-center gap-2 px-3 py-2.5 text-xs text-fg-muted">
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                Searching library...
              </div>
            ) : bookSearchQuery.isError ? (
              <p className="px-3 py-2.5 text-xs text-danger-fg">
                {bookSearchQuery.error.message}
              </p>
            ) : searchResults.length === 0 ? (
              <p className="px-3 py-2.5 text-xs text-fg-muted">
                No matching books found{debouncedQuery ? ` for “${debouncedQuery}”` : ''}.
              </p>
            ) : (
              <div className="max-h-52 overflow-y-auto divide-y divide-border">
                {searchResults.map((b) => {
                  const isSelected = selectedBook?.id === b.book.id
                  const authors = formatAuthors(b.book)
                  return (
                    <button
                      key={b.book.id}
                      type="button"
                      onClick={() => {
                        setSelectedBook({
                          id: b.book.id,
                          title: b.book.title,
                          authors,
                        })
                        setLinkQuery('')
                        setPickerActive(false)
                      }}
                      className={`flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs transition-colors cursor-pointer ${
                        isSelected ? 'bg-fill-selected' : 'hover:bg-fill-row-hover'
                      }`}
                    >
                      <div className="min-w-0">
                        <p className="font-medium text-fg truncate">
                          {b.book.id === item.suggested_book_id ? '★ ' : ''}
                          {b.book.title}
                        </p>
                        <p className="text-[11px] text-fg-muted truncate">
                          {authors}
                          {b.book.published_year ? ` · ${b.book.published_year}` : ''}
                        </p>
                      </div>
                      {isSelected && <Check className="h-3.5 w-3.5 text-fg shrink-0" />}
                    </button>
                  )
                })}
              </div>
            )}
          </div>
        )}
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
      ? 'bg-success-solid'
      : tone === 'amber'
        ? 'bg-warning-solid'
        : 'bg-danger-solid'

  const labelClass =
    tone === 'green'
      ? 'text-success-fg'
      : tone === 'amber'
        ? 'text-warning-fg'
        : 'text-danger-fg'

  return (
    <div className="min-w-0 space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <span className="text-sm font-medium text-fg">{name}</span>
        <span className={`inline-flex items-center gap-1.5 text-xs font-medium ${labelClass}`}>
          <span className={`h-2 w-2 rounded-full ${dotClass}`} />
          {statusLabel}
        </span>
      </div>
      <p title={detail} className="wrap-anywhere text-xs leading-relaxed text-fg-muted">
        {detail}
      </p>
    </div>
  )
}

function JobState({ state }: { state: RiverJob['state'] }) {
  const cls =
    state === 'completed'
      ? 'text-success-fg'
      : state === 'discarded' || state === 'cancelled'
        ? 'text-danger-fg'
        : 'text-warning-fg'

  return (
    <span className={`text-xs font-medium capitalize ${cls}`}>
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
        <span className="text-xs font-medium text-fg-muted">{label}</span>
        {copied && <span role="status" className="text-xs font-medium text-success-fg">Copied</span>}
      </div>
      <div className="flex items-center gap-1.5 rounded-md bg-surface-sunken pl-3 pr-1 py-1">
        <code className="flex-1 truncate font-mono text-xs text-fg select-all">
          {value || '—'}
        </code>
        <button
          type="button"
          onClick={handleCopy}
          disabled={!value}
          aria-label={`Copy ${label}`}
          className="rounded-md p-2 text-primary hover:bg-fill-hover hover:text-fg disabled:opacity-40 transition-colors cursor-pointer"
        >
          {copied ? (
            <Check className="h-3.5 w-3.5 text-success-fg" />
          ) : (
            <Copy className="h-3.5 w-3.5" />
          )}
        </button>
      </div>
      {hint && <p className="text-xs text-fg-subtle">{hint}</p>}
    </div>
  )
}
