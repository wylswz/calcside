import { test } from 'node:test'
import assert from 'node:assert/strict'
import { appDevMCPURL, appMCPURL, appRuntimeMCPURL, claudeCodeSnippet, cursorSnippet, devMCPURL, devinSnippet, headerSnippet, instanceMCPURL, mcpURL, opencodeSnippet, runtimeAppsMCPURL } from './mcpSnippets.ts'

test('mcpURL appends /mcp', () => {
  assert.equal(mcpURL('http://localhost:5173'), 'http://localhost:5173/mcp')
  assert.equal(mcpURL('https://x.example/'), 'https://x.example/mcp')
})

test('layered dev and runtime MCP URL helpers', () => {
  assert.equal(devMCPURL('http://localhost:5173'), 'http://localhost:5173/mcp/dev')
  assert.equal(runtimeAppsMCPURL('https://x.example/'), 'https://x.example/mcp/apps')
  assert.equal(appDevMCPURL('http://localhost:5173', 'app_abc'), 'http://localhost:5173/mcp/dev/applications/app_abc')
  assert.equal(appRuntimeMCPURL('https://x.example/', 'app_abc'), 'https://x.example/mcp/apps/app_abc')
})

test('appMCPURL pins the application endpoint', () => {
  assert.equal(appMCPURL('http://localhost:5173', 'app_abc'), 'http://localhost:5173/mcp/applications/app_abc')
  assert.equal(appMCPURL('https://x.example/', 'app_abc'), 'https://x.example/mcp/applications/app_abc')
})

test('instanceMCPURL pins the instance endpoint', () => {
  assert.equal(instanceMCPURL('http://localhost:5173', 'ins_abc'), 'http://localhost:5173/mcp/instances/ins_abc')
  assert.equal(instanceMCPURL('https://x.example/', 'ins_abc'), 'https://x.example/mcp/instances/ins_abc')
})

test('claude code snippet carries url and bearer header', () => {
  const s = claudeCodeSnippet('https://x.example/mcp', 'cs_abc')
  assert.equal(s, 'claude mcp add --transport http calcside https://x.example/mcp --header "Authorization: Bearer cs_abc"')
})

test('cursor snippet is valid JSON with the key', () => {
  const s = cursorSnippet('https://x.example/mcp', 'cs_abc')
  const o = JSON.parse(s)
  assert.equal(o.mcpServers.calcside.url, 'https://x.example/mcp')
  assert.equal(o.mcpServers.calcside.headers.Authorization, 'Bearer cs_abc')
})

test('devin snippet targets Streamable HTTP with the key', () => {
  const s = devinSnippet('https://x.example/mcp', 'cs_abc')
  const o = JSON.parse(s)
  assert.equal(o.mcpServers.calcside.url, 'https://x.example/mcp')
  assert.equal(o.mcpServers.calcside.transport, 'http')
  assert.equal(o.mcpServers.calcside.headers.Authorization, 'Bearer cs_abc')
})

test('opencode snippet is remote MCP JSON with oauth off and the bearer header', () => {
  const s = opencodeSnippet('https://x.example/mcp', 'cs_abc')
  const o = JSON.parse(s)
  assert.equal(o.mcp.servers.calcside.type, 'remote')
  assert.equal(o.mcp.servers.calcside.url, 'https://x.example/mcp')
  assert.equal(o.mcp.servers.calcside.oauth, false)
  assert.equal(o.mcp.servers.calcside.headers.Authorization, 'Bearer cs_abc')
})

test('generic header snippet', () => {
  assert.equal(headerSnippet('cs_k'), 'Authorization: Bearer cs_k')
})
