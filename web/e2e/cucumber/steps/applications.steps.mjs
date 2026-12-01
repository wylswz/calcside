import assert from 'node:assert/strict'
import { Given, Then, When } from '@cucumber/cucumber'
import { getRuntime } from '../support/runtime.mjs'

const api = (...args) => getRuntime().request(...args)

const mainCode = 'def main(input):\n    return {"greeting": "hello, " + input["name"]}\n'
const helperCode = 'def double(value):\n    return value * 2\n'

async function createApplication(world, sections) {
  const res = await api('POST', '/api/v1/applications', {
    body: { name: 'cucumber-app', sections, spec: {} },
  })
  assert.equal(res.status, 200, res.text)
  world.applicationId = res.json.application.id
  world.applicationVersion = res.json.application.version
  world.response = res
}

Given('a notebook application with a main entry', async function () {
  await createApplication(this, [{ id: 'main', code: mainCode }])
})

Given('a notebook application with a debug entry', async function () {
  await createApplication(this, [
    { id: 'main', code: mainCode },
    { id: 'helper', code: helperCode },
  ])
})

When('I test the draft with input {string}', async function (input) {
  this.response = await api('POST', `/api/v1/applications/${this.applicationId}/test`, {
    body: { version: this.applicationVersion, input: JSON.parse(input) },
  })
})

When('I run debug entry {string} with input {int}', async function (entry, input) {
  this.response = await api('POST', `/api/v1/applications/${this.applicationId}/test`, {
    body: { version: this.applicationVersion, entry, input },
  })
})

Then('the test succeeds', function () {
  assert.equal(this.response.status, 200, this.response.text)
  assert.ok(!this.response.json.result.error, this.response.text)
})

Then('the test output is {string}', function (expected) {
  assert.deepEqual(this.response.json.result.output, JSON.parse(expected), this.response.text)
})

Then('the test output is the number {int}', function (expected) {
  assert.equal(this.response.json.result.output, expected, this.response.text)
})

When('I invoke the application before publishing', async function () {
  this.response = await api('POST', `/api/v1/applications/${this.applicationId}/invoke`, { body: {} })
})

When('I list the application runs', async function () {
  this.response = await api('GET', `/api/v1/applications/${this.applicationId}/runs`)
})

Then('there are no recorded runs', function () {
  assert.equal(this.response.status, 200, this.response.text)
  assert.equal(this.response.json.runs.length, 0, this.response.text)
})
