import assert from 'node:assert/strict'
import { Given, Then, When } from '@cucumber/cucumber'
import { getRuntime } from '../support/runtime.mjs'

const api = (...args) => getRuntime().request(...args)

Given('a shared workspace named {string}', async function (name) {
  const res = await api('POST', '/api/v1/workspaces', { body: { name } })
  assert.equal(res.status, 201, res.text)
  this.workspaceId = res.json.workspace.id
})

When('I invite {string} as {string}', async function (email, role) {
  this.response = await api('POST', `/api/v1/workspaces/${this.workspaceId}/invitations`, {
    body: { email, role },
  })
})

Then('the workspace has a pending invitation for {string}', async function (email) {
  const res = await api('GET', `/api/v1/workspaces/${this.workspaceId}/invitations`)
  assert.equal(res.status, 200, res.text)
  const list = res.json.invitations ?? []
  assert.ok(
    list.some((inv) => inv.email === email && inv.status === 'pending'),
    `invitations were ${JSON.stringify(list)}`,
  )
})
