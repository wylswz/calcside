import assert from 'node:assert/strict'
import { Then, When } from '@cucumber/cucumber'
import { getRuntime } from '../support/runtime.mjs'

const api = (...args) => getRuntime().request(...args)

const restrictedSpec = { ttl_seconds: 600, capabilities: {}, limits: {} }

When('I create a restricted key with no capabilities', async function () {
  this.response = await api('POST', '/api/v1/keys', {
    body: { name: 'cucumber-restricted', spec: restrictedSpec, max_instances: 2 },
  })
  this.keySecret = this.response.json?.secret
})

Then('the key secret is returned once', function () {
  assert.equal(this.response.status, 201, this.response.text)
  assert.ok(this.keySecret, this.response.text)
})

When('the restricted key creates an instance', async function () {
  this.response = await api('POST', '/api/v1/instances', {
    token: this.keySecret,
    body: { labels: { from: 'cucumber' } },
  })
  if (this.response.json?.instance) this.instanceId = this.response.json.instance.id
})

Then('the restricted key instance is created', function () {
  assert.equal(this.response.status, 201, this.response.text)
  assert.ok(this.instanceId, this.response.text)
})

When('the restricted key submits its own spec', async function () {
  this.response = await api('POST', '/api/v1/instances', {
    token: this.keySecret,
    body: { ttl_seconds: 600, capabilities: { net: {} } },
  })
})

When('I create a view-only key', async function () {
  this.response = await api('POST', '/api/v1/keys', { body: { name: 'cucumber-viewer', view_only: true } })
  assert.equal(this.response.status, 201, this.response.text)
  this.viewerSecret = this.response.json.secret
})

When('the view-only key executes {string}', async function (code) {
  this.response = await api('POST', `/api/v1/instances/${this.instanceId}/exec`, {
    token: this.viewerSecret,
    body: { code },
  })
})
