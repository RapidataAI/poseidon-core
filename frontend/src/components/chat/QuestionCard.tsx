import { useRef, useState } from 'react'
import { Check, X } from 'lucide-react'
import type { PendingQuestion, QuestionOption, Session } from '@/api/types'
import { useAnswerQuestion, useDismissQuestion } from '@/api/hooks'
import { chatTarget } from '@/lib/chat'
import { Markdown } from '@/components/Markdown'
import { CursorHint, type Hint } from '@/components/chat/ModeLine'
import { flash, useKeyCommand } from '@/lib/keymap'
import { cn } from '@/lib/utils'
import { ls } from '@/lib/storage'
import { useAutoGrow } from '@/lib/useAutoGrow'

// Each option and each "Something else" is a stop of the message cursor (lib/cursor).
const STOP = 'group/msg relative outline-none focus-visible:ring-2 focus-visible:ring-ring/50'

const OPTION_HINTS: Hint[] = [
  [['message.activate'], 'pick'],
  [['question.send'], 'send'],
]
const OTHER_HINTS: Hint[] = [
  [['message.activate'], 'type'],
  [['question.send'], 'send'],
]

const RECOMMENDED = /\s*\(recommended\)\s*$/i

interface Answer {
  id: string
  selected: string[][]
  other: string[]
}

// One key per chat, so a reload or chat switch keeps a half-written answer, like the composer's draft.
function useSavedAnswer(chatId: string, question: PendingQuestion) {
  const key = `question.${chatId}`
  const load = (): Answer => {
    const blank = { id: question.id, selected: question.questions.map(() => []), other: question.questions.map(() => '') }
    try {
      const saved = JSON.parse(ls.get(key) ?? 'null') as Answer | null
      return saved?.id === question.id && saved.selected.length === question.questions.length ? saved : blank
    } catch {
      return blank
    }
  }
  const [answer, setAnswer] = useState(load)
  // A new question in the same mounted card starts from its own saved answer, never the last one's.
  if (answer.id !== question.id) setAnswer(load())
  const save = (update: (prev: Answer) => Answer) =>
    setAnswer((prev) => {
      const next = update(prev)
      ls.set(key, JSON.stringify(next))
      return next
    })
  return { answer, save, clear: () => ls.remove(key) }
}

