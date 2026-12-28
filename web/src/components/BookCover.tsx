import { useEffect, useState } from 'react'
import { SpineMark } from './SpineMark'

interface BookCoverProps {
  src?: string | null
  title: string
  author?: string
  size?: 'xs' | 'sm' | 'md' | 'lg' | 'xl'
  className?: string
}

const CLOTH_BINDINGS = [
  '#285849', '#784238', '#34496a', '#62425a',
  '#415732', '#2d5865', '#805124', '#743545',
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
  xs: 'w-9',
  sm: 'w-14',
  md: 'w-full',
  lg: 'w-44 sm:w-52',
  xl: 'w-52 sm:w-64',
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
  const coverTitle = title || 'Untitled'
  const cloth = CLOTH_BINDINGS[hashTitle(coverTitle) % CLOTH_BINDINGS.length]

  return (
    <div
      className={`relative aspect-[2/3] overflow-hidden select-none rounded-[2px] book-shadow bg-fill-muted shrink-0 ${SIZE_CLASSES[size]} ${className}`}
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
          role="img"
          aria-label={coverTitle}
          className="@container absolute inset-0 text-center text-[#fff7e3]"
          style={{ backgroundColor: cloth }}
        >
          <div className="absolute inset-y-0 left-0 w-[6%] border-r border-white/15 bg-black/15" />
          <div className="absolute inset-y-[13%] left-[14%] right-[9%] flex flex-col items-center justify-center border-y border-[#ebd19a]/65">
            <span className="font-display text-[42cqw] @min-[48px]:hidden">{Array.from(coverTitle)[0]}</span>
            <span className="hidden font-display text-[clamp(9px,11cqw,30px)] leading-tight text-balance [overflow-wrap:anywhere] @min-[48px]:line-clamp-4">
              {coverTitle}
            </span>
            {author && (
              <span className="mt-[7cqw] hidden text-[clamp(11px,7.5cqw,20px)] leading-tight text-balance [overflow-wrap:anywhere] @min-[104px]:line-clamp-2">
                {author}
              </span>
            )}
          </div>
          <SpineMark className="absolute bottom-[3%] left-[47%] hidden size-[11cqw] text-[#ebd19a] @min-[104px]:block" />
        </div>
      )}
    </div>
  )
}
