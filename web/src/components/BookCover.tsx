import { useEffect, useState } from 'react'

interface BookCoverProps {
  src?: string | null
  title: string
  author?: string
  size?: 'xs' | 'sm' | 'md' | 'lg' | 'xl'
  className?: string
}

const CLOTH_PALETTE = [
  { bg: '#1E4D3B', border: '#8AB59F', text: '#F4F1EA', sub: '#C7DBD0' }, // Forest cloth
  { bg: '#5B2329', border: '#C99B95', text: '#F7F1EB', sub: '#DEC3BF' }, // Oxblood linen
  { bg: '#23344C', border: '#93AECB', text: '#F2F5F8', sub: '#C2D1E1' }, // Maritime navy
  { bg: '#5A3D25', border: '#D0B089', text: '#F8F3EC', sub: '#E1CEB7' }, // Walnut buckram
  { bg: '#3E2B44', border: '#B99DC2', text: '#F6F2F8', sub: '#D6C4DC' }, // Mulberry binding
  { bg: '#384631', border: '#A7B89B', text: '#F4F6F1', sub: '#CED9C7' }, // Moss archive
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
  xs: 'w-10 rounded-[3px]',
  sm: 'w-14 rounded-[3px]',
  md: 'w-full rounded-[4px]',
  lg: 'w-44 sm:w-52 rounded-[5px]',
  xl: 'w-52 sm:w-64 rounded-[6px]',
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
  const palette = CLOTH_PALETTE[hashTitle(title || 'Spine') % CLOTH_PALETTE.length]
  const isCompact = size === 'xs' || size === 'sm'

  return (
    <div
      className={`relative aspect-[2/3] overflow-hidden select-none book-shadow bg-surface shrink-0 ${SIZE_CLASSES[size]} ${className}`}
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
          {/* Left spine groove */}
          <div
            className="pointer-events-none absolute inset-y-0 left-0 w-[10%] opacity-25"
            style={{
              background:
                'linear-gradient(90deg, rgba(0,0,0,0.35) 0%, rgba(255,255,255,0.22) 55%, rgba(0,0,0,0.2) 100%)',
            }}
          />
          {isCompact ? (
            <div className="relative z-10 flex h-full items-center justify-center px-1.5 text-center">
              <span className="font-serif text-[10px] font-medium leading-tight line-clamp-3">
                {title || 'Untitled'}
              </span>
            </div>
          ) : (
            <div className="relative z-10 flex h-full flex-col justify-between p-3.5 pl-4">
              <div
                className="flex h-full flex-col justify-between border p-2.5"
                style={{ borderColor: `${palette.border}55` }}
              >
                <div className="space-y-1.5">
                  <div
                    className="h-[1px] w-6 opacity-60"
                    style={{ backgroundColor: palette.border }}
                  />
                  <p className="font-serif text-sm sm:text-[15px] font-medium leading-snug line-clamp-4 tracking-[-0.01em]">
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
      <div className="pointer-events-none absolute inset-0 book-spine-overlay rounded-[inherit]" />
    </div>
  )
}
