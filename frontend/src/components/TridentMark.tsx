export function TridentMark({ size = 16, className }: { size?: number; className?: string }) {
  return (
    <svg
      aria-hidden
      width={size}
      height={size}
      viewBox="0 0 40 48"
      fill="currentColor"
      className={className}
    >
      <path d="M20 0l6 12-4-2v18Q32 26 32 15l-4 2 6-12 6 12-4-2Q36 30 22 33v4l6 2-6 2-2 7-2-7-6-2 6-2v-4Q4 30 4 15l-4 2L6 5l6 12-4-2Q8 26 18 28V10l-4 2Z" />
    </svg>
  )
}
