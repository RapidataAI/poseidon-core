import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, ArrowUp, Cpu } from 'lucide-react'
import { useCreateSession, useMachines } from '@/api/hooks'
import { ApiError } from '@/api/client'
import type { CreateSessionRequest, MachineOption } from '@/api/types'
import { agentCatalog, credentialSlotFor } from '@/lib/agentCatalog'
import { vesselProviderForModel } from '@/lib/providers'
import { useLaunchTarget } from '@/lib/useLaunchTarget'
import { useComposerImages } from '@/lib/composerImages'
import { useKeyCommand } from '@/lib/keymap'
import { createdChatRoute } from '@/components/chat/openCreatedChat'
import { useDraft } from '@/components/chat/chatActions'
import { ComposerBox, ComposerTextarea } from '@/components/chat/ComposerBox'
import { ComposerImages } from '@/components/chat/ComposerImages'
import { AttachButton } from '@/components/chat/AttachButton'
import { draftToolSlot } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { FavoriteChips } from '@/components/chat/FavoriteChips'
import { ModelPicker } from '@/components/chat/ModelPicker'
import { ModeLine } from '@/components/chat/ModeLine'
import { CredentialDialog } from '@/components/CredentialDialog'
import { beginStart, dropStart, failStart, settleStart, useFailedStart } from '@/lib/startingChats'
import { STANDARD_MACHINE, machineLabel } from '@/lib/machines'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'
import { TridentMark } from '@/components/TridentMark'

// Namespaced beside per-chat `draft.<chatId>` keys; chat ids never collide with "new".
const DRAFT_KEY = 'draft.new'

