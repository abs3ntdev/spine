export function SpineMark({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 26 26" fill="currentColor" aria-hidden="true" className={className}>
      <path d="M1 5h5v14H1zm0 15.5h5V24H1z" />
      <path fillRule="evenodd" d="M8 1h6v23H8zm3 4-1.7 2L11 9l1.7-2z" />
      <path transform="rotate(-14 20 24)" d="M20 4h5v3h-5zm0 4.5h5v12h-5zM20 22h5v2h-5z" />
    </svg>
  )
}
