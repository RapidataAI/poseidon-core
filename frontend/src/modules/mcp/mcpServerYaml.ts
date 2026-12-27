export type Kind = 'oauth' | 'header' | 'command'

// serverYaml is the mcp/<id>.yaml the form publishes; secrets stay ${VAR} references, never values.
export function serverYaml(kind: Kind, target: string, title: string, keyVar: string) {
  const q = (s: string) => JSON.stringify(s)
  const lines: string[] = []
  if (kind === 'command') {
    lines.push(`command: ${q(target)}`)
    if (keyVar) lines.push(`env: {${keyVar}: ${q('${' + keyVar + '}')}}`, `requires: [${keyVar}]`)
  } else {
    lines.push(`url: ${q(target)}`)
    if (kind === 'oauth') lines.push('auth: oauth')
    if (kind === 'header' && keyVar) {
      lines.push(`headers: {Authorization: ${q('Bearer ${' + keyVar + '}')}}`, `requires: [${keyVar}]`)
    }
  }
  if (title) lines.push(`title: ${q(title)}`)
  return lines.join('\n') + '\n'
}
