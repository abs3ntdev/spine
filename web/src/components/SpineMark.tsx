// Inline so it follows the app theme. The standalone file is web/public/logo.svg.
export function SpineMark({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 64 64" fill="currentColor" aria-hidden="true" className={className}>
      <path d="M4 20h11v7H4zm0 10h11v31H4zM18 13h12v35H18zm0 38h12v10H18zM49 24h11v25H49zm0 28h11v9H49z" />
      <path fill="var(--logo-accent)" fillRule="evenodd" d="M33 3h13v47H33zm6.5 7L36 16l3.5 6 3.5-6z" />
    </svg>
  )
}
