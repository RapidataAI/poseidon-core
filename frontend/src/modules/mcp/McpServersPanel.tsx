import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { ApiError } from '@/api/client'
import { usePacks, useSavePackFile } from '@/api/hooks'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { pageBeforeSettings } from '@/lib/pageBeforeSettings'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { cn } from '@/lib/utils'
import { useConnections, useDisconnect, useRemoveServer } from './api'
import { serverYaml, type Kind } from './mcpServerYaml'
import type { Connection, ConnectionLapse } from './types'

const ID = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/
const VAR = /^[A-Za-z_][A-Za-z0-9_]*$/
const SERVER_REMOVE = 'mcp.server.remove'


const KINDS: [Kind, string][] = [
  ['oauth', 'Hosted, sign in (OAuth)'],
  ['header', 'Hosted, API key'],
  ['command', 'Local command'],
]

function connectHref(id: string) {
  const back = pageBeforeSettings()
  return `/api/connections/${encodeURIComponent(id)}/connect${back ? `?return=${encodeURIComponent(back)}` : ''}`
}

function packLabel(pack: string) {
  if (pack.startsWith('user/')) return 'mine'
  if (pack.startsWith('org/')) return 'org'
  return pack
}

const LAPSES: Record<ConnectionLapse['reason'], string> = {
  moved: 'Its address changed since you connected',
  expired: 'Expired and cannot renew',
  refused: 'Expired or revoked: renewing it failed',
  revoked: 'Revoked: renewing it failed',
}

// lapseText says why a grant stopped working and since when, so the owner knows to reconnect.
function lapseText(l: ConnectionLapse): string {
  const when = l.at ? ` on ${new Date(l.at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}` : ''
  return `${LAPSES[l.reason] ?? 'Stopped working'}${l.reason === 'moved' ? '' : when}${l.detail ? ` (${l.detail})` : ''}. Sessions get no tools from it until you reconnect.`
}

function Status({ c }: { c: Connection }) {
  if (c.auth === 'oauth') {
    if (!c.available) return <span className="type-meta text-status-failed">can't connect</span>
    if (c.lapse) return <span className="type-meta text-status-failed">needs reconnecting</span>
    return c.connected ? (
      <span className="type-meta text-status-done">connected</span>
    ) : (
      <span className="type-meta text-status-pending">not connected</span>
    )
  }
  const missing = (c.requires ?? []).filter((r) => !r.set)
  if (missing.length > 0) {
    return (
      <>
        <span className="type-code text-status-pending">needs {missing.map((r) => r.name).join(', ')}</span>
        <Button size="xs" variant="ghost" asChild>
          <Link to={`/settings/you?secret=${encodeURIComponent(missing[0].name)}`}>Add key</Link>
        </Button>
      </>
    )
  }
  return <span className="type-meta text-text-muted">{c.auth === 'key' ? 'key set' : 'ready'}</span>
}

