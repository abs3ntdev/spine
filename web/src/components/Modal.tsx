import { useId, useLayoutEffect, useRef, type ComponentProps, type ReactNode } from 'react'
import { X } from 'lucide-react'

interface ModalProps {
  open: boolean
  onClose: () => void
  title: string
  subtitle?: string
  maxWidth?: 'md' | 'lg' | 'xl' | '2xl'
  children: ReactNode
  footer?: ReactNode
}

const WIDTHS: Record<NonNullable<ModalProps['maxWidth']>, string> = {
  md: 'max-w-lg',
  lg: 'max-w-2xl',
  xl: 'max-w-3xl',
  '2xl': 'max-w-4xl',
}

// Native modal dialogs keep focus and Escape on the topmost overlay. Let the
// owner decide whether to close, e.g. while an upload is in progress.
export function Overlay({ onDismiss, className, children, ...props }: ComponentProps<'dialog'> & {
  onDismiss: () => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  useLayoutEffect(() => {
    const dialog = ref.current!
    dialog.showModal()
    return () => dialog.close()
  }, [])

  return (
    <dialog
      {...props}
      ref={ref}
      className={`fixed inset-0 h-full w-full max-h-none max-w-none bg-transparent text-fg backdrop:bg-transparent open:flex ${className}`}
      onCancel={(event) => {
        event.preventDefault()
        onDismiss()
      }}
    >
      <div
        className="fixed inset-0 bg-[#10231d]/45 dark:bg-black/65 backdrop-blur-[2px]"
        onClick={onDismiss}
      />
      {children}
    </dialog>
  )
}

export function Modal({
  open,
  onClose,
  title,
  subtitle,
  maxWidth = 'lg',
  children,
  footer,
}: ModalProps) {
  const titleId = useId()

  if (!open) return null

  return (
    <Overlay
      onDismiss={onClose}
      className="items-center justify-center p-4 sm:p-6"
      aria-labelledby={titleId}
    >
      <div
        className={`relative z-10 flex max-h-[90dvh] w-full flex-col overflow-hidden rounded-xl border border-border bg-surface-raised shadow-2xl ${WIDTHS[maxWidth]}`}
      >
        <div className="flex items-start justify-between gap-4 border-b border-border px-4 sm:px-6 py-4">
          <div className="min-w-0">
            <h2
              id={titleId}
              className="font-display text-xl leading-snug text-fg tracking-[-0.01em]"
            >
              {title}
            </h2>
            {subtitle && <p className="mt-1 text-sm text-fg-muted line-clamp-2">{subtitle}</p>}
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close dialog"
            className="rounded-lg p-2 text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer shrink-0"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto px-4 sm:px-6 py-5">{children}</div>

        {footer && (
          <div className="flex flex-wrap items-center justify-end gap-2.5 border-t border-border bg-surface-sunken px-4 sm:px-6 py-3.5">
            {footer}
          </div>
        )}
      </div>
    </Overlay>
  )
}
