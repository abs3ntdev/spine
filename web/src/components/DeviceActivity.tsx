import { useQuery } from '@tanstack/react-query'
import { RefreshCw, Tablet } from 'lucide-react'
import { Link } from 'react-router'
import { api } from '../lib/api'
import { formatBytes, formatDateTime, formatPercent, formatRelativeTime } from '../lib/format'
import type { EpubTransfer, SyncDevice, SyncPosition } from '../lib/types'

function When({ at }: { at: string }) {
  return <time dateTime={at} title={formatDateTime(at)}>{formatRelativeTime(at)}</time>
}

function Book({ item }: { item: SyncPosition | EpubTransfer }) {
  if (!item.book_id) return item.book_title || ('percentage' in item ? 'Unlinked book' : 'Book unavailable')
  return <Link to={`/books/${item.book_id}`} className="text-primary underline-offset-2 hover:underline">{item.book_title || 'Untitled book'}</Link>
}

function deviceName(device: SyncDevice) {
  if (device.unidentified) return `${device.client || 'KOSync'} · no device ID`
  return device.name || `Device ${device.key.slice(0, 6)}`
}

function Reader({ device, bundled }: { device: SyncDevice; bundled: string }) {
  const { position, rejections } = device
  return (
    <li className="space-y-3 py-4">
      <div className="grid items-start gap-3 lg:grid-cols-[1fr_1.25fr_13rem] lg:gap-8">
        <div className="flex items-start gap-2">
          <Tablet aria-hidden className="mt-0.5 size-4 shrink-0 text-fg-muted" />
          <div>
            <h3 className="text-sm font-semibold text-fg">{deviceName(device)}</h3>
            {device.version && (
              <p>{device.unidentified ? 'Last reported' : device.client} {device.client === 'CrossPoint' && 'firmware '}{device.version}</p>
            )}
            {device.update_available && (
              <a href="#spine-plugin" className="inline-block py-1 font-medium text-warning-fg underline underline-offset-2">
                Update Spine plugin to {bundled}
              </a>
            )}
          </div>
        </div>
        {position ? (
          <div>
            <div className="flex items-baseline justify-between gap-2 text-sm font-medium text-fg">
              <span><Book item={position} /></span>
              <span className="tabular-nums">{formatPercent(position.percentage)}</span>
            </div>
            <div className="mt-1.5 h-1 overflow-hidden rounded-full bg-fill-selected">
              <div className="h-full bg-primary" style={{ width: `${position.percentage * 100}%` }} />
            </div>
            <p className="mt-1">Progress saved <When at={position.at} /></p>
          </div>
        ) : <p>No recent reading progress</p>}
        <dl className="space-y-1">
          <div className="flex justify-between gap-2"><dt>Last contact</dt><dd className="text-fg"><When at={device.last_contact} /></dd></div>
          <div className="flex justify-between gap-2"><dt>Last successful sync</dt><dd className="text-fg">{device.last_sync ? <When at={device.last_sync} /> : 'Not recorded'}</dd></div>
        </dl>
      </div>
      {rejections.length > 0 && (
        <details className="rounded-md bg-warning-soft px-3 text-warning-fg">
          <summary className="cursor-pointer py-2 font-medium">Recent rejections ({rejections.length})</summary>
          <ul className="space-y-1 pb-2">
            {rejections.map((item, i) => (
              <li key={i}><Book item={item} /> at {formatPercent(item.percentage)}: {item.reason || 'rejected'} · <When at={item.at} /></li>
            ))}
          </ul>
        </details>
      )}
    </li>
  )
}

function elapsed(us: number) {
  if (us < 1000) return '<1 ms'
  return us < 1_000_000 ? `${Math.round(us / 1000)} ms` : `${(us / 1_000_000).toFixed(2)} s`
}

function Transfer({ item, device }: { item: EpubTransfer; device?: SyncDevice }) {
  const writing = item.duration_us - item.preparation_us
  const rate = writing >= 1000 && item.response_bytes > 0 && [200, 206].includes(item.status)
    ? formatBytes(Math.max(1, Math.round(item.response_bytes * 1_000_000 / writing))) + '/s'
    : null
  const status = item.interrupted ? 'Interrupted' : ({
    200: item.range_requested ? 'Full response' : 'Sent', 206: 'Partial', 304: 'Not modified', 416: 'Invalid range',
  } as Record<number, string>)[item.status] ?? 'Failed'
  return (
    <li className="grid gap-2 py-3 lg:grid-cols-[1fr_1fr_auto] lg:gap-6">
      <div>
        <p className="font-medium text-fg"><Book item={item} /></p>
        <p>{item.source} · <When at={item.recorded_at} /></p>
        {device && !device.unidentified && <p>{deviceName(device)}</p>}
      </div>
      <div className="tabular-nums">
        <p className="text-fg">{formatBytes(item.response_bytes)} in {elapsed(item.duration_us)} total</p>
        <p>Preparation {elapsed(item.preparation_us)}{rate && ` · ${rate} writing`}</p>
        {item.range_requested && <p>Range requested{item.range_start !== null && ` from byte ${item.range_start.toLocaleString()}`}</p>}
      </div>
      <p className={item.interrupted || item.status >= 400 ? 'text-danger-fg' : 'text-fg'}>
        {status} · HTTP {item.status}
      </p>
    </li>
  )
}

export function DeviceActivity({ userId }: { userId: string }) {
  const query = useQuery({ queryKey: ['sync', 'activity', userId], queryFn: api.syncActivity })
  const { data } = query
  return (
    <section aria-label="Device activity" className="text-xs leading-relaxed text-fg-muted [overflow-wrap:anywhere]">
      <div className="mb-1 flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-lg font-semibold text-fg">Your readers</h2>
        <button type="button" disabled={query.isFetching} onClick={() => void query.refetch()}
          className="inline-flex cursor-pointer items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline">
          <RefreshCw aria-hidden className={`size-3.5 ${query.isFetching ? 'motion-safe:animate-spin' : ''}`} /> Refresh activity
        </button>
      </div>
      {query.isLoading && <p role="status">Loading device activity…</p>}
      {query.isError && <p role="alert" className="text-danger-fg">Could not load device activity. Refresh to try again.</p>}
      {data && <>
        {data.devices.length === 0 ? <p>Sync a reader or open your OPDS catalog to see activity here.</p> : (
          <ul className="max-h-[28rem] divide-y divide-border overflow-y-auto">
            {data.devices.map(device => <Reader key={device.key} device={device} bundled={data.plugin_version} />)}
          </ul>
        )}
        {data.devices.some(device => device.unidentified) && (
          <p>Requests without a device ID are grouped by client and may come from different readers.</p>
        )}
        <details className="mt-2">
          <summary className="w-fit cursor-pointer py-1 text-sm font-medium text-primary hover:underline">
            Recent EPUB downloads <span className="ml-1 text-fg-muted tabular-nums">{data.downloads.length}</span>
          </summary>
          {data.downloads.length === 0 ? <p className="mt-2">No OPDS or KOReader downloads recorded yet.</p> : <>
            <p className="mt-2 max-w-prose">Preparation runs from authentication to response headers. Speeds measure server writes, possibly to a proxy, not delivery to your reader. Writes under 1 ms have no speed estimate.</p>
            <ul className="mt-1 max-h-96 divide-y divide-border overflow-y-auto">
              {data.downloads.map(item => <Transfer key={item.id} item={item} device={data.devices.find(d => d.key === item.device_key)} />)}
            </ul>
          </>}
        </details>
      </>}
    </section>
  )
}