export function NewChat() {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const create = useCreateSession()
  const [text, setDraft] = useDraft(DRAFT_KEY)
  const launch = useLaunchTarget({ persist: true })
  const { agents, harness: activeHarness, model, effort } = launch

  const machines = useMachines().data
  const [machine, setMachine] = useState(STANDARD_MACHINE)
  const [err, setErr] = useState('')
  const [credOpen, setCredOpen] = useState(false)
  const [credKind, setCredKind] = useState('')
  const ref = useRef<HTMLTextAreaElement>(null)
  const ci = useComposerImages()

  // `c` on the home route focuses the composer like `i`.
  useKeyCommand('chat.new', () => ref.current?.focus())

  const failed = useFailedStart()
  const [takenBack, setTakenBack] = useState<string>()
  if (failed && failed.id !== takenBack) {
    setTakenBack(failed.id)
    if (!text) setDraft(failed.prompt)
    ci.restore(failed.staged)
    setErr(failed.error ?? '')
    if (failed.slot) {
      setCredKind(failed.slot)
      setCredOpen(true)
    }
  }
  useEffect(() => {
    if (failed) dropStart(failed.id)
  }, [failed])

  const hasHarness = agentCatalog().harnesses.length > 0
  const canSubmit = !!activeHarness && !ci.uploading && (!!text.trim() || ci.hasReady)

  const submit = () => {
    if (!canSubmit) return
    const prompt = text.trim()
    const body: CreateSessionRequest = {
      prompt,
      mode: 'cli',
      model,
      provider: vesselProviderForModel(model),
      harness: activeHarness,
      ...(effort ? { effort } : {}),
      ...(machine !== STANDARD_MACHINE ? { machine } : {}),
      agentMode: 'build',
      images: ci.readyImages(),
    }
    setErr('')
    const id = beginStart(prompt, ci.take())
    setDraft('')
    navigate(`/chat/${id}`, { replace: true })
    create.mutateAsync(body).then(
      async (session) => settleStart(id, await createdChatRoute(session.name, qc)),
      (e) => failStart(id, startFailure(e)),
    )
  }

  return (
    <div className="flex h-full flex-col items-center justify-center px-6">
      <div className="w-full max-w-[640px] text-center">
        <div className="mx-auto mb-4 flex size-11 items-center justify-center rounded-xl bg-accent-live/12 text-accent-live">
          <TridentMark size={24} />
        </div>
        <h1 data-part="hero-title" className="type-display text-text-strong">Start a new chat</h1>
        <p className="mx-auto mt-2 max-w-md type-body text-text-muted">
          Describe what you want to work on and press Enter.
        </p>

        <ComposerBox onFiles={ci.addFiles} className="mt-6 text-left shadow-sm">
          <div className="flex items-center max-sm:flex-wrap gap-3 rounded-t-2xl border-b border-border-hairline bg-surface-inset/60 px-3 py-2.5">
            {hasHarness ? (
              <>
                <ModelPicker
                  harness={activeHarness}
                  model={model}
                  onSelect={launch.select}
                  effort={effort}
                  onEffort={launch.selectEffort}
                  canSwitch
                  pinnedModel={launch.pinnedModel}
                  pinnedEffort={launch.pinnedEffort}
                  onPin={launch.pin}
                  variant="band"
                  note="applies to this new chat"
                  className="min-w-0 max-w-max flex-[1_0_8rem]"
                />
                <FavoriteChips
                  harness={activeHarness}
                  model={model}
                  agents={agents}
                  onSelect={launch.select}
                  className="max-sm:order-last max-sm:h-9 max-sm:basis-full"
                />
              </>
            ) : (
              <div role="status" className="flex items-start gap-2.5 py-0.5 text-left">
                <AlertTriangle size={16} className="mt-0.5 flex-none text-status-review" />
                <p className="type-meta text-text-muted">
                  <span className="font-medium text-text-strong">No agent harness is enabled.</span>{' '}
                  Enable a harness module with <code className="type-code">modules.&lt;id&gt;.enabled=true</code> in Helm
                  (or <code className="type-code">POSEIDON_MODULES_ENABLED=&lt;id&gt;</code> locally).
                </p>
              </div>
            )}
            {machines && machines.length > 1 && (
              <MachinePicker machines={machines} value={machine} onChange={setMachine} />
            )}
          </div>
          <ComposerTextarea
            textareaRef={ref}
            value={text}
            autoFocus
            onChange={setDraft}
            onFiles={ci.addFiles}
            onSubmit={submit}
            rows={3}
            placeholder="e.g. Investigate why the staging deploy is crashing…"
            className="min-h-[4.5rem] px-4 pb-1 pt-3"
          />
          <div className="px-2">
            <ComposerImages images={ci.images} onRemove={ci.remove} />
          </div>
          <div className="flex items-center gap-1 px-2.5 pb-2.5">
            <AttachButton onFiles={ci.addFiles} />
            {draftToolSlot().map(({ id, Component }) => (
              <SlotBoundary key={id} moduleId={id} slot="DraftTool">
                <Component draft={text} setDraft={setDraft} />
              </SlotBoundary>
            ))}
            <div className="flex-1" />
            <button
              onClick={submit}
              disabled={!canSubmit}
              aria-label="Start chat"
              className="flex size-9 items-center justify-center rounded-full bg-primary text-primary-foreground disabled:opacity-40"
            >
              <ArrowUp size={18} />
            </button>
          </div>
        </ComposerBox>
        <ModeLine home send="start" />
        {err && <p className="mt-3 type-meta text-status-failed">{err}</p>}
      </div>

      <CredentialDialog open={credOpen} onOpenChange={setCredOpen} highlight={credKind} />
    </div>
  )
}

function startFailure(e: unknown): { error: string; slot?: string } {
  const slot = e instanceof ApiError ? credentialSlotFor(e) : undefined
  if (slot) return { error: '', slot }
  if (e instanceof ApiError && e.precondition) return { error: e.message }
  return { error: 'Failed to start chat — please try again.' }
}

function MachinePicker({
  machines,
  value,
  onChange,
}: {
  machines: MachineOption[]
  value: string
  onChange: (v: string) => void
}) {
  const custom = value !== STANDARD_MACHINE
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        aria-label="Machine"
        title={`Machine: ${machineLabel(machines, value)}`}
        className={cn(
          'ml-auto flex flex-none items-center gap-1.5 rounded-lg p-2 type-ui hover:bg-surface-hover hover:text-text-strong focus:outline-none',
          custom ? 'text-text-strong' : 'text-text-muted',
        )}
      >
        <Cpu size={15} />
        {custom && <span>{machineLabel(machines, value)}</span>}
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-40">
        <DropdownMenuLabel className="type-label text-text-muted">Machine</DropdownMenuLabel>
        <DropdownMenuRadioGroup value={value} onValueChange={onChange}>
          {machines.map((m) => (
            <DropdownMenuRadioItem key={m.name} value={m.name} className="type-ui">
              {m.label}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