// McpServersPanel lists every MCP server the viewer's packs give their sessions, connects the
// oauth ones, and publishes a new one as mcp/<id>.yaml into a pack they can write.
export function McpServersPanel() {
  const { data: rows, error, isLoading } = useConnections()
  const { data: packs } = usePacks()
  const disconnect = useDisconnect()
  const save = useSavePackFile()
  const removeServer = useRemoveServer()
  const removing = usePendingIds(SERVER_REMOVE)
  const [params] = useSearchParams()
  const settled = params.get('connection')
  const outcome = params.get('outcome')

  const [id, setId] = useState('')
  const [kind, setKind] = useState<Kind>('oauth')
  const [target, setTarget] = useState('')
  const [title, setTitle] = useState('')
  const [keyVar, setKeyVar] = useState('')
  const [pack, setPack] = useState('')
  const [saveError, setSaveError] = useState<string | null>(null)
  const [added, setAdded] = useState<string | null>(null)
  const [removeError, setRemoveError] = useState<string | null>(null)

  if (isLoading) return <p className="type-body text-text-muted">Loading MCP servers…</p>
  if (error || !rows) {
    const status = error instanceof ApiError ? error.status : 0
    return (
      <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">
        {status === 404 ? 'MCP servers are not available on this gateway.' : 'Could not load MCP servers.'}
      </p>
    )
  }

  const writable = (packs?.packs ?? []).filter((p) => p.scope === 'user')
  const chosen = writable.find((p) => p.name === pack) ?? writable.find((p) => p.scope === 'user') ?? writable[0]
  const needsKey = kind === 'header'
  const valid =
    ID.test(id) &&
    !removing.has(id) &&
    target.trim() !== '' &&
    (kind === 'command' || target.startsWith('https://')) &&
    (!needsKey || VAR.test(keyVar)) &&
    (keyVar === '' || VAR.test(keyVar)) &&
    chosen !== undefined
  const yaml = serverYaml(kind, target.trim(), title.trim(), keyVar.trim())
  const exists = rows.some((r) => r.id === id)
  const visible = rows.filter((c) => !removing.has(c.id))
  const settledTitle = rows.find((r) => r.id === settled)?.title ?? settled

  function remove(c: Connection) {
    const seenRev = writable.find((p) => p.name === c.pack)?.rev ?? 0
    setRemoveError(null)
    actLater(SERVER_REMOVE, [c.id], `Removed ${c.title}`, () =>
      removeServer(c, seenRev).catch((e) => setRemoveError(e instanceof Error ? e.message : `Removing ${c.title} failed. Please try again.`)),
    )
  }

  function add() {
    if (!chosen) return
    setSaveError(null)
    save.mutate(
      { pack: chosen.name, path: `mcp/${id}.yaml`, content: yaml, baseRev: chosen.rev ?? 0, message: `add MCP server ${id}` },
      {
        onSuccess: () => {
          setAdded(id)
          setId('')
          setTarget('')
          setTitle('')
          setKeyVar('')
        },
        onError: (e) => setSaveError(e instanceof ApiError ? e.message : 'Publishing failed. Please try again.'),
      },
    )
  }

  return (
    <div className="flex flex-col gap-4">
      {settled && outcome === 'connected' && <p className="type-meta text-status-done">{settledTitle} connected.</p>}
      {settled && outcome === 'failed' && <p className="type-meta text-status-failed">Connecting {settledTitle} failed — try again.</p>}
      {settled && outcome === 'wrong-workspace' && (
        <p className="type-meta text-status-failed">That account is in another workspace — sign in to your organization&apos;s.</p>
      )}

      {removeError && <p className="type-meta text-status-failed">{removeError}</p>}
      <div className="divide-y divide-border-hairline rounded-lg border border-border-hairline">
        {visible.length === 0 && <p className="p-4 type-body text-text-muted">No MCP servers in your packs.</p>}
        {visible.map((c) => (
          <div key={c.id} className={cn('flex flex-wrap items-center gap-3 p-3', added === c.id && 'bg-surface-active')}>
            <div className="min-w-0 flex-1 basis-full sm:basis-0">
              <p className="truncate type-ui font-medium text-text-strong">
                {c.title}
                {c.title !== c.id && <span className="ml-2 type-code font-normal text-text-muted">{c.id}</span>}
              </p>
              <p className="truncate type-meta text-text-muted">
                {packLabel(c.pack)} · {c.auth === 'oauth' ? 'sign in' : c.auth === 'key' ? 'API key' : 'no credentials'}
                {c.error && (
                  <span className="text-status-failed" title={c.error}>
                    {' '}
                    · {c.error}
                  </span>
                )}
              </p>
              {c.lapse && <p className="type-meta text-status-failed break-words">{lapseText(c.lapse)}</p>}
            </div>
            <Status c={c} />
            {c.auth === 'oauth' && c.available && (
              <Button size="xs" variant={c.connected && !c.lapse ? 'ghost' : 'default'} asChild>
                <a href={connectHref(c.id)}>{c.connected || c.lapse ? 'Reconnect' : 'Connect'}</a>
              </Button>
            )}
            {c.auth === 'oauth' && c.connected && (
              <Button size="xs" variant="ghost" disabled={disconnect.isPending} onClick={() => disconnect.mutate(c.id)}>
                Disconnect
              </Button>
            )}
            {writable.some((p) => p.name === c.pack) && (
              <Button size="xs" variant="ghost" onClick={() => remove(c)}>
                Remove
              </Button>
            )}
          </div>
        ))}
      </div>

      <div className="flex flex-col gap-2 rounded-lg border border-border-hairline p-3">
        <p className="type-heading text-text-strong">Add MCP server</p>
        <div className="flex flex-col gap-2 sm:flex-row">
          <Input aria-label="Server id" placeholder="acme-mcp" className="type-code sm:w-36" value={id} onChange={(e) => setId(e.target.value)} />
          <Select value={kind} onValueChange={(v) => setKind(v as Kind)}>
            <SelectTrigger aria-label="Kind" className="sm:w-56">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {KINDS.map(([k, label]) => (
                <SelectItem key={k} value={k}>
                  {label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <Input
          aria-label={kind === 'command' ? 'Command' : 'URL'}
          placeholder={kind === 'command' ? 'npx -y @acme/mcp-server@1.4.0' : 'https://mcp.example.com/mcp'}
          className="type-code"
          value={target}
          onChange={(e) => setTarget(e.target.value)}
        />
        <div className="flex flex-col gap-2 sm:flex-row">
          <Input aria-label="Title" placeholder="Acme" className="sm:flex-1" value={title} onChange={(e) => setTitle(e.target.value)} />
          {kind !== 'oauth' && (
            <Input
              aria-label="Secret name"
              placeholder={needsKey ? 'ACME_MCP_API_KEY' : 'ACME_API_KEY (optional)'}
              className="type-code sm:w-52"
              value={keyVar}
              onChange={(e) => setKeyVar(e.target.value)}
            />
          )}
          <Select value={chosen?.name ?? ''} onValueChange={setPack}>
            <SelectTrigger aria-label="Pack" className="sm:w-40">
              <SelectValue placeholder="pack" />
            </SelectTrigger>
            <SelectContent>
              {writable.map((p) => (
                <SelectItem key={p.name} value={p.name}>
                  {packLabel(p.name)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <pre className="overflow-x-auto rounded-md bg-surface-inset p-2 type-code text-text-muted">
          {`${chosen?.name ?? 'pack'} → mcp/${id || '<id>'}.yaml\n\n${yaml}`}
        </pre>
        {exists && <p className="type-meta text-status-pending">{id} already exists; saving replaces it in that pack.</p>}
        {saveError && <p className="type-meta text-status-failed">{saveError}</p>}
        {added && (
          <p className="type-meta text-status-done">
            {added} added. New sessions get it; a running one on its next restart.
          </p>
        )}
        <div>
          <Button size="sm" disabled={!valid || save.isPending} onClick={add}>
            Add server
          </Button>
        </div>
        <p className="type-meta text-text-muted">
          {kind === 'oauth' ? (
            'Connect it here once it is added; the token stays in the gateway and only chats you authored can use it.'
          ) : (
            <>
              Put the key in{' '}
              <Link to="/settings/you" className="text-primary hover:underline">
                Secrets
              </Link>{' '}
              under that name; the file only references it.
            </>
          )}
        </p>
      </div>
    </div>
  )
}