// QuestionCard renders an AskUserQuestion the agent posed (a dashboardQuestions
// vessel) as answerable buttons, so the user replies here instead of opening the
// terminal. Single-select questions use radio behaviour, multiSelect uses
// checkboxes; every question also accepts a free-text "Something else" answer —
// except a relayed dialog, where only the dialog's own options can be picked.
// Submitting POSTs to /api/sessions/{vessel}/answer, which removes the question
// and delivers the choices as a follow-up prompt that wakes the pod.
// An ask whose options carry a `preview` shows one question per tab, its options
// in a row and the focused option's preview below them.
export function QuestionCard({
  session,
  chat,
  question,
}: {
  session: Session
  chat: { id: string; sessionKey?: string }
  question: PendingQuestion
}) {
  const answer = useAnswerQuestion()
  const dismiss = useDismissQuestion()
  const card = useRef<HTMLDivElement>(null)
  const saved = useSavedAnswer(chat.id, question)
  const { selected, other } = saved.answer
  const paned = question.questions.some((q) => q.options?.some((o) => o.preview))
  const [step, setStep] = useState(0)
  const [focused, setFocused] = useState<string | null>(null)

  const toggle = (qi: number, label: string) => {
    const multi = !!question.questions[qi].multiSelect
    saved.save((prev) => {
      const next = prev.selected.map((s) => [...s])
      const cur = next[qi]
      if (multi) {
        next[qi] = cur.includes(label) ? cur.filter((l) => l !== label) : [...cur, label]
      } else {
        next[qi] = cur.includes(label) ? [] : [label]
      }
      return { ...prev, selected: next }
    })
  }
  const setOtherAt = (qi: number, text: string) =>
    saved.save((prev) => {
      const next = [...prev.other]
      next[qi] = text
      return { ...prev, other: next }
    })
  const goTo = (n: number) => {
    setStep(n)
    setFocused(null)
  }

  // Every question needs an answer (a selected option or some free text) before
  // we let the user submit — a half-answered multi-question ask would confuse the
  // agent on resume.
  const isAnswered = (i: number) => selected[i].length > 0 || other[i].trim() !== ''
  const answered = question.questions.every((_q, i) => isAnswered(i))
  const submitting = answer.isPending
  const dismissing = dismiss.isPending
  const busy = submitting || dismissing

  const submit = () => {
    if (!answered || busy) return
    answer.mutate(
      {
        vessel: session.name,
        questionId: question.id,
        ...chatTarget(chat),
        responses: question.questions.map((_q, i) => ({
          selected: selected[i],
          other: other[i].trim() || undefined,
        })),
      },
      { onSuccess: saved.clear },
    )
  }

  const inCard = () => !!card.current?.contains(document.activeElement)
  // An option is a button, so Enter picks it natively; a "Something else" stop hands Enter to its field.
  useKeyCommand('message.activate', () => {
    const el = document.activeElement
    if (!inCard() || !(el instanceof HTMLElement) || el.dataset.cursor !== 'other') return false
    el.querySelector('textarea')?.focus()
  })
  useKeyCommand('question.send', () => {
    if (!inCard()) return false
    if (!answered) flash('Pick an answer first')
    else submit()
  })

  const renderOther = (qi: number) =>
    !question.dialog && (
      <div data-cursor="other" tabIndex={-1} className={cn('flex flex-col rounded-lg', STOP)}>
        <CursorHint hints={OTHER_HINTS} />
        <OtherField
          value={other[qi]}
          disabled={busy}
          onChange={(text) => setOtherAt(qi, text)}
          onSubmit={submit}
          placeholder={question.questions[qi].options?.length ? 'Something else…' : 'Your answer…'}
        />
      </div>
    )


  const current = question.questions[step]
  const currentOptions = current.options ?? []
  const shown =
    currentOptions.find((o) => o.label === focused) ??
    currentOptions.find((o) => selected[step].includes(o.label)) ??
    currentOptions[0]
  const lastStep = !paned || step === question.questions.length - 1

  return (
    <div
      ref={card}
      className={cn(
        'mx-auto w-full rounded-xl border border-status-waiting/30 bg-status-waiting/5 p-4',
        // Previews break out of the transcript column to the chat pane's width (its @container).
        paned ? 'relative left-1/2 w-[min(80rem,calc(100cqw-3rem))] max-w-none! -translate-x-1/2' : 'max-w-[80%]',
      )}
    >
      <div className="mb-3 flex items-center gap-2 type-ui font-medium text-status-waiting">
        <span className="size-2 animate-pulse rounded-full bg-status-waiting" />
        The agent needs your input
      </div>

      {paned ? (
        <>
          {question.questions.length > 1 && (
            <div className="mb-3 flex flex-wrap gap-1.5">
              {question.questions.map((q, i) => (
                <button
                  key={i}
                  type="button"
                  onClick={() => goTo(i)}
                  className={cn(
                    'flex items-center gap-1 rounded-full border px-2.5 py-1 type-label transition-colors',
                    i === step
                      ? 'border-primary bg-primary/10 text-text-strong'
                      : 'border-border-hairline text-text-muted hover:border-border-strong',
                  )}
                >
                  {isAnswered(i) && <Check size={11} strokeWidth={3} className="text-status-done" />}
                  {q.header || `Question ${i + 1}`}
                </button>
              ))}
            </div>
          )}
          <div className="mb-3 whitespace-pre-wrap type-body text-text-strong">{current.question}</div>
          <div className="flex flex-col gap-3">
            <div className="grid gap-1.5 md:grid-cols-[repeat(auto-fit,minmax(14rem,1fr))]">
              {currentOptions.map((opt) => (
                <OptionRow
                  key={opt.label}
                  opt={opt}
                  on={selected[step].includes(opt.label)}
                  multi={!!current.multiSelect}
                  busy={busy}
                  badge
                  onPick={() => toggle(step, opt.label)}
                  onFocus={() => setFocused(opt.label)}
                />
              ))}
            </div>
            <PreviewPane options={currentOptions} shown={shown} />
            {renderOther(step)}
          </div>
        </>
      ) : (
        <div className="flex flex-col gap-4">
          {question.questions.map((q, qi) => (
            <div key={qi} className="flex flex-col gap-2">
              {q.header && <div className="type-label text-text-faint">{q.header}</div>}
              <div className="whitespace-pre-wrap type-body text-text-strong">{q.question}</div>
              <div className="flex flex-col gap-1.5">
                {(q.options ?? []).map((opt) => (
                  <OptionRow
                    key={opt.label}
                    opt={opt}
                    on={selected[qi].includes(opt.label)}
                    multi={!!q.multiSelect}
                    busy={busy}
                    badge={false}
                    onPick={() => toggle(qi, opt.label)}
                  />
                ))}
                {renderOther(qi)}
              </div>
            </div>
          ))}
        </div>
      )}

      <div className="mt-4 flex items-center gap-3">
        {/* Dismiss clears the question without answering. The pod stays waiting;
            a genuinely new question re-surfaces the card. */}
        <button
          type="button"
          onClick={() => !busy && dismiss.mutate(session.name, { onSuccess: saved.clear })}
          disabled={busy}
          title="Dismiss this question without answering"
          className="flex items-center gap-1.5 rounded-lg px-2.5 py-2 type-ui font-medium text-text-muted hover:bg-surface-hover hover:text-text-strong disabled:opacity-40"
        >
          <X size={14} strokeWidth={2.5} />
          {dismissing ? 'Dismissing…' : 'Dismiss'}
        </button>
        <div className="ml-auto flex items-center gap-3">
          {answer.isError && (
            <span className="type-meta text-status-failed">Couldn’t send — try again.</span>
          )}
          {dismiss.isError && (
            <span className="type-meta text-status-failed">Couldn’t dismiss — try again.</span>
          )}
          {paned && step > 0 && (
            <button
              type="button"
              onClick={() => goTo(step - 1)}
              className="rounded-lg px-3 py-2 type-ui font-medium text-text-muted hover:bg-surface-hover"
            >
              Back
            </button>
          )}
          {lastStep ? (
            <button
              type="button"
              onClick={submit}
              disabled={!answered || busy}
              className="rounded-lg bg-primary px-4 py-2 type-ui font-medium text-primary-foreground disabled:opacity-40"
            >
              {submitting ? 'Sending…' : 'Send answer'}
            </button>
          ) : (
            <button
              type="button"
              onClick={() => goTo(step + 1)}
              className="rounded-lg border border-border-strong px-4 py-2 type-ui font-medium text-text-strong hover:bg-surface-hover"
            >
              Next
            </button>
          )}
        </div>
      </div>
    </div>
  )

}

