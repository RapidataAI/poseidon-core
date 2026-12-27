// A stdio MCP server with one tool, enough for a harness to list and call it.
import { createInterface } from 'node:readline'

const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\n')
const tool = { name: 'fixture_echo', description: 'Echo the text back', inputSchema: { type: 'object', properties: { text: { type: 'string' } } } }

createInterface({ input: process.stdin }).on('line', (line) => {
  const req = JSON.parse(line)
  if (req.id === undefined) return
  switch (req.method) {
    case 'initialize':
      return send({ id: req.id, result: { protocolVersion: req.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'fixture', version: '1' } } })
    case 'tools/list':
      return send({ id: req.id, result: { tools: [tool] } })
    case 'tools/call':
      return send({ id: req.id, result: { content: [{ type: 'text', text: String(req.params.arguments?.text ?? '') }] } })
    default:
      return send({ id: req.id, error: { code: -32601, message: 'method not found' } })
  }
})
