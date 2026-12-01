import assert from 'node:assert/strict'
import { Then, When } from '@cucumber/cucumber'
import { getRuntime } from '../support/runtime.mjs'

const api = (...args) => getRuntime().request(...args)

When('I execute section {string} described {string} with code {string}', async function (name, description, code) {
  this.exec = await api('POST', `/api/v1/instances/${this.instanceId}/exec`, {
    body: { code, section: { name, description } },
  })
  this.response = this.exec
})

When('I change section {string} to code {string}', async function (name, code) {
  this.exec = await api('POST', `/api/v1/instances/${this.instanceId}/exec`, {
    body: { code, section: { name, description: 'changed' } },
  })
  this.response = this.exec
})

Then('the section state is {string}', function (state) {
  assert.equal(this.exec.json.section_state, state, this.exec.text)
})

When('I read the notebook', async function () {
  this.notebook = await api('GET', `/api/v1/instances/${this.instanceId}/notebook`)
  assert.equal(this.notebook.status, 200, this.notebook.text)
})

Then('the notebook has {int} section', function (count) {
  assert.equal(this.notebook.json.notebook.sections.length, count, this.notebook.text)
})

Then('section {string} has state {string}', function (name, state) {
  const section = this.notebook.json.notebook.sections.find((entry) => entry.name === name)
  assert.ok(section, `no section ${name} in ${this.notebook.text}`)
  assert.equal(section.state, state, this.notebook.text)
})

When('I run the {string} sections', async function (sections) {
  this.run = await api('POST', `/api/v1/instances/${this.instanceId}/notebook/run`, {
    body: { sections },
  })
  this.response = this.run
})

Then('the run report has {string} with status {string}', function (name, status) {
  assert.equal(this.run.status, 200, this.run.text)
  const result = this.run.json.report.results.find((entry) => entry.name === name)
  assert.ok(result, `no ${name} in ${this.run.text}`)
  assert.equal(result.status, status, this.run.text)
})
