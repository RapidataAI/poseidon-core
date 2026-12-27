import type { PendingQuestion } from '../src/api/types.js'

const fence = '```'

// A four-question ask whose options carry AskUserQuestion's `preview`, for the question-card options.
export const CONVENTIONS_QUESTION: PendingQuestion = {
  id: 'pq-conventions',
  questions: [
    {
      header: 'Errors',
      question: 'Handlers mix thrown errors and returned Result values. Which convention should the service follow?',
      options: [
        {
          label: 'Return Result (Recommended)',
          description: 'Expected failures are values; throw only for bugs.',
          preview: `${fence}diff
 // src/orders/createOrder.ts
-export async function createOrder(input: OrderInput): Promise<Order> {
-  if (!input.items.length) throw new ValidationError('empty order')
+export async function createOrder(input: OrderInput): Promise<Result<Order, OrderError>> {
+  if (!input.items.length) return err({ kind: 'empty-order' })
   …
-  return order
+  return ok(order)
 }
${fence}

| Handler | Today | After |
|---|---|---|
| 14 throw-only | ❌ | migrate when touched |
| 9 already Result | ✅ | ✅ |

**Costs you:** a small \`Result\` helper and one lint rule.`,
        },
        {
          label: 'Throw typed errors',
          description: 'Keep exceptions; map them to HTTP codes in one middleware.',
          preview: `${fence}diff
 // src/http/errorMiddleware.ts
+if (e instanceof ValidationError) return res.status(400).json({ error: e.message })
+if (e instanceof NotFoundError) return res.status(404).json({ error: e.message })
 return res.status(500).json({ error: 'internal' })
${fence}

**Costs you:** callers can't see from a signature which errors a handler throws.
The 9 Result handlers convert back.`,
        },
        {
          label: 'Leave it mixed',
          description: 'No rule; each handler picks.',
          preview: `${fence}diff
 ## Errors
-Pick one style per service.
+Either style is fine.
${fence}

**Costs you:** every reviewer re-argues it; callers must handle both shapes.`,
        },
      ],
    },
    {
      header: 'Log retention',
      question: 'Request logs fill the volume every ~20 days. How long should they be kept?',
      options: [
        {
          label: '14 days (Recommended)',
          description: 'Covers two release cycles; disk stays under half full.',
          preview: `${fence}diff
-LOG_RETENTION_DAYS=30
+LOG_RETENTION_DAYS=14
${fence}

| | Today | After |
|---|---|---|
| Disk used | 96% | 45% |
| Oldest log | 20 days (truncated) | 14 days |
| Incidents older than 14 days last year | — | 1 |`,
        },
        {
          label: '30 days + bigger volume',
          description: 'Keep the window; double the volume.',
          preview: `${fence}diff
-volumeSize: 50Gi
+volumeSize: 100Gi
${fence}

| | Today | After |
|---|---|---|
| Disk used | 96% | 48% |
| Oldest log | 20 days (truncated) | 30 days |

**Costs you:** about twice the storage bill for logs.`,
        },
      ],
    },
    {
      header: 'New module',
      question: 'Where does the new notifications module live?',
      options: [
        {
          label: 'src/notifications/ (Recommended)',
          description: 'One folder per feature, like orders and billing.',
          preview: `${fence}
src/
  orders/                ✓ existing
  billing/               ✓ existing
  notifications/         ← new
    sendNotification.ts
    templates.ts
    notifications.test.ts
${fence}
**Moves today:** 0 files`,
        },
        {
          label: 'src/shared/notifications/',
          description: 'Treat it as shared infrastructure next to logging.',
          preview: `${fence}
src/
  shared/
    logging/             ✓ existing
    notifications/       ← new
      sendNotification.ts
      templates.ts
${fence}
**Costs you:** feature code (templates) lands in a shared folder.`,
        },
      ],
    },
    {
      header: 'Test layout',
      question: 'Tests next to the code or in a top-level tests/ folder?',
      options: [
        {
          label: 'Next to the code (Recommended)',
          description: 'Each file gets a sibling *.test.ts.',
          preview: `${fence}
src/orders/
  createOrder.ts
  createOrder.test.ts    ← sibling
${fence}`,
        },
        {
          label: 'Top-level tests/',
          description: 'Mirror src/ under tests/.',
          preview: `${fence}
tests/
  orders/
    createOrder.test.ts
src/
  orders/createOrder.ts
${fence}
**Costs you:** two trees to keep in step on every move.`,
        },
      ],
    },
  ],
}
