import { useMemo, useState } from 'react'
import { ChevronRight } from 'lucide-react'
import { functionFolds, type Fold } from '@/lib/codeFolds'
import { diffLanguage, lineHtml, useDiffHighlight, type FileHighlight } from '@/lib/diffHighlight'
import { DIFF_BAR, DIFF_NO_TONE, DIFF_TINT } from '@/lib/diffRows'
import { parsePatch, type DiffLine, type Hunk } from '@/lib/lineDiff'
import { cn } from '@/lib/utils'

const CLOSER = /^\s*[)\]}]+[;,)]*\s*$/

type ReadPatch = { hunks: Hunk[]; patch: string; numbered: boolean; cut: string[] }

// readPatch takes a patch the harness reported, which starts at "@@", or an edit's old and new text
// marked "-" and "+", which has no line numbers; a trailing "…" line says how much was cut.
function readPatch(lines: string[]): ReadPatch {
  const body = lines.filter((l) => !l.startsWith('…'))
  const cut = lines.filter((l) => l.startsWith('…'))
  const headed = !!body[0]?.startsWith('@@')
  const patch = headed ? body.join('\n') : `@@ -1 +1 @@\n${body.join('\n')}`
  const hunks = parsePatch(patch)
  // A file written whole numbers from 1; an edit's bare strings sit at lines nobody reported.
  const numbered = headed || hunks.every((h) => h.lines.every((l) => l.kind === 'add'))
  return { hunks, patch, numbered, cut }
}

type FoldState = Fold & { key: string; hidden: DiffLine[]; closer?: string; shut: boolean; whole: boolean }

// CodeDiff draws a patch with the PR review's rows and colours, its function bodies folded under
// their signatures. A fold that hides an edit's change starts open; a new file's all start shut.
export function CodeDiff({ path, lines, label = 'Diff' }: { path?: string; lines: string[]; label?: string }) {
  const { hunks, patch, numbered, cut } = useMemo(() => readPatch(lines), [lines])
  const lang = path ? diffLanguage(path) : undefined
  const hl = useDiffHighlight(path ?? '', patch, true)
  const folds = useMemo(
    () =>
      hunks.map((h, hi) => {
        const whole = h.lines.every((l) => l.kind === 'add')
        return functionFolds(h.lines, lang).map((f) => {
          const hidden = h.lines.slice(f.from, f.to + 1)
          const last = hidden[hidden.length - 1]
          return {
            ...f,
            key: `${hi}:${f.at}`,
            hidden,
            closer: CLOSER.test(last.text) ? last.text.trim() : undefined,
            shut: whole || hidden.every((l) => l.kind === 'same'),
            whole,
          }
        })
      }),
    [hunks, lang],
  )
  const [flipped, setFlipped] = useState<ReadonlyMap<string, boolean>>(new Map())
  const all = folds.flat()
  const isShut = (f: FoldState) => flipped.get(f.key) ?? f.shut
  const anyShut = all.some(isShut)
  const toggle = (f: FoldState) => setFlipped((m) => new Map(m).set(f.key, !isShut(f)))
  const setAll = (shut: boolean) => setFlipped(new Map(all.map((f) => [f.key, shut])))
  return (
    <div className="min-w-0">
      <div className="mb-1 flex items-center gap-2">
        <span className="type-label text-text-faint">{label}</span>
        {all.length > 0 && (
          <button type="button" onClick={() => setAll(!anyShut)} className="ml-auto type-meta text-text-faint hover:text-text-strong">
            {anyShut ? 'Unfold all' : 'Fold functions'}
          </button>
        )}
      </div>
      <div className="max-h-96 overflow-auto rounded-md border border-border-hairline bg-surface-panel">
        <table className="w-full border-collapse font-mono text-[length:calc(13px*var(--code-zoom,1))] leading-[calc(20px*var(--code-zoom,1))]">
          <tbody>
            {hunks.map((h, hi) => (
              <HunkRows
                key={hi}
                hunk={h}
                first={hi === 0}
                numbered={numbered}
                hl={hl}
                folds={folds[hi]}
                isShut={isShut}
                toggle={toggle}
              />
            ))}
          </tbody>
        </table>
        {cut.map((l) => (
          <p key={l} className="border-t border-border-hairline px-3 py-1 type-code text-text-faint">
            {l}
          </p>
        ))}
      </div>
    </div>
  )
}

