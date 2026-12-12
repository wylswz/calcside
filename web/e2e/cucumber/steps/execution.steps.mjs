import assert from 'node:assert/strict'
import { Given, Then, When } from '@cucumber/cucumber'
import { getRuntime } from '../support/runtime.mjs'

const api = (...args) => getRuntime().request(...args)

Given('a running instance with no capabilities', async function () {
  const res = await api('POST', '/api/v1/instances', {
    body: { ttl_seconds: 600, capabilities: {}, limits: {} },
  })
  assert.equal(res.status, 201, res.text)
  this.instanceId = res.json.instance.id
})

When('I execute {string}', async function (code) {
  this.exec = await api('POST', `/api/v1/instances/${this.instanceId}/exec`, { body: { code } })
  this.response = this.exec
})

Then('the exec succeeds', function () {
  assert.equal(this.exec.status, 200, this.exec.text)
  assert.equal(this.exec.json.error, null)
})

Then('the output contains {string}', function (expected) {
  assert.ok(this.exec.json.output.includes(expected), `output was ${JSON.stringify(this.exec.json.output)}`)
})

Then('the exec response status is {int}', function (status) {
  assert.equal(this.exec.status, status, this.exec.text)
})

Then('the exec error type is {string}', function (type) {
  assert.equal(this.exec.json.error?.type, type, this.exec.text)
})

When('I delete the instance', async function () {
  const res = await api('DELETE', `/api/v1/instances/${this.instanceId}`)
  assert.equal(res.status, 200, res.text)
})

Then('the response status is {int}', function (status) {
  assert.equal(this.response.status, status, this.response.text)
})

Then('the error code is {string}', function (code) {
  assert.equal(this.response.json?.error?.code, code, this.response.text)
})

Given('a running instance with network access to {string}', async function (host) {
  const res = await api('POST', '/api/v1/instances', {
    body: { ttl_seconds: 600, capabilities: { net: { allow_hosts: [host] } }, limits: {} },
  })
  assert.equal(res.status, 201, res.text)
  this.instanceId = res.json.instance.id
  this.instance = res.json.instance
})

Then('the instance policies include {string}', function (policy) {
  assert.ok(
    Array.isArray(this.instance?.spec?.policies) && this.instance.spec.policies.includes(policy),
    `policies were ${JSON.stringify(this.instance?.spec?.policies)}`,
  )
})

When('I request GET {string}', async function (path) {
  this.response = await api('GET', path)
})
