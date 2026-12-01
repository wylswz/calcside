// Generate Cucumber features from the authoritative OpenSpec scenarios.
// Only scenarios tagged @acceptance are executable; every other scenario
// remains a behavioral requirement without a step-definition commitment.
import { mkdir, readdir, readFile, rm, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const repo = fileURLToPath(new URL('../../..', import.meta.url))
const specs = join(repo, 'openspec', 'specs')
const out = join(repo, 'web', '.cucumber', 'features')

const keyword = { GIVEN: 'Given', WHEN: 'When', THEN: 'Then', AND: 'And', BUT: 'But' }

function convert(lines) {
  const outLines = []
  let tagged = false
  let scenario = null
  const flush = () => {
    if (!scenario) return
    if (tagged) outLines.push(...scenario)
    scenario = null
    tagged = false
  }
  for (const line of lines) {
    if (line.trim() === '@acceptance') { tagged = true; continue }
    if (line.startsWith('#### Scenario:')) {
      flush()
      scenario = [`  Scenario: ${line.slice('#### Scenario:'.length).trim()}`]
      continue
    }
    if (line.startsWith('###') || line.startsWith('## ') || line.startsWith('# ')) { flush(); continue }
    if (!scenario) continue
    const m = line.match(/^- \*\*(GIVEN|WHEN|THEN|AND|BUT)\*\* (.+)$/)
    if (m) scenario.push(`    ${keyword[m[1]]} ${m[2]}`)
    else if (line.trim() === '') flush()
  }
  flush()
  return outLines
}

await rm(out, { recursive: true, force: true })
await mkdir(out, { recursive: true })
let count = 0
for (const entry of await readdir(specs, { withFileTypes: true })) {
  if (!entry.isDirectory()) continue
  const file = join(specs, entry.name, 'spec.md')
  let text
  try { text = await readFile(file, 'utf8') } catch { continue }
  const lines = text.split(/\r?\n/)
  const title = lines.find((l) => l.startsWith('# '))?.slice(2).replace(/ Specification$/, '') ?? entry.name
  const scenarios = convert(lines)
  if (scenarios.length === 0) continue
  const feature = [`@${entry.name} @api @acceptance`, `Feature: ${title}`, ...scenarios, ''].join('\n')
  await writeFile(join(out, `${entry.name}.feature`), feature)
  count += scenarios.filter((l) => l.startsWith('  Scenario:')).length
}
console.log(`generated ${count} acceptance scenarios from OpenSpec specs`)