function HunkRows({
  hunk,
  first,
  numbered,
  hl,
  folds,
  isShut,
  toggle,
}: {
  hunk: Hunk
  first: boolean
  numbered: boolean
  hl?: FileHighlight
  folds: FoldState[]
  isShut: (f: FoldState) => boolean
  toggle: (f: FoldState) => void
}) {
  const byAt = new Map(folds.map((f) => [f.at, f]))
  const rows = []
  for (let i = 0; i < hunk.lines.length; i++) {
    const l = hunk.lines[i]
    const fold = byAt.get(i)
    const shut = !!fold && isShut(fold)
    const no = l.kind === 'del' ? l.oldNo : l.newNo
    rows.push(
      <tr key={i} className={cn('group/row', DIFF_TINT[l.kind])}>
        <td
          className={cn(
            'relative select-none text-right align-top tabular-nums',
            numbered ? 'w-14 pr-2 pl-3' : 'w-6',
            DIFF_NO_TONE[l.kind],
            DIFF_BAR[l.kind],
          )}
        >
          {fold && (
            <button
              type="button"
              aria-label={`${shut ? 'Unfold' : 'Fold'} ${fold.hidden.length} lines`}
              aria-expanded={!shut}
              onClick={() => toggle(fold)}
              className={cn(
                'absolute top-[3px] left-1.5 flex size-3.5 items-center justify-center rounded-[3px] text-text-faint hover:bg-surface-hover hover:text-text-strong',
                !shut && 'opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 max-sm:opacity-100',
              )}
            >
              <ChevronRight size={12} className={cn('transition-transform', !shut && 'rotate-90')} />
            </button>
          )}
          {numbered ? (no ?? '') : ''}
        </td>
        <td className="pl-2 pr-4 whitespace-pre-wrap break-all text-[var(--hl-base)]">
          <span dangerouslySetInnerHTML={{ __html: lineHtml(hl, l) || ' ' }} />
          {shut && fold && <FoldChip fold={fold} onOpen={() => toggle(fold)} />}
        </td>
      </tr>,
    )
    if (shut && fold) i = fold.to
  }
  return (
    <>
      {!first && (
        <tr>
          <td colSpan={2} className="h-6 bg-surface-inset/60 px-3 font-sans text-[11px] leading-none text-text-faint">
            {hunk.section ?? '⋯'}
          </td>
        </tr>
      )}
      {rows}
    </>
  )
}

function FoldChip({ fold, onOpen }: { fold: FoldState; onOpen: () => void }) {
  const n = fold.hidden.length - (fold.closer ? 1 : 0)
  const adds = fold.hidden.filter((l) => l.kind === 'add').length
  const dels = fold.hidden.filter((l) => l.kind === 'del').length
  // In a new file every line is added, so only an edit's counts say anything.
  const changed = !fold.whole
  return (
    <>
      <button
        type="button"
        onClick={onOpen}
        aria-label={`Show ${n} hidden line${n === 1 ? '' : 's'}`}
        className="mx-1.5 inline-flex items-center gap-1 rounded-[4px] border border-border-hairline bg-surface-inset px-1.5 align-[1px] font-sans text-[11px] leading-4 text-text-muted hover:bg-surface-hover hover:text-text-strong"
      >
        ⋯ {n} line{n === 1 ? '' : 's'}
        {changed && adds > 0 && <span className="text-status-done">+{adds}</span>}
        {changed && dels > 0 && <span className="text-status-failed">−{dels}</span>}
      </button>
      {fold.closer && <span className="text-[var(--hl-base)]">{fold.closer}</span>}
    </>
  )
}
