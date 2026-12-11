import { useEffect, useState } from 'react'

interface BookCoverProps {
  src?: string | null
  title: string
  author?: string
  size?: 'xs' | 'sm' | 'md' | 'lg' | 'xl'
  className?: string
}

const MONO_BINDINGS = [
  { bg: '#141414', border: '#2e2e2e', text: '#f5f5f5', sub: '#a3a3a3' },
  { bg: '#1e1e22', border: '#383840', text: '#f5f5f7', sub: '#a1a1aa' },
  { bg: '#1b1d1b', border: '#343834', text: '#f4f6f4', sub: '#9ea69e' },
  { bg: '#201c1a', border: '#3c3531', text: '#f7f4f2', sub: '#aba39d' },
  { bg: '#1a1e24', border: '#313945', text: '#f2f5f8', sub: '#9aa5b4' },
  { bg: '#221c22', border: '#3d333d', text: '#f6f2f6', sub: '#ab9eab' },
]

function hashTitle(str: string): number {
  let h = 2166136261
  for (let i = 0; i < str.length; i++) {
    h ^= str.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  return Math.abs(h)
}

const SIZE_CLASSES: Record<NonNullable<BookCoverProps['size']>, string> = {
  xs: 'w-9 rounded-[4px]',
  sm: 'w-14 rounded-[5px]',
  md: 'w-full rounded-[6px]',
  lg: 'w-44 sm:w-52 rounded-[7px]',
  xl: 'w-52 sm:w-64 rounded-[8px]',
}

export function BookCover({
  src,
  title,
  author,
  size = 'md',
  className = '',
}: BookCoverProps) {
  const [imgFailed, setImgFailed] = useState(false)

  useEffect(() => {
    setImgFailed(false)
  }, [src])

  const showImage = Boolean(src) && !imgFailed
  const palette = MONO_BINDINGS[hashTitle(title || 'Spine') % MONO_BINDINGS.length]
  const isCompact = size === 'xs' || size === 'sm'

  return (
    <div
      className={`relative aspect-[2/3] overflow-hidden select-none border border-border book-shadow bg-fill-muted shrink-0 ${SIZE_CLASSES[size]} ${className}`}
    >
      {showImage ? (
        <img
          src={src!}
          alt={title}
          loading="lazy"
          onError={() => setImgFailed(true)}
          className="h-full w-full object-cover"
        />
      ) : (
        <div
          className="relative flex h-full w-full flex-col justify-between overflow-hidden"
          style={{ backgroundColor: palette.bg, color: palette.text }}
        >
          {isCompact ? (
            <div className="relative z-10 flex h-full items-center justify-center px-1.5 text-center">
              <span className="font-display text-[9px] leading-tight line-clamp-3">
                {title || 'Untitled'}
              </span>
            </div>
          ) : (
            <div className="relative z-10 flex h-full flex-col justify-between p-3.5">
              <div
                className="flex h-full flex-col justify-between rounded-[3px] border p-2.5"
                style={{ borderColor: palette.border }}
              >
                <div className="space-y-1.5">
                  <div
                    className="h-[1px] w-5 opacity-70"
                    style={{ backgroundColor: palette.sub }}
                  />
                  <p className="font-display text-sm sm:text-[15px] leading-snug line-clamp-4 tracking-[-0.01em]">
                    {title || 'Untitled volume'}
                  </p>
                </div>
                {author && (
                  <p
                    className="font-sans text-[11px] leading-tight line-clamp-2"
                    style={{ color: palette.sub }}
                  >
                    {author}
                  </p>
                )}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  )
}
