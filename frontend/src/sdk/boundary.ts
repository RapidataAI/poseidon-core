import { SPECIFIER, specifier } from '../test/boundaries'

// Tests, stories, mocks and Storybook may keep reaching dashboard internals; module code goes through the sdk.
const EXEMPT = /\.(test|stories)\.tsx?$|(^|\/)(mock|testSetup|testGateway)\.tsx?$|\/(test|mocks?|\.storybook)\//
const INTERNAL = /^(@\/|@poseidon\/dashboard\/(src|modules)\/)/

type Sources = Record<string, string>

// internalImports lists each "<file> -> <specifier>" a non-exempt source imports from dashboard internals.
export function internalImports(sources: Sources): string[] {
  const out = new Set<string>()
  for (const [file, text] of Object.entries(sources)) {
    if (EXEMPT.test(file)) continue
    for (const m of text.matchAll(SPECIFIER)) {
      if (INTERNAL.test(specifier(m))) out.add(`${file} -> ${specifier(m)}`)
    }
  }
  return [...out].sort()
}

// renderTodo writes the boundaries.todo a downstream repo starts from: every internal import it has today.
export function renderTodo(sources: Sources): string {
  return (
    '# Dashboard internals module code still imports, one "<file> -> <specifier>" per line; import from\n' +
    '# @poseidon/dashboard/sdk instead. The check fails on a new line and on a stale one, so this only shrinks.\n' +
    internalImports(sources).join('\n') +
    '\n'
  )
}

// findSdkViolations fails an internal import todo does not list, a todo line no source still has, and a todo whose
// length is not todoLines: the caller pins it in code, lowering it as lines go and never raising it to fit one.
export function findSdkViolations(sources: Sources, todo: string, todoLines: number): string[] {
  const listed = todo.split('\n').map((l) => l.trim()).filter((l) => l && !l.startsWith('#'))
  const found = internalImports(sources)
  const out = listed.length === todoLines ? [] : [
    `boundaries.todo holds ${listed.length} lines and the check expects ${todoLines}: lower the number as lines go`,
  ]
  out.push(...found
    .filter((edge) => !listed.includes(edge))
    .map((edge) => `${edge.replace(' -> ', ' imports ')}; import it from @poseidon/dashboard/sdk (boundaries.todo may only shrink)`))
  for (const line of listed) {
    if (!found.includes(line)) out.push(`boundaries.todo lists "${line}", which no longer exists: delete the line`)
  }
  return out
}
