import { describe, expect, it } from 'vitest'
import { serverYaml } from './mcpServerYaml'

describe('serverYaml', () => {
  it.each([
    ['oauth', 'https://mcp.example.com/mcp', 'Acme MCP', '', 'url: "https://mcp.example.com/mcp"\nauth: oauth\ntitle: "Acme MCP"\n'],
    ['header', 'https://mcp.acme.dev', '', 'ACME_API_KEY', 'url: "https://mcp.acme.dev"\nheaders: {Authorization: "Bearer ${ACME_API_KEY}"}\nrequires: [ACME_API_KEY]\n'],
    ['command', 'npx -y @acme/mcp@1.4.0', '', 'ACME_API_KEY', 'command: "npx -y @acme/mcp@1.4.0"\nenv: {ACME_API_KEY: "${ACME_API_KEY}"}\nrequires: [ACME_API_KEY]\n'],
  ] as const)('writes a %s server, referencing a key and never its value', (kind, target, title, key, want) => {
    expect(serverYaml(kind, target, title, key)).toBe(want)
  })
})