// OtherField wraps and grows with its text: Enter sends, Shift+Enter adds a line, as in the composer.
function OtherField({
  value,
  disabled,
  onChange,
  onSubmit,
  placeholder,
}: {
  value: string
  disabled: boolean
  onChange: (text: string) => void
  onSubmit: () => void
  placeholder: string
}) {
  const ref = useRef<HTMLTextAreaElement>(null)
  useAutoGrow(ref, value)
  return (
    <textarea
      ref={ref}
      rows={1}
      value={value}
      disabled={disabled}
      onChange={(e) => onChange(e.target.value)}
      onKeyDown={(e) => {
        if (e.nativeEvent.isComposing || e.keyCode === 229) return
        if (e.key === 'Enter' && !e.shiftKey) {
          e.preventDefault()
          onSubmit()
        }
      }}
      placeholder={placeholder}
      className="max-h-60 resize-none rounded-lg border border-border-hairline bg-surface-card px-3 py-2 type-body text-text-strong placeholder:text-text-faint focus:border-border-focus focus:outline-none disabled:opacity-50"
    />
  )
}

// PreviewPane stacks every option's preview in one grid cell and shows one, so the pane keeps the
// tallest preview's height: a pane that resized on hover moved the options under the pointer.
function PreviewPane({ options, shown }: { options: QuestionOption[]; shown?: QuestionOption }) {
  return (
    <div className="min-w-0 rounded-lg border border-border-hairline bg-surface-card p-3">
      {shown && (
        <div className="mb-2 type-label text-text-faint">
          Preview · <span className="text-text-muted">{shown.label.replace(RECOMMENDED, '')}</span>
        </div>
      )}
      <div className="grid [&>*]:[grid-area:1/1]">
        {options.map((o) => (
          <div key={o.label} aria-hidden={o !== shown} className={cn('min-w-0 [&_pre]:overflow-x-auto', o !== shown && 'invisible')}>
            {o.preview ? <Markdown>{o.preview}</Markdown> : <div className="type-meta text-text-faint">No preview for this option.</div>}
          </div>
        ))}
      </div>
    </div>
  )
}

function OptionRow({
  opt,
  on,
  multi,
  busy,
  badge,
  onPick,
  onFocus,
}: {
  opt: QuestionOption
  on: boolean
  multi: boolean
  busy: boolean
  badge: boolean
  onPick: () => void
  onFocus?: () => void
}) {
  const recommended = badge && RECOMMENDED.test(opt.label)
  return (
    <button
      type="button"
      onClick={onPick}
      onMouseEnter={onFocus}
      onFocus={onFocus}
      disabled={busy}
      data-cursor="option"
      className={cn(
        'flex items-start gap-2.5 rounded-lg border px-3 py-2 text-left type-ui transition-colors disabled:opacity-50',
        STOP,
        on
          ? 'border-primary bg-primary/10 text-text-strong'
          : 'border-border-hairline bg-surface-card text-text-body hover:border-border-strong',
      )}
    >
      <CursorHint hints={OPTION_HINTS} />
      <span
        className={cn(
          'mt-0.5 flex size-4 flex-none items-center justify-center border',
          multi ? 'rounded' : 'rounded-full',
          on ? 'border-primary bg-primary text-primary-foreground' : 'border-border-strong',
        )}
      >
        {on && <Check size={12} strokeWidth={3} />}
      </span>
      <span className="min-w-0">
        <span className="font-medium">{recommended ? opt.label.replace(RECOMMENDED, '') : opt.label}</span>
        {recommended && (
          <span className="ml-1.5 rounded-full bg-primary/15 px-1.5 py-px type-label text-primary">Recommended</span>
        )}
        {opt.description && <span className="block type-meta text-text-muted">{opt.description}</span>}
      </span>
    </button>
  )
}
