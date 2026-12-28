import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BookMarked,
  BookOpen,
  BookOpenCheck,
  Download,
  Layers,
  LogOut,
  Menu,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Plus,
  Search,
  Settings,
  Sun,
  Upload,
  Users,
  X,
} from 'lucide-react'
import { api } from '../lib/api'
import { setSession } from '../lib/session'
import { useTheme } from '../lib/theme'
import type { User } from '../lib/types'
import { CommandPalette } from './CommandPalette'
import { Overlay } from './Modal'
import { SpineMark } from './SpineMark'
import { UploadModal } from './UploadModal'

interface AppShellProps {
  user: User
  children: ReactNode
}

function navStyle(active: boolean) {
  return active
    ? 'bg-fill-selected text-primary font-semibold'
    : 'text-fg-muted hover:bg-fill-hover hover:text-fg'
}

function getInitials(user: User): string {
  const source = (user.display_name || user.username || 'S').trim()
  const parts = source.split(/\s+/).filter(Boolean)
  if (parts.length >= 2) {
    return `${parts[0][0]}${parts[1][0]}`.toUpperCase()
  }
  return source.slice(0, 2).toUpperCase()
}

export function AppShell({ user, children }: AppShellProps) {
  const location = useLocation()
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const qc = useQueryClient()
  const { theme, toggleTheme } = useTheme()

  const [collapsed, setCollapsed] = useState<boolean>(() => {
    try {
      return localStorage.getItem('spine-sidebar-collapsed') === 'true'
    } catch {
      return false
    }
  })
  const [mobileOpen, setMobileOpen] = useState(false)
  const [paletteOpen, setPaletteOpen] = useState(false)
  const [uploadOpen, setUploadOpen] = useState(false)
  const [addingShelf, setAddingShelf] = useState(false)
  const [shelfName, setShelfName] = useState('')
  const [shelfShared, setShelfShared] = useState(false)

  const toggleCollapsed = () => {
    setCollapsed((prev) => {
      const next = !prev
      try {
        localStorage.setItem('spine-sidebar-collapsed', String(next))
      } catch {
        // ignore storage errors
      }
      return next
    })
  }

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setPaletteOpen((prev) => !prev)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  useEffect(() => {
    if (!mobileOpen) return
    const desktop = window.matchMedia('(min-width: 64rem)')
    const closeDrawer = () => setMobileOpen(false)
    desktop.addEventListener('change', closeDrawer)
    return () => desktop.removeEventListener('change', closeDrawer)
  }, [mobileOpen])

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
        setMobileOpen(false)
        navigate(`/?shelf_id=${created.id}`)
      }
    },
  })

  const logoutMutation = useMutation({
    mutationFn: api.logout,
    onSuccess: () => setSession(null),
  })

  const handleCreateShelf = (e: FormEvent) => {
    e.preventDefault()
    if (!shelfName.trim()) return
    createShelfMutation.mutate()
  }

  const activeShelfId =
    location.pathname === '/'
      ? (searchParams.get('shelf_id') ?? searchParams.get('shelf'))
      : null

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
      to: '/acquire',
      label: 'Acquire',
      icon: Download,
      active: location.pathname.startsWith('/acquire'),
    },
    {
      to: '/log',
      label: 'Reading log',
      icon: BookOpenCheck,
      active: location.pathname.startsWith('/log'),
    },
  ]

  const isSettingsActive = location.pathname.startsWith('/settings')
  const personalShelves = shelves.filter((s) => !s.is_shared)
  const sharedShelves = shelves.filter((s) => s.is_shared)
  const initials = getInitials(user)

  const renderShelf = (shelf: (typeof shelves)[number]) => {
    const active = activeShelfId === shelf.id
    const Icon = shelf.is_shared ? Users : BookMarked
    return (
      <Link
        key={shelf.id}
        to={`/?shelf_id=${shelf.id}`}
        aria-current={active ? 'page' : undefined}
        onClick={() => setMobileOpen(false)}
        className={`flex items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-sm transition-colors ${navStyle(active)}`}
      >
        <Icon className="size-4 shrink-0" />
        <span className="truncate">{shelf.name}</span>
        {shelf.book_count !== undefined && (
          <span className="ml-auto text-xs tabular-nums">{shelf.book_count}</span>
        )}
      </Link>
    )
  }

  const renderSidebar = (isIconRail: boolean) => (
    <div className="flex h-full flex-col bg-sidebar border-r border-border select-none">
      {/* Top Brand Header */}
      <div
        className={`flex h-[72px] items-center shrink-0 ${
          isIconRail ? 'justify-center px-2' : 'justify-between px-4'
        }`}
      >
        {isIconRail ? (
          <button
            type="button"
            onClick={toggleCollapsed}
            title="Expand sidebar"
            aria-label="Expand sidebar"
            className="flex h-8 w-8 items-center justify-center rounded-lg text-fg hover:bg-fill-hover transition-colors cursor-pointer"
          >
            <PanelLeftOpen className="h-4 w-4" />
          </button>
        ) : (
          <>
            <Link
              to="/"
              onClick={() => setMobileOpen(false)}
              className="flex items-center gap-2 text-fg"
            >
              <SpineMark className="size-7 text-primary" />
              <span className="font-display text-2xl tracking-tight leading-none">Spine</span>
            </Link>
            <div className="flex items-center gap-1">
              <button
                type="button"
                onClick={toggleCollapsed}
                title="Collapse sidebar"
                aria-label="Collapse sidebar"
                className="hidden lg:inline-flex size-8 items-center justify-center rounded-md text-fg-subtle hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
              >
                <PanelLeftClose className="h-4 w-4" />
              </button>
              <button
                type="button"
                onClick={() => setMobileOpen(false)}
                aria-label="Close navigation"
                className="inline-flex lg:hidden size-9 items-center justify-center rounded-md text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
              >
                <X className="h-4 w-4" />
              </button>
            </div>
          </>
        )}
      </div>

      {/* Command Palette Trigger */}
      <div className={isIconRail ? 'px-2 pb-2 flex justify-center' : 'px-3 pb-2'}>
        {isIconRail ? (
          <button
            type="button"
            onClick={() => setPaletteOpen(true)}
            title="Search books & pages (⌘K)"
            aria-label="Search books and pages"
            className="flex h-9 w-9 items-center justify-center rounded-lg border border-border bg-surface-raised text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
          >
            <Search className="h-4 w-4" />
          </button>
        ) : (
          <button
            type="button"
            onClick={() => {
              setMobileOpen(false)
              setPaletteOpen(true)
            }}
            className="flex w-full items-center justify-between gap-2 rounded-lg border border-border bg-surface-raised px-2.5 py-2 text-sm text-fg-muted hover:border-border-strong hover:text-fg transition-colors cursor-pointer"
          >
            <span className="flex items-center gap-2 min-w-0">
              <Search className="h-3.5 w-3.5 shrink-0 text-fg-subtle" />
              <span className="truncate">Search library</span>
            </span>
            <kbd className="keycap shrink-0 lg:visible invisible">⌘K</kbd>
          </button>
        )}
      </div>

      {/* Main Nav + Shelves */}
      <nav
        className={`flex-1 overflow-y-auto py-2 space-y-5 ${isIconRail ? 'px-2' : 'px-3'}`}
      >
        <div className="space-y-0.5">
          {navItems.map((item) => {
            const Icon = item.icon
            return (
              <Link
                key={item.to}
                to={item.to}
                title={isIconRail ? item.label : undefined}
                aria-label={isIconRail ? item.label : undefined}
                aria-current={item.active ? 'page' : undefined}
                onClick={() => setMobileOpen(false)}
                className={`flex items-center rounded-lg transition-colors ${
                  isIconRail ? 'justify-center size-9 mx-auto' : 'gap-2.5 px-2.5 py-2'
                } ${navStyle(item.active)}`}
              >
                <Icon className="size-[18px] shrink-0" />
                {!isIconRail && <span className="truncate">{item.label}</span>}
              </Link>
            )
          })}
        </div>

        {/* Shelves Group (Expanded only) */}
        {!isIconRail && (
          <div className="space-y-1.5">
            <div className="flex items-center justify-between pl-2.5 pr-1">
              <span className="text-sm font-semibold text-fg">Shelves</span>
              <button
                type="button"
                onClick={() => setAddingShelf((v) => !v)}
                title="Create new shelf"
                aria-label="Create new shelf"
                aria-expanded={addingShelf}
                className="inline-flex size-7 items-center justify-center rounded-md text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
              >
                <Plus className="size-4" />
              </button>
            </div>

            {addingShelf && (
              <form
                onSubmit={handleCreateShelf}
                className="rounded-lg border border-border bg-surface-raised p-2.5 space-y-2"
              >
                <input
                  type="text"
                  autoFocus
                  value={shelfName}
                  onChange={(e) => setShelfName(e.target.value)}
                  aria-label="Shelf name"
                  placeholder="Shelf name"
                  className="w-full rounded-md border border-border bg-surface px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
                <label className="flex items-center gap-2 text-xs text-fg-muted cursor-pointer">
                  <input
                    type="checkbox"
                    checked={shelfShared}
                    onChange={(e) => setShelfShared(e.target.checked)}
                    className="rounded accent-primary"
                  />
                  Shared with household
                </label>
                {createShelfMutation.isError && (
                  <p role="alert" className="text-xs text-danger-fg">{createShelfMutation.error.message}</p>
                )}
                <div className="flex items-center justify-end gap-1.5 pt-0.5">
                  <button
                    type="button"
                    onClick={() => {
                      setAddingShelf(false)
                      setShelfName('')
                    }}
                    className="rounded-md px-2 py-1 text-xs text-fg-muted hover:text-fg cursor-pointer"
                  >
                    Cancel
                  </button>
                  <button
                    type="submit"
                    disabled={!shelfName.trim() || createShelfMutation.isPending}
                    className="rounded-md bg-primary px-2.5 py-1 text-xs font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 cursor-pointer"
                  >
                    Create
                  </button>
                </div>
              </form>
            )}

            {shelves.length === 0 ? (
              <p className="px-2.5 text-xs text-fg-subtle">No shelves yet.</p>
            ) : (
              <div className="space-y-3">
                {personalShelves.length > 0 && (
                  <div className="space-y-0.5">
                    {personalShelves.map(renderShelf)}
                  </div>
                )}

                {sharedShelves.length > 0 && (
                  <div className="space-y-0.5">
                    <p className="px-2.5 pt-2 pb-1 text-sm font-semibold text-fg">Shared</p>
                    {sharedShelves.map(renderShelf)}
                  </div>
                )}
              </div>
            )}
          </div>
        )}
      </nav>

      {/* Footer: Settings + User Row */}
      <div className={`border-t border-border shrink-0 ${isIconRail ? 'p-2 space-y-1.5' : 'p-3 space-y-2'}`}>
        <Link
          to="/settings"
          title={isIconRail ? 'Settings' : undefined}
          aria-label={isIconRail ? 'Settings' : undefined}
          aria-current={isSettingsActive ? 'page' : undefined}
          onClick={() => setMobileOpen(false)}
          className={`flex items-center rounded-lg transition-colors ${
            isIconRail ? 'justify-center size-9 mx-auto' : 'gap-2.5 px-2.5 py-2'
          } ${navStyle(isSettingsActive)}`}
        >
          <Settings className="size-[18px] shrink-0" />
          {!isIconRail && <span>Settings</span>}
        </Link>

        {isIconRail ? (
          <div className="flex flex-col items-center gap-1 pt-1">
            <button
              type="button"
              onClick={toggleTheme}
              title={theme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode'}
              aria-label="Toggle theme"
              className="flex h-8 w-8 items-center justify-center rounded-lg text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
            >
              {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <button
              type="button"
              onClick={() => logoutMutation.mutate()}
              disabled={logoutMutation.isPending}
              title={`Sign out (@${user.username})`}
              aria-label="Sign out"
              className="flex h-8 w-8 items-center justify-center rounded-lg text-fg-muted hover:bg-danger-soft hover:text-danger-fg transition-colors cursor-pointer"
            >
              <LogOut className="h-4 w-4" />
            </button>
          </div>
        ) : (
          <div className="flex items-center justify-between gap-2 rounded-lg px-2 py-1.5">
            <div className="flex items-center gap-2.5 min-w-0">
              <div className="flex size-8 shrink-0 items-center justify-center rounded-full bg-fill-selected text-xs font-semibold text-primary">
                {initials}
              </div>
              <div className="min-w-0">
                <p className="text-sm font-semibold text-fg truncate">
                  {user.display_name || user.username}
                </p>
                <p className="text-xs text-fg-muted truncate">@{user.username}</p>
              </div>
            </div>
            <div className="flex items-center gap-0.5 shrink-0">
              <button
                type="button"
                onClick={toggleTheme}
                title={theme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode'}
                aria-label="Toggle theme"
                className="rounded-md p-1.5 text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
              >
                {theme === 'dark' ? (
                  <Sun className="h-3.5 w-3.5" />
                ) : (
                  <Moon className="h-3.5 w-3.5" />
                )}
              </button>
              <button
                type="button"
                onClick={() => logoutMutation.mutate()}
                disabled={logoutMutation.isPending}
                title="Sign out"
                aria-label="Sign out"
                className="rounded-md p-1.5 text-fg-muted hover:bg-danger-soft hover:text-danger-fg transition-colors cursor-pointer"
              >
                <LogOut className="h-3.5 w-3.5" />
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )

  return (
    <div className="min-h-screen bg-canvas text-fg flex">
      {logoutMutation.isError && (
        <p role="alert" className="fixed top-4 right-4 z-50 rounded-lg border border-danger-border bg-danger-soft px-4 py-3 text-sm text-danger-fg">
          Sign out failed: {logoutMutation.error.message}
        </p>
      )}
      {/* Desktop Collapsible Left Sidebar */}
      <aside
        className={`hidden lg:block shrink-0 transition-[width] duration-150 ${
          collapsed ? 'w-[60px]' : 'w-[232px]'
        }`}
      >
        <div className="sticky top-0 h-screen">{renderSidebar(collapsed)}</div>
      </aside>

      {/* Mobile Slide-Over Sheet Drawer */}
      {mobileOpen && (
        <Overlay aria-label="Navigation" className="items-stretch" onDismiss={() => setMobileOpen(false)}>
          <div className="relative w-72 max-w-[85vw] h-full">{renderSidebar(false)}</div>
        </Overlay>
      )}

      {/* Main Content Area */}
      <div className="flex-1 flex flex-col min-w-0">
        {/* Mobile Sticky Top Bar */}
        <header className="sticky top-0 z-30 flex h-14 items-center justify-between border-b border-border bg-sidebar px-2 sm:px-4 lg:hidden">
          <div className="flex items-center gap-2.5">
            <button
              type="button"
              onClick={() => setMobileOpen(true)}
              aria-label="Open menu"
              className="rounded-lg p-2 text-fg-muted hover:bg-fill-hover hover:text-fg cursor-pointer"
            >
              <Menu className="h-5 w-5" />
            </button>
            <Link to="/" className="flex items-center gap-2 text-fg">
              <SpineMark className="size-6 text-primary" />
              <span className="font-display text-xl tracking-tight">Spine</span>
            </Link>
          </div>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() => setPaletteOpen(true)}
              aria-label="Search books and pages"
              className="rounded-lg p-2 text-fg-muted hover:bg-fill-hover hover:text-fg cursor-pointer"
            >
              <Search className="h-4 w-4" />
            </button>
            <button
              type="button"
              onClick={toggleTheme}
              aria-label="Toggle theme"
              className="rounded-lg p-2 text-fg-muted hover:bg-fill-hover hover:text-fg cursor-pointer"
            >
              {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <button
              type="button"
              onClick={() => setUploadOpen(true)}
              className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-2.5 py-2 text-sm font-semibold text-primary-fg hover:bg-primary-hover cursor-pointer"
            >
              <Upload className="h-3.5 w-3.5" />
              Upload
            </button>
          </div>
        </header>

        <main className="flex-1 w-full max-w-[1280px] mx-auto px-5 sm:px-8 lg:px-10 py-7 sm:py-9">
          {children}
        </main>
      </div>

      <CommandPalette
        open={paletteOpen}
        onClose={() => setPaletteOpen(false)}
        onOpenUpload={() => setUploadOpen(true)}
      />

      <UploadModal
        open={uploadOpen}
        onClose={() => setUploadOpen(false)}
        shelves={shelves}
        defaultShelfId={activeShelfId ?? ''}
      />
    </div>
  )
}
