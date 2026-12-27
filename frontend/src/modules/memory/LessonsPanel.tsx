import { useState } from 'react'
import { Markdown } from '@/components/Markdown'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { timeAgo } from '@/lib/format'
import { notify } from '@/lib/notice'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { useDecideLesson, useLessons, useLessonSharing, useSetLessonSharing } from './api'
import type { Lesson, Lessons, LessonStatus } from './types'

const DECIDING = 'lesson.decide'

const GROUPS: { status: LessonStatus; title: string }[] = [
  { status: 'live', title: 'Live' },
  { status: 'open', title: 'Waiting for a second person’s agent or a trigger' },
  { status: 'retired', title: 'Left on their own' },
  { status: 'promoted', title: 'Promotion started' },
  { status: 'dismissed', title: 'Dismissed' },
]

export function LessonsPanel() {
  return (
    <div className="flex flex-col gap-4">
      <Sharing />
      <LessonList />
    </div>
  )
}

function Sharing() {
  const { data, error } = useLessonSharing()
  const set = useSetLessonSharing()
  if (error) return <p className="type-body text-status-failed">Could not load your lesson sharing.</p>
  return (
    <div className="flex items-center gap-3 rounded-xl border border-border-hairline px-4 py-3">
      <div className="min-w-0 flex-1">
        <div className="type-ui font-medium text-text-strong">Share lessons with the org</div>
        <p className="mt-0.5 type-meta text-text-muted">
          On, your memory&apos;s tidy-up nominates rules any colleague would need, written without names. Your memory itself is never shared.
          Off, you still see other people&apos;s lessons.
        </p>
      </div>
      <Switch checked={data?.share ?? true} disabled={!data} onCheckedChange={(share) => set.mutate(share)} label="Share lessons with the org" />
    </div>
  )
}

function LessonList() {
  const { data, error } = useLessons()
  const deciding = usePendingIds(DECIDING)
  if (error) return <p className="type-body text-status-failed">Could not load the org&apos;s lessons.</p>
  if (!data) return null
  const lessons = data.lessons.filter((l) => !deciding.has(String(l.id)))
  const groups = GROUPS.map((g) => ({ ...g, lessons: lessons.filter((l) => l.status === g.status) })).filter((g) => g.lessons.length > 0)
  if (groups.length === 0) return <p className="type-body text-text-muted">No lessons are shown to agents yet.</p>
  return groups.map((g) => <Group key={g.status} title={g.title} lessons={g.lessons} open={g.status === 'live'} can={data} />)
}

type Can = Pick<Lessons, 'canDismiss' | 'canPromote'>

function Group({ title, lessons, open, can }: { title: string; lessons: Lesson[]; open: boolean; can: Can }) {
  const [shown, setShown] = useState(open)
  return (
    <section className="flex flex-col gap-2">
      <button type="button" aria-expanded={shown} onClick={() => setShown(!shown)} className="self-start type-ui font-medium text-text-strong">
        {title} <span className="text-text-faint">{lessons.length}</span>
      </button>
      {shown && (
        <ul className="flex flex-col gap-2">
          {lessons.map((l) => (
            <LessonRow key={l.id} lesson={l} can={can} />
          ))}
        </ul>
      )}
    </section>
  )
}

function people(n: number, what: string): string {
  return `${n} ${n === 1 ? 'person' : 'people'} ${what}`
}

function LessonRow({ lesson: l, can }: { lesson: Lesson; can: Can }) {
  const decide = useDecideLesson()
  const act = (verb: 'promote' | 'dismiss', label: string) =>
    actLater(DECIDING, [String(l.id)], label, async () => {
      const { chatId } = await decide.mutateAsync({ id: l.id, verb })
      if (chatId) notify({ label: `Promoted lesson ${l.id}`, link: { href: `/chat/${chatId}`, label: 'Open chat' } })
    })
  const facts = [
    l.target === 'org' ? 'everywhere' : l.target.slice('repo:'.length),
    people(l.holders, 'learned it'),
    ...(l.status === 'live' ? [`helped ${l.helped} · unrelated ${l.off} · wrong ${l.wrong} in 30 days`] : []),
    timeAgo(l.since),
  ]
  return (
    <li className="rounded-md border border-border-hairline bg-surface-card px-3 py-2">
      <div className="min-w-0 type-body">
        <Markdown>{l.body}</Markdown>
      </div>
      {l.trigger && <p className="mt-1 break-all type-code text-text-muted">{l.trigger}</p>}
      {l.reason && <p className="mt-1 break-words type-meta text-text-muted">{l.reason}</p>}
      <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="min-w-0 flex-1 type-meta text-text-faint">{facts.join(' · ')}</span>
        {can.canPromote && (l.status === 'open' || l.status === 'live') && (
          <Button
            size="xs"
            variant="ghost"
            title="Have an agent write this into the org pack at once, or open a pull request in the repo it names"
            onClick={() => act('promote', `Promoted lesson ${l.id}`)}
          >
            Promote
          </Button>
        )}
        {can.canDismiss && (l.status === 'open' || l.status === 'live' || l.status === 'retired') && (
          <Button size="xs" variant="ghost" title="Take it away for good: nobody’s agent nominates it again" onClick={() => act('dismiss', `Dismissed lesson ${l.id}`)}>
            Dismiss
          </Button>
        )}
      </div>
    </li>
  )
}
