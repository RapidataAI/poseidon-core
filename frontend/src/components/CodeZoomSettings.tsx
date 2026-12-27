import { RotateCcw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { codeZoom, setCodeZoom } from '@/lib/codeZoom'

export function CodeZoomSettings() {
  const zoom = codeZoom.use()
  return (
    <div>
      <label className="flex flex-col gap-2">
        <span className="flex items-baseline justify-between gap-3">
          <span className="type-ui font-medium text-text-strong">Code size</span>
          <span className="type-meta tabular-nums text-text-muted">{zoom}%</span>
        </span>
        <input
          type="range"
          aria-label="Code size"
          aria-valuetext={`${zoom}%`}
          min={codeZoom.min}
          max={codeZoom.max}
          step={5}
          value={zoom}
          onChange={(e) => setCodeZoom(Number(e.target.value))}
          className="h-1 w-full accent-primary"
        />
      </label>
      <Button variant="ghost" size="sm" className="mt-3" disabled={zoom === codeZoom.fallback} onClick={() => setCodeZoom(codeZoom.fallback)}>
        <RotateCcw className="size-4" /> Reset to 100%
      </Button>
    </div>
  )
}
