// A command a harness parses from the start of a turn, offered by the composer's / menu.
export type SlashCommand = {
  /** Command name without the leading slash. */
  name: string
  /** One-line description, matching what the harness's own menu shows. */
  description: string
  /**
   * Placeholder for the command's argument, e.g. "[instructions]". Its presence
   * is also what tells the composer to leave the caret after a trailing space
   * on completion, so the reader can type the argument straight away.
   */
  argumentHint?: string
}

// Ranks names starting with the query, then names containing it, then descriptions; within a rank the
// harness's commands come before the session's pack skills. An empty query (a bare "/") returns everything.
export function filterSlashCommands(query: string, commands: SlashCommand[], skills: SlashCommand[] = []): SlashCommand[] {
  const builtIn = new Set(commands.map((c) => c.name))
  const all = [...commands, ...skills.filter((s) => !builtIn.has(s.name))]
  const q = query.trim().toLowerCase()
  if (!q) return all
  const rank = (c: SlashCommand) =>
    c.name.startsWith(q) ? 0 : c.name.includes(q) ? 1 : c.description.toLowerCase().includes(q) ? 2 : 3
  return all.filter((c) => rank(c) < 3).sort((a, b) => rank(a) - rank(b))
}
