// remark-math only recognizes dollar delimiters, but models routinely emit
// LaTeX as \(...\) and \[...\]. Rewrite those to $$-delimited math before
// parsing ($$ inline for \(..\), a $$ block for \[..\]), skipping code fences
// and inline code spans so regex examples like `\(foo\)` survive. Single-$
// math stays off in the renderer — "$5 and $10" must not become a formula.
const CODE_SEGMENT = /(```[\s\S]*?(?:```|$)|~~~[\s\S]*?(?:~~~|$)|`[^`\n]*`)/g

// A line holding only $$..$$ is display math to its author but inline to remark-math. The
// prefix repeats on each line so the block stays inside its quote or list item.
const ONE_LINE_DISPLAY = /^([ \t]*(?:>[ \t]*)*)\$\$((?:\\.|[^$\\\n])+)\$\$[ \t]*$/gm

// (?<!\\) leaves LaTeX's \\[6pt] / \\( line breaks alone; they are not delimiters.
function convert(text: string, startsMidLine: boolean, endsMidLine: boolean): string {
  return text
    .replace(ONE_LINE_DISPLAY, (line: string, prefix: string, body: string, at: number) =>
      (startsMidLine && at === 0) || (endsMidLine && at + line.length === text.length)
        ? line
        : `${prefix}$$\n${prefix}${body.trim()}\n${prefix}$$`,
    )
    .replace(/(?<!\\)\\\[([\s\S]*?)\\\]/g, (_, body: string) => `\n$$\n${body.trim()}\n$$\n`)
    .replace(/(?<!\\)\\\(([\s\S]*?)\\\)/g, (_, body: string) => `$$${body.trim()}$$`)
}

export function normalizeMathDelimiters(markdown: string): string {
  if (!markdown.includes('\\(') && !markdown.includes('\\[') && !markdown.includes('$$')) return markdown
  const segments = markdown.split(CODE_SEGMENT)
  return segments
    .map((segment, i) => (i % 2 === 0 ? convert(segment, i > 0, i < segments.length - 1) : segment))
    .join('')
}
