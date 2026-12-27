import { Check } from 'lucide-react'
import { CLASSIC_TERMINAL, TERMINAL_SCENES, terminalScenePref, type TerminalScene } from '@/components/chat/terminalScenes'
import { cn } from '@/lib/utils'

const BAR_WIDTHS = ['45%', '80%', '60%', '35%']

// Classic paints ttyd's own default greys; a scene paints its palette on its glass and wallpaper.
function Specimen({ scene }: { scene?: TerminalScene }) {
  const bars = scene
    ? [scene.palette.accent, scene.palette.text, scene.palette.link, scene.palette.brightBlack]
    : ['#d2d2d2', '#d2d2d2', '#adadad', '#686a66']
  return (
    <span
      aria-hidden="true"
      className="relative mb-3 block h-20 overflow-hidden rounded-lg border border-border-strong bg-cover bg-center"
      style={scene ? { backgroundImage: `url(${scene.wallpaper})` } : { backgroundColor: '#2b2b2b' }}
    >
      <span
        className={cn(
          'absolute flex flex-col gap-1.5 p-2',
          scene ? 'inset-2 rounded-md border border-white/10 backdrop-blur-sm' : 'inset-0',
        )}
        style={scene && { backgroundColor: scene.glass }}
      >
        {scene && (
          <span className="flex gap-1">
            {scene.dots.map((c) => (
              <span key={c} className="size-1.5 rounded-full" style={{ backgroundColor: c }} />
            ))}
          </span>
        )}
        {bars.map((c, i) => (
          <span key={i} className="block h-1 rounded-full" style={{ backgroundColor: c, width: BAR_WIDTHS[i] }} />
        ))}
      </span>
    </span>
  )
}

export function TerminalSceneSettings() {
  const value = terminalScenePref.use()
  const options: { id: string; label: string; meta: string; scene?: TerminalScene }[] = [
    { id: CLASSIC_TERMINAL, label: 'Classic', meta: 'Default' },
    ...TERMINAL_SCENES.map((scene) => ({ id: scene.id, label: scene.label, meta: scene.paletteName, scene })),
  ]
  return (
    <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
      {options.map((option) => {
        const selected = value === option.id
        return (
          <button
            key={option.id}
            type="button"
            aria-pressed={selected}
            onClick={() => terminalScenePref.set(option.id)}
            className={cn(
              'relative overflow-hidden rounded-xl border p-3 text-left transition-colors',
              selected ? 'border-primary ring-1 ring-primary' : 'border-border-hairline hover:border-border-strong',
            )}
          >
            <Specimen scene={option.scene} />
            <span className="block truncate type-ui font-medium text-text-strong">{option.label}</span>
            <span className="block truncate type-meta text-text-faint">{option.meta}</span>
            {selected && (
              <span className="absolute right-2 top-2 flex size-5 items-center justify-center rounded-full bg-primary text-primary-foreground">
                <Check size={13} strokeWidth={3} />
              </span>
            )}
          </button>
        )
      })}
    </div>
  )
}
