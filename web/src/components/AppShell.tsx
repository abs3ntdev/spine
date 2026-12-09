import { useState, type FormEvent, type ReactNode } from 'react'
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BookMarked,
  BookOpen,
  BookOpenCheck,
  Compass,
  Layers,
  LogOut,
  Menu,
  Moon,
  Plus,
  Settings,
  Sun,
  Upload,
  Users,
  X,
} from 'lucide-react'
import { api } from '../lib/api'
import { useTheme } from '../lib/theme'
import type { User } from '../lib/types'
import { UploadModal } from './UploadModal'

interface AppShellProps {
  user: User
  children: ReactNode
}

export function AppShell({ user, children }: AppShellProps) {
  const location = useLocation()
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const qc = useQueryClient()
  const { theme, toggleTheme } = useTheme()

  const [mobileOpen, setMobileOpen] = useState(false)
  const [uploadOpen, setUploadOpen] = useState(false)
  const [addingShelf, setAddingShelf] = useState(false)
  const [shelfName, setShelfName] = useState('')
  const [shelfShared, setShelfShared] = useState(false)

  const shelvesQuery = useQuery({
    queryKey: ['shelves'],
    queryFn: api.listShelves,
  })
  const shelves = shelvesQuery.data ?? []

  const createShelfMutation = useMutation({
    mutationFn: () => api.createShelf({ name: shelfName.trim(), is_shared: shelfShared }),
    onSuccess: (created) => {
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      setShelfName('')
      setShelfShared(false)
      setAddingShelf(false)
      if (created?.id) {
        navigate(`/?shelf_id=${created.id}`)
      }
    },
  })

  const logoutMutation = useMutation({
    mutationFn: api.logout,
    onSuccess: () => {
      qc.clear()
      navigate('/login', { replace: true })
    },
  })

  const handleCreateShelf = (e: FormEvent) => {
    e.preventDefault()
    if (!shelfName.trim()) return
    createShelfMutation.mutate()
  }

  const activeShelfId = location.pathname === '/' ? searchParams.get('shelf_id') : null

  const navItems = [
    {
      to: '/',
      label: 'Library',
      icon: BookOpen,
      active: location.pathname === '/' && !activeShelfId,
    },
    {
      to: '/series',
      label: 'Series',
      icon: Layers,
      active: location.pathname.startsWith('/series'),
    },
    {
      to: '/log',
      label: 'Reading Log',
      icon: BookOpenCheck,
      active: location.pathname.startsWith('/log'),
    },
    {
      to: '/acquire',
      label: 'Acquire',
      icon: Compass,
      active: location.pathname.startsWith('/acquire'),
    },
    {
      to: '/settings',
      label: 'Settings',
      icon: Settings,
      active: location.pathname.startsWith('/settings'),
    },
  ]

  const personalShelves = shelves.filter((s) => !s.is_shared)
  const sharedShelves = shelves.filter((s) => s.is_shared)

  const railContent = (
    <div className="flex h-full flex-col bg-surface border-r border-rule">
      {/* Brand Header */}
      <div className="flex items-center justify-between px-5 pt-6 pb-4">
        <Link
          to="/"
          onClick={() => setMobileOpen(false)}
          className="flex items-baseline gap-2 group"
        >
          <span className="font-serif text-2xl font-medium tracking-[-0.02em] text-ink">
            spine
          </span>
          <span className="h-1.5 w-1.5 rounded-full bg-cloth" />
        </Link>
        <button
          type="button"
          onClick={() => setMobileOpen(false)}
          className="rounded-md p-1 text-ink-muted hover:text-ink lg:hidden cursor-pointer"
          aria-label="Close navigation"
        >
          <X className="h-5 w-5" />
        </button>
      </div>

      {/* Upload CTA */}
      <div className="px-4 pb-4">
        <button
          type="button"
          onClick={() => {
            setMobileOpen(false)
            setUploadOpen(true)
          }}
          className="flex w-full items-center justify-center gap-2 rounded-md bg-cloth px-3.5 py-2 text-sm font-medium text-white hover:bg-cloth-hover transition-colors cursor-pointer"
        >
          <Upload className="h-4 w-4" />
          Upload EPUB
        </button>
      </div>

      {/* Primary Nav + Shelves */}
      <nav className="flex-1 overflow-y-auto px-3 pb-4 space-y-6">
        <div className="space-y-0.5">
          {navItems.map((item) => {
            const Icon = item.icon
            return (
              <Link
                key={item.to}
                to={item.to}
                onClick={() => setMobileOpen(false)}
                className={`flex items-center gap-2.5 rounded-md px-3 py-2 text-sm font-medium transition-colors ${
                  item.active
                    ? 'bg-card text-ink shadow-[0_1px_2px_rgba(0,0,0,0.05)] border border-rule/80'
                    : 'text-ink-muted hover:bg-paper/60 hover:text-ink border border-transparent'
                }`}
              >
                <Icon className={`h-4 w-4 ${item.active ? 'text-cloth' : 'text-ink-faint'}`} />
                {item.label}
              </Link>
            )
          })}
        </div>

        {/* Shelves Section */}
        <div className="space-y-2">
          <div className="flex items-center justify-between px-3">
            <span className="text-xs font-medium text-ink-faint">Shelves</span>
            <button
              type="button"
              onClick={() => setAddingShelf((v) => !v)}
              className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-xs font-medium text-cloth hover:bg-cloth-soft transition-colors cursor-pointer"
            >
              <Plus className="h-3.5 w-3.5" />
              New shelf
            </button>
          </div>

          {addingShelf && (
            <form
              onSubmit={handleCreateShelf}
              className="mx-1.5 rounded-md border border-rule bg-card p-2.5 space-y-2"
            >
              <input
                type="text"
                autoFocus
                value={shelfName}
                onChange={(e) => setShelfName(e.target.value)}
                placeholder="Shelf name..."
                className="w-full rounded border border-rule bg-paper px-2.5 py-1.5 text-xs text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
              />
              <label className="flex items-center gap-2 text-xs text-ink-muted cursor-pointer">
                <input
                  type="checkbox"
                  checked={shelfShared}
                  onChange={(e) => setShelfShared(e.target.checked)}
                  className="rounded accent-cloth"
                />
                Shared with household
              </label>
              {createShelfMutation.isError && (
                <p className="text-[11px] text-wax">{createShelfMutation.error.message}</p>
              )}
              <div className="flex items-center justify-end gap-1.5 pt-0.5">
                <button
                  type="button"
                  onClick={() => {
                    setAddingShelf(false)
                    setShelfName('')
                  }}
                  className="rounded px-2 py-1 text-xs text-ink-muted hover:text-ink cursor-pointer"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={!shelfName.trim() || createShelfMutation.isPending}
                  className="rounded bg-cloth px-2.5 py-1 text-xs font-medium text-white hover:bg-cloth-hover disabled:opacity-50 cursor-pointer"
                >
                  Create
                </button>
              </div>
            </form>
          )}

          {shelves.length === 0 ? (
            <p className="px-3 text-xs text-ink-faint">No shelves yet.</p>
          ) : (
            <div className="space-y-3">
              {personalShelves.length > 0 && (
                <div className="space-y-0.5">
                  {personalShelves.map((shelf) => {
                    const isActive = activeShelfId === shelf.id
                    return (
                      <Link
                        key={shelf.id}
                        to={`/?shelf_id=${shelf.id}`}
                        onClick={() => setMobileOpen(false)}
                        className={`flex items-center justify-between gap-2 rounded-md px-3 py-1.5 text-sm transition-colors ${
                          isActive
                            ? 'bg-card text-ink font-medium border border-rule/80'
                            : 'text-ink-muted hover:bg-paper/60 hover:text-ink border border-transparent'
                        }`}
                      >
                        <span className="flex items-center gap-2 min-w-0">
                          <BookMarked
                            className={`h-3.5 w-3.5 shrink-0 ${isActive ? 'text-cloth' : 'text-ink-faint'}`}
                          />
                          <span className="truncate">{shelf.name}</span>
                        </span>
                        {shelf.book_count !== undefined && (
                          <span className="font-mono text-[11px] text-ink-faint tabular-nums">
                            {shelf.book_count}
                          </span>
                        )}
                      </Link>
                    )
                  })}
                </div>
              )}

              {sharedShelves.length > 0 && (
                <div className="space-y-0.5">
                  <p className="px-3 pt-1 text-[11px] text-ink-faint">Shared shelves</p>
                  {sharedShelves.map((shelf) => {
                    const isActive = activeShelfId === shelf.id
                    return (
                      <Link
                        key={shelf.id}
                        to={`/?shelf_id=${shelf.id}`}
                        onClick={() => setMobileOpen(false)}
                        className={`flex items-center justify-between gap-2 rounded-md px-3 py-1.5 text-sm transition-colors ${
                          isActive
                            ? 'bg-card text-ink font-medium border border-rule/80'
                            : 'text-ink-muted hover:bg-paper/60 hover:text-ink border border-transparent'
                        }`}
                      >
                        <span className="flex items-center gap-2 min-w-0">
                          <Users
                            className={`h-3.5 w-3.5 shrink-0 ${isActive ? 'text-gilt' : 'text-ink-faint'}`}
                          />
                          <span className="truncate">{shelf.name}</span>
                        </span>
                        {shelf.book_count !== undefined && (
                          <span className="font-mono text-[11px] text-ink-faint tabular-nums">
                            {shelf.book_count}
                          </span>
                        )}
                      </Link>
                    )
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      </nav>

      {/* Footer: Theme toggle & User */}
      <div className="border-t border-rule p-3.5 space-y-2.5">
        <button
          type="button"
          onClick={toggleTheme}
          className="flex w-full items-center justify-between rounded-md border border-rule bg-paper px-3 py-1.5 text-xs font-medium text-ink-muted hover:text-ink hover:border-rule-strong transition-colors cursor-pointer"
        >
          <span className="flex items-center gap-2">
            {theme === 'dark' ? (
              <Moon className="h-3.5 w-3.5 text-gilt" />
            ) : (
              <Sun className="h-3.5 w-3.5 text-gilt" />
            )}
            {theme === 'dark' ? 'E-Ink Dark' : 'Warm Paper'}
          </span>
          <span className="text-[11px] text-ink-faint">Switch</span>
        </button>

        <div className="flex items-center justify-between gap-2 px-1">
          <div className="flex items-center gap-2.5 min-w-0">
            <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full bg-cloth text-xs font-semibold text-white">
              {(user.display_name || user.username).slice(0, 1).toUpperCase()}
            </div>
            <div className="min-w-0">
              <p className="text-xs font-medium text-ink truncate">
                {user.display_name || user.username}
              </p>
              <p className="text-[11px] text-ink-faint truncate">@{user.username}</p>
            </div>
          </div>
          <button
            type="button"
            onClick={() => logoutMutation.mutate()}
            title="Sign out"
            aria-label="Sign out"
            className="rounded-md p-1.5 text-ink-faint hover:bg-paper hover:text-wax transition-colors cursor-pointer"
          >
            <LogOut className="h-4 w-4" />
          </button>
        </div>
      </div>
    </div>
  )

  return (
    <div className="min-h-screen bg-paper text-ink flex">
      {/* Desktop Left Rail */}
      <aside className="hidden lg:block lg:w-64 lg:shrink-0">
        <div className="sticky top-0 h-screen">{railContent}</div>
      </aside>

      {/* Mobile Drawer */}
      {mobileOpen && (
        <div className="fixed inset-0 z-40 lg:hidden flex">
          <div
            className="fixed inset-0 bg-ink/40 dark:bg-black/65 backdrop-blur-[1px]"
            onClick={() => setMobileOpen(false)}
          />
          <div className="relative z-50 w-72 max-w-[85vw] h-full">{railContent}</div>
        </div>
      )}

      {/* Main Content */}
      <div className="flex-1 flex flex-col min-w-0">
        {/* Mobile Top Bar */}
        <header className="sticky top-0 z-30 flex items-center justify-between border-b border-rule bg-paper/95 backdrop-blur px-4 py-3 lg:hidden">
          <div className="flex items-center gap-3">
            <button
              type="button"
              onClick={() => setMobileOpen(true)}
              aria-label="Open menu"
              className="rounded-md p-1.5 text-ink-muted hover:bg-surface hover:text-ink cursor-pointer"
            >
              <Menu className="h-5 w-5" />
            </button>
            <Link to="/" className="font-serif text-xl font-medium tracking-[-0.02em] text-ink">
              spine
            </Link>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={toggleTheme}
              aria-label="Toggle theme"
              className="rounded-md p-1.5 text-ink-muted hover:bg-surface hover:text-ink cursor-pointer"
            >
              {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <button
              type="button"
              onClick={() => setUploadOpen(true)}
              className="inline-flex items-center gap-1.5 rounded-md bg-cloth px-3 py-1.5 text-xs font-medium text-white hover:bg-cloth-hover cursor-pointer"
            >
              <Upload className="h-3.5 w-3.5" />
              Upload
            </button>
          </div>
        </header>

        <main className="flex-1 w-full max-w-[1320px] mx-auto px-5 sm:px-8 lg:px-10 py-7 sm:py-9">
          {children}
        </main>
      </div>

      <UploadModal
        open={uploadOpen}
        onClose={() => setUploadOpen(false)}
        shelves={shelves}
        defaultShelfId={activeShelfId ?? ''}
      />
    </div>
  )
}
