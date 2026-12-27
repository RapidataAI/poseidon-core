// CommonMark lets only a list starting at 1 interrupt a paragraph, so "Text\n6. item" renders as
// one run of prose. A blank line before such an item makes it the list its author meant.
const FENCE = /^ {0,3}(`{3,}|~{3,})/
const LATE_ITEM = /^ {0,3}(?!0*1[.)])\d{1,9}[.)](?:[ \t]|$)/
const NO_BREAK_AFTER = /^(?:\s*$|[ \t]|[-*+][ \t]|\d{1,9}[.)](?:[ \t]|$))/

export function separateLateOrderedLists(markdown: string): string {
  if (!/\n {0,3}\d{1,9}[.)]/.test(markdown)) return markdown
  const lines = markdown.split('\n')
  const out: string[] = []
  let fence = ''
  lines.forEach((line, i) => {
    const f = FENCE.exec(line)
    if (fence) {
      if (f && f[1][0] === fence[0] && f[1].length >= fence.length && !line.slice(f[0].length).trim()) fence = ''
    } else if (f) {
      fence = f[1]
    } else if (i > 0 && LATE_ITEM.test(line) && !NO_BREAK_AFTER.test(lines[i - 1])) {
      out.push('')
    }
    out.push(line)
  })
  return out.join('\n')
}
