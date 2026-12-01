import assert from 'node:assert/strict'
import { Given, Then, When } from '@cucumber/cucumber'
import { getRuntime } from '../support/runtime.mjs'

const api = (...args) => getRuntime().request(...args)

Given('a running instance with files access', async function () {
  const res = await api('POST', '/api/v1/instances', {
    body: { ttl_seconds: 600, capabilities: { fs: {} }, limits: {} },
  })
  assert.equal(res.status, 201, res.text)
  this.instanceId = res.json.instance.id
})

When('I upload {string} with content {string}', async function (path, content) {
  this.response = await api(
    'PUT',
    `/api/v1/instances/${this.instanceId}/files?path=${encodeURIComponent(path)}`,
    { body: Buffer.from(content), headers: { 'Content-Type': 'application/octet-stream' } },
  )
})

When('I overwrite {string} with content {string}', async function (path, content) {
  this.response = await api(
    'PUT',
    `/api/v1/instances/${this.instanceId}/files?path=${encodeURIComponent(path)}&overwrite=true`,
    { body: Buffer.from(content), headers: { 'Content-Type': 'application/octet-stream' } },
  )
})

Then('the upload succeeds', function () {
  assert.equal(this.response.status, 200, this.response.text)
  assert.ok(this.response.json.path.endsWith('/data.txt'), this.response.text)
})

Then('the upload replaced the file', function () {
  assert.equal(this.response.status, 200, this.response.text)
  assert.equal(this.response.json.replaced, true, this.response.text)
})

When('I list {string}', async function (path) {
  this.response = await api('GET', `/api/v1/instances/${this.instanceId}/files?path=${encodeURIComponent(path)}`)
})

Then('the listing contains {string}', function (name) {
  assert.equal(this.response.status, 200, this.response.text)
  assert.ok(
    this.response.json.entries.some((entry) => entry.name === name),
    this.response.text,
  )
})

When('I read file {string}', async function (path) {
  this.response = await api('GET', `/api/v1/instances/${this.instanceId}/files?path=${encodeURIComponent(path)}`)
})

Then('the file content is {string}', function (content) {
  assert.equal(this.response.status, 200, this.response.text)
  assert.equal(this.response.json.content, content, this.response.text)
})
