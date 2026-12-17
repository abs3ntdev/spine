import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertCircle,
  AlertTriangle,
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
  ShieldAlert,
  Sparkles,
  Tablet,
  Trash2,
  UserPlus,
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

function SettingsCard({
  title,
  description,
  action,
  badge,
  children,
}: {
  title: string
  description: string
  action?: ReactNode
  badge?: ReactNode
  children: ReactNode
}) {
  return (
    <section className="overflow-hidden rounded-xl border border-border bg-surface-raised">
      <div className="flex flex-wrap items-start justify-between gap-3 border-b border-border px-6 py-4">
        <div className="space-y-0.5 min-w-0">
          <div className="flex items-center gap-2 flex-wrap">
            <h2 className="font-display text-lg text-fg">{title}</h2>
            {badge}
          </div>
          <p className="text-xs text-fg-muted">{description}</p>
        </div>
        {action && <div className="shrink-0">{action}</div>}
      </div>
      <div className="divide-y divide-border">{children}</div>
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
      setUnlinkedBanner('Linked sideloaded progress to your library volume.')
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
    <div className="max-w-[960px] space-y-6">
      <header className="border-b border-border pb-5 space-y-1">
        <h1 className="font-display text-3xl sm:text-[34px] tracking-[-0.02em] text-fg leading-tight">
          Settings
        </h1>
        <p className="text-sm text-fg-muted">
          Configure e-ink reader sync, OPDS feeds, Hardcover integration, and household access.
        </p>
      </header>

      {/* 1. DEVICES & SYNC */}
      <SettingsCard
        title="Devices & sync"
        description="Check recent activity or set up KOReader, CrossPoint and OPDS."
        action={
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
            className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-1.5 text-xs font-medium text-fg-muted hover:border-border-strong hover:text-fg transition-colors cursor-pointer"
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${rotateOpdsMutation.isPending ? 'animate-spin' : ''}`}
            />
            Rotate OPDS token
          </button>
        }
      >
        {rotateOpdsMutation.isError && (
          <p role="alert" className="px-6 pt-4 text-sm text-danger-fg">{rotateOpdsMutation.error.message}</p>
        )}
        <DeviceActivity userId={user.id} />
        {/* KOReader + CrossPoint Row */}
        <div className="grid gap-6 p-6 md:grid-cols-2">
          {/* KOReader Column */}
          <div className="flex flex-col justify-between space-y-5">
            <div className="space-y-4">
              <div className="flex items-start gap-3">
                <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-border bg-surface-sunken text-fg">
                  <BookOpen className="h-4 w-4" />
                </div>
                <div className="space-y-1.5 min-w-0">
                  <div>
                    <h3 className="text-sm font-semibold text-fg">KOReader</h3>
                    <p className="text-xs text-fg-muted">Kobo Libra Colour & full-color readers</p>
                  </div>
                  <div className="flex flex-wrap gap-1">
                    {(['Progress', 'Highlights · Bookmarks', 'Sessions', 'Shelf Sync'] as const).map(
                      (cap) => (
                        <span
                          key={cap}
                          className="rounded-md border border-border bg-surface-sunken px-2 py-0.5 text-[10px] font-medium text-fg-muted"
                        >
                          {cap}
                        </span>
                      ),
                    )}
                  </div>
                </div>
              </div>

              {/* Primary spine.koplugin Download Box */}
              <div id="spine-plugin" className="scroll-mt-20 rounded-xl border border-border bg-surface-sunken p-4 space-y-2.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono text-xs font-medium text-fg">spine.koplugin</span>
                  <span className="rounded-md bg-fill-selected px-2 py-0.5 text-[10px] font-medium text-fg">
                    All-in-one setup
                  </span>
                </div>
                <p className="text-[11px] leading-relaxed text-fg-muted">
                  Unzip into <code className="font-mono text-fg">koreader/plugins/</code> on your
                  Kobo and restart KOReader. Handles 2-way progress, highlights/bookmarks, reading
                  sessions, automatic shelf sync (<code className="font-mono text-fg">Kobo</code>{' '}
                  shelf), and in-plugin library downloads.
                </p>
                <input
                  type="password"
                  value={kopluginPassword}
                  onChange={(e) => setKopluginPassword(e.target.value)}
                  placeholder="Optional sync password to pre-bake credentials"
                  aria-label="Optional KOSync password for plugin"
                  className="w-full rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
                <button
                  type="button"
                  disabled={downloadPluginMutation.isPending}
                  onClick={() => downloadPluginMutation.mutate()}
                  className="flex w-full items-center justify-center gap-1.5 rounded-lg bg-primary px-3 py-2 text-xs font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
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
                  <p className="text-[11px] text-danger-fg">
                    {downloadPluginMutation.error.message}
                  </p>
                )}
              </div>
            </div>

            <div className="border-t border-border pt-4 space-y-3">
              <p className="text-xs font-medium text-fg-muted">Manual reference</p>
              <CopyField label="KOSync Server URL" value={me?.kosync_url ?? ''} />
              <CopyField
                label="Sync Username"
                value={me?.user.kosync_username ?? user.kosync_username}
              />
              <CopyField label="OPDS Standard Catalog URL" value={me?.opds_url ?? ''} />
            </div>
          </div>

          {/* CrossPoint Column */}
          <div className="space-y-4 md:border-l md:border-border md:pl-6">
            <div className="flex items-start gap-3">
              <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-border bg-surface-sunken text-fg">
                <Tablet className="h-4 w-4" />
              </div>
              <div className="space-y-1.5 min-w-0">
                <div>
                  <h3 className="text-sm font-semibold text-fg">CrossPoint</h3>
                  <p className="text-xs text-fg-muted">BOOX Picco & compact e-ink readers</p>
                </div>
                <div className="flex flex-wrap gap-1">
                  {(['Rich Progress', 'Clippings', 'Bookmarks', 'Sessions · v2'] as const).map(
                    (cap) => (
                      <span
                        key={cap}
                        className="rounded-md border border-border bg-surface-sunken px-2 py-0.5 text-[10px] font-medium text-fg-muted"
                      >
                        {cap}
                      </span>
                    ),
                  )}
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

        {/* Device Sync Password Row */}
        <form
          onSubmit={(e) => {
            e.preventDefault()
            if (!kosyncPassword) return
            updateKosyncMutation.mutate()
          }}
          className="p-6 space-y-3"
        >
          <div className="flex items-center gap-2">
            <KeyRound className="h-4 w-4 text-fg-muted" />
            <h3 className="text-sm font-medium text-fg">Device sync password (KOSync)</h3>
          </div>
          <p className="text-xs text-fg-muted">
            Separate from your web login password. Used by spine.koplugin on KOReader and CrossPoint
            sync settings.
          </p>
          <div className="flex flex-col sm:flex-row gap-2.5 pt-1">
            <input
              type="password"
              value={kosyncPassword}
              onChange={(e) => setKosyncPassword(e.target.value)}
              placeholder="Set or update device sync password..."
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
      </SettingsCard>

      {/* 2. UNLINKED SIDELOAD PROGRESS */}
      <SettingsCard
        title="Unlinked sideload progress"
        description="Reading progress synced from sideloaded EPUBs whose file hash is not matched to a Spine volume yet."
        badge={
          unlinkedItems.length > 0 ? (
            <span className="rounded-full border border-warning-border bg-warning-soft px-2 py-0.5 font-mono text-[11px] font-medium text-warning-fg tabular-nums">
              {unlinkedItems.length}
            </span>
          ) : undefined
        }
        action={
          <button
            type="button"
            disabled={unlinkedQuery.isFetching}
            onClick={() => void unlinkedQuery.refetch()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-1.5 text-xs font-medium text-fg-muted hover:border-border-strong hover:text-fg transition-colors cursor-pointer"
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
          <div className="px-6 py-3 space-y-2">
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
          <div className="p-6 text-sm text-fg-muted flex items-center gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Checking unlinked sideload progress...
          </div>
        ) : unlinkedItems.length === 0 ? (
          <div className="px-6 py-5 text-sm text-fg-muted">
            No unlinked progress yet. Sideloaded books synced from KOReader or CrossPoint appear
            here automatically so you can link them to a book in your library.
          </div>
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
      </SettingsCard>

      {/* 2B. RECENT DEVICE SYNCS */}
      <SettingsCard
        title="Recent device syncs"
        description="Latest reading progress updates received from KOReader, CrossPoint, and web."
        badge={
          syncEvents.length > 0 ? (
            <span className="rounded-md bg-fill-muted px-2 py-0.5 font-mono text-[11px] text-fg-muted tabular-nums">
              {syncEvents.length}
            </span>
          ) : undefined
        }
        action={
          <button
            type="button"
            disabled={syncEventsQuery.isFetching}
            onClick={() => void syncEventsQuery.refetch()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-1.5 text-xs font-medium text-fg-muted hover:border-border-strong hover:text-fg transition-colors cursor-pointer"
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${syncEventsQuery.isFetching ? 'animate-spin' : ''}`}
            />
            Refresh
          </button>
        }
      >
        {syncEventsQuery.isLoading ? (
          <div className="p-6 text-sm text-fg-muted flex items-center gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading recent device syncs...
          </div>
        ) : syncEventsQuery.isError ? (
          <div className="p-6">
            <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
              Could not load recent device syncs: {syncEventsQuery.error.message}
            </p>
          </div>
        ) : syncEvents.length === 0 ? (
          <div className="px-6 py-6 text-sm text-fg-muted flex items-center gap-2">
            <Activity className="h-4 w-4 text-fg-subtle shrink-0" />
            <span>No device sync events recorded yet.</span>
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="border-b border-border bg-surface-sunken font-medium text-fg-muted">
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
      </SettingsCard>

      {/* 3. HARDCOVER INTEGRATION */}
      <SettingsCard
        title="Hardcover integration"
        description="Connect your personal Hardcover API token for edition matching, cover search, and Want to Read sync."
        action={
          <div className="flex items-center gap-2">
            {hcStatusQuery.isFetching ? (
              <span className="inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-sunken px-2.5 py-1 text-xs text-fg-muted">
                <Loader2 className="h-3 w-3 animate-spin" />
                Checking...
              </span>
            ) : hcStatusQuery.data?.connected ? (
              <span className="inline-flex items-center gap-1.5 rounded-full border border-success-border bg-success-soft px-2.5 py-1 text-xs font-medium text-success-fg">
                <span className="h-1.5 w-1.5 rounded-full bg-success-solid" />
                Connected{hcStatusQuery.data.username ? ` · @${hcStatusQuery.data.username}` : ''}
              </span>
            ) : (
              <span className="inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-sunken px-2.5 py-1 text-xs text-fg-muted">
                <AlertCircle className="h-3 w-3 text-fg-subtle" />
                Not connected
              </span>
            )}
            <button
              type="button"
              onClick={() => void hcStatusQuery.refetch()}
              className="rounded-lg border border-border bg-surface px-2.5 py-1 text-xs font-medium text-fg-muted hover:text-fg hover:border-border-strong transition-colors cursor-pointer"
            >
              Test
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
          className="p-6 space-y-3"
        >
          <label className="flex items-center gap-2 text-sm font-medium text-fg" htmlFor="hc-token">
            <Sparkles className="h-4 w-4 text-fg-muted" />
            Personal Hardcover API token
          </label>
          <p className="text-xs text-fg-muted">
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

        <div className="p-6 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <h3 className="text-sm font-medium text-fg">Import reading status</h3>
              <p className="text-xs text-fg-muted">
                Pull Currently Reading and Finished statuses from Hardcover for matched books
                without overwriting active device progress.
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
                  ? 'Matched 0 books: no Hardcover reading statuses matched volumes in your library.'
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
      </SettingsCard>

      {/* 4. IMPORT EXISTING LIBRARY */}
      <SettingsCard
        title="Import existing library"
        description="Migrate EPUBs from an existing BookOrbit or Calibre folder on the server. Duplicates are detected by hash."
      >
        <div className="p-6 space-y-4">
          <form onSubmit={handleScan} className="flex flex-col sm:flex-row gap-2.5">
            <div className="relative flex-1">
              <FolderInput className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
              <input
                type="text"
                value={scanDir}
                onChange={(e) => setScanDir(e.target.value)}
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
                      className="rounded-lg border border-border bg-surface px-2.5 py-1 text-xs text-fg focus:border-border-strong focus:outline-none"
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
                <div className="max-h-96 overflow-y-auto rounded-lg border border-border divide-y divide-border">
                  {candidates.map((c) => {
                    const checked = !c.already_imported && Boolean(selectedPaths[c.path])
                    const hcMatch = matchedHardcover[c.path]
                    return (
                      <div
                        key={c.path}
                        className={`flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5 text-sm ${
                          c.already_imported
                            ? 'opacity-55 bg-surface-sunken/50'
                            : 'hover:bg-fill-row-hover'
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
                            className="h-4 w-4 rounded accent-primary shrink-0"
                          />
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                              <p className="font-medium text-fg truncate">
                                {c.title || c.file_name}
                              </p>
                              {hcMatch && !c.already_imported && (
                                <span className="inline-flex items-center gap-1 rounded-full border border-border-strong bg-fill-selected px-2 py-0.5 text-[11px] font-medium text-fg max-w-[260px]">
                                  <Sparkles className="h-3 w-3 shrink-0" />
                                  <span className="truncate">{hcMatch.book.title}</span>
                                  {hcMatch.edition && (
                                    <span className="font-mono text-[10px] text-fg-muted shrink-0">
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
                            <span className="rounded-full border border-border bg-surface-sunken px-2 py-0.5 text-[11px] text-fg-muted">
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
      </SettingsCard>

      {/* 5. ACCOUNT PROFILE */}
      <SettingsCard
        title="Account"
        description="Update your display name or web login password."
      >
        <form
          onSubmit={(e) => {
            e.preventDefault()
            updateProfileMutation.mutate()
          }}
          className="p-6 space-y-4"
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
      </SettingsCard>

      {/* 6. SYSTEM HEALTH (ADMIN ONLY) */}
      {isAdmin && (
        <SettingsCard
          title="System health"
          description="Live connectivity checks for PostgreSQL, Prowlarr, qBittorrent, and Hardcover."
          action={
            <button
              type="button"
              disabled={adminHealthQuery.isFetching}
              onClick={() => void adminHealthQuery.refetch()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-1.5 text-xs font-medium text-fg-muted hover:border-border-strong hover:text-fg transition-colors cursor-pointer"
            >
              <RefreshCw
                className={`h-3.5 w-3.5 ${adminHealthQuery.isFetching ? 'animate-spin' : ''}`}
              />
              Refresh
            </button>
          }
        >
          <div className="p-6">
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
        </SettingsCard>
      )}

      {/* 7. BACKGROUND JOBS (RIVER) - ADMIN ONLY */}
      {isAdmin && (
        <SettingsCard
          title="Background jobs (River)"
          description="Recent queued, running, completed, and failed background tasks."
          badge={
            <span className="rounded-md bg-fill-muted px-2 py-0.5 font-mono text-[11px] text-fg-muted tabular-nums">
              {adminJobs.length}
            </span>
          }
          action={
            <button
              type="button"
              disabled={adminJobsQuery.isFetching}
              onClick={() => void adminJobsQuery.refetch()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-1.5 text-xs font-medium text-fg-muted hover:border-border-strong hover:text-fg transition-colors cursor-pointer"
            >
              <RefreshCw
                className={`h-3.5 w-3.5 ${adminJobsQuery.isFetching ? 'animate-spin' : ''}`}
              />
              Refresh
            </button>
          }
        >
          {retryJobMutation.isError && (
            <div className="px-6 py-3">
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2 text-xs text-danger-fg">
                Failed to retry job: {retryJobMutation.error.message}
              </p>
            </div>
          )}

          {adminJobsQuery.isLoading ? (
            <div className="p-6 text-sm text-fg-muted flex items-center gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Loading background jobs...
            </div>
          ) : adminJobsQuery.isError ? (
            <div className="p-6">
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
                Could not load background jobs: {adminJobsQuery.error.message}
              </p>
            </div>
          ) : adminJobs.length === 0 ? (
            <div className="px-6 py-6 text-center text-sm text-fg-muted">
              No recent background jobs recorded.
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-xs">
                <thead>
                  <tr className="border-b border-border bg-surface-sunken font-medium text-fg-muted">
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
                          <JobStateBadge state={job.state} />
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
        </SettingsCard>
      )}

      {/* 8. HOUSEHOLD USERS (ADMIN ONLY) */}
      {isAdmin && (
        <SettingsCard
          title="Household users"
          description="Each person gets their own reading progress, KOSync credentials, OPDS feed, and personal shelves while sharing the book catalog."
        >
          {deleteUserMutation.isError && (
            <p role="alert" className="px-6 pt-4 text-sm text-danger-fg">{deleteUserMutation.error.message}</p>
          )}
          {usersQuery.isLoading ? (
            <div className="p-6 text-sm text-fg-muted flex items-center gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Loading users...
            </div>
          ) : (
            (usersQuery.data ?? []).map((u) => (
              <div
                key={u.id}
                className="flex flex-wrap items-center justify-between gap-3 px-6 py-3.5"
              >
                <div className="flex items-center gap-3 min-w-0">
                  <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full border border-border bg-fill-muted text-xs font-semibold text-fg">
                    {(u.display_name || u.username).slice(0, 1).toUpperCase()}
                  </div>
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      <p className="text-sm font-medium text-fg truncate">
                        {u.display_name || u.username}
                      </p>
                      <span className="text-xs text-fg-subtle">@{u.username}</span>
                      {u.role === 'admin' && (
                        <span className="inline-flex items-center gap-1 rounded-full border border-border bg-surface-sunken px-2 py-0.5 text-[11px] font-medium text-fg">
                          <Shield className="h-3 w-3" />
                          Admin
                        </span>
                      )}
                    </div>
                    <p className="font-mono text-[11px] text-fg-subtle">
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
            className="p-6 space-y-4 bg-surface-sunken/40"
          >
            <div className="flex items-center gap-2">
              <UserPlus className="h-4 w-4 text-fg-muted" />
              <h3 className="text-sm font-medium text-fg">Add household member</h3>
            </div>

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
        </SettingsCard>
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
            className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-medium ${
              isWarningReject
                ? 'border-warning-border bg-warning-soft text-warning-fg'
                : 'border-danger-border bg-danger-soft text-danger-fg'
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
        <span className="inline-flex items-center rounded-md border border-border bg-surface-sunken px-2 py-0.5 text-[11px] font-medium text-fg-muted">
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
    <div className="px-6 py-4 space-y-3">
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
              className="rounded-md border border-border bg-surface-sunken px-2 py-0.5 font-mono text-xs text-fg"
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
                className="inline-flex items-center gap-1 rounded-full border border-success-border bg-success-soft px-2 py-0.5 text-[11px] font-medium text-success-fg"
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
    <div className="rounded-xl border border-border bg-surface p-3.5 space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <span className="text-sm font-medium text-fg">{name}</span>
        <span className={`inline-flex items-center gap-1.5 text-[11px] font-medium ${labelClass}`}>
          <span className={`h-2 w-2 rounded-full ${dotClass}`} />
          {statusLabel}
        </span>
      </div>
      <p title={detail} className="break-words font-mono text-xs leading-relaxed text-fg-muted">
        {detail}
      </p>
    </div>
  )
}

function JobStateBadge({ state }: { state: RiverJob['state'] }) {
  const cls =
    state === 'completed'
      ? 'border-success-border bg-success-soft text-success-fg'
      : state === 'discarded' || state === 'cancelled'
        ? 'border-danger-border bg-danger-soft text-danger-fg'
        : 'border-warning-border bg-warning-soft text-warning-fg'

  return (
    <span className={`inline-flex rounded-full border px-2 py-0.5 text-[11px] font-medium ${cls}`}>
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
        {copied && <span className="text-[11px] font-medium text-success-fg">Copied</span>}
      </div>
      <div className="flex items-center gap-1.5 rounded-lg border border-border bg-surface px-2.5 py-1.5">
        <code className="flex-1 truncate font-mono text-xs text-fg select-all">
          {value || '—'}
        </code>
        <button
          type="button"
          onClick={handleCopy}
          disabled={!value}
          aria-label={`Copy ${label}`}
          className="rounded-md p-1 text-fg-subtle hover:bg-fill-hover hover:text-fg disabled:opacity-40 transition-colors cursor-pointer"
        >
          {copied ? (
            <Check className="h-3.5 w-3.5 text-success-fg" />
          ) : (
            <Copy className="h-3.5 w-3.5" />
          )}
        </button>
      </div>
      {hint && <p className="text-[11px] text-fg-subtle">{hint}</p>}
    </div>
  )
}
