import { RotateCcw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import type { RangePref } from '@/lib/rangePref'
import { glassBlur, glassDim, glassOpacity, resetGlassLook } from './glassLook'

export function GlassSettings() {
  const opacity = glassOpacity.use()
  const blur = glassBlur.use()
  const dim = glassDim.use()
  const isDefault = opacity === glassOpacity.fallback && blur === glassBlur.fallback && dim === glassDim.fallback
  return (
    <div>
      <div className="flex flex-col gap-4">
        <Slider label="Opacity" pref={glassOpacity} value={opacity} unit="%" />
        <Slider label="Blur" pref={glassBlur} value={blur} unit=" px" />
        <Slider label="Dim wallpaper" pref={glassDim} value={dim} unit="%" />
      </div>
      <Button variant="ghost" size="sm" className="mt-3" disabled={isDefault} onClick={resetGlassLook}>
        <RotateCcw className="size-4" /> Reset to default
      </Button>
    </div>
  )
}

function Slider({ label, pref, value, unit }: { label: string; pref: RangePref; value: number; unit: string }) {
  return (
    <label className="flex flex-col gap-2">
      <span className="flex items-baseline justify-between gap-3">
        <span className="type-ui font-medium text-text-strong">{label}</span>
        <span className="type-meta tabular-nums text-text-muted">
          {value}
          {unit}
        </span>
      </span>
      <input
        type="range"
        aria-label={label}
        aria-valuetext={`${value}${unit}`}
        min={pref.min}
        max={pref.max}
        step={1}
        value={value}
        onChange={(e) => pref.set(Number(e.target.value))}
        className="h-1 w-full accent-primary"
      />
    </label>
  )
}
