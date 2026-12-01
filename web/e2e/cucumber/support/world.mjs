import { AfterAll, BeforeAll, setDefaultTimeout, setWorldConstructor } from '@cucumber/cucumber'
import { startRuntime, stopRuntime } from './runtime.mjs'

setDefaultTimeout(120_000)

class World {
  constructor() {
    this.instanceId = undefined
    this.applicationId = undefined
    this.response = undefined
    this.exec = undefined
    this.notebook = undefined
    this.run = undefined
  }
}

setWorldConstructor(World)

BeforeAll(async () => {
  await startRuntime()
})

AfterAll(async () => {
  await stopRuntime()
})
