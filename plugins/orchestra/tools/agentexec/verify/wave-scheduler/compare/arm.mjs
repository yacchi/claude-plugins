// Records one review arm's answers for the wave-scheduler comparison.
// start and stop bracket a review run (time and cost); judge sets the
// instructor's verdict on each seeded case. Node standard library only.
import {execFileSync} from 'node:child_process'
import {existsSync, mkdirSync, readFileSync, renameSync, unlinkSync, writeFileSync} from 'node:fs'
import {dirname, join} from 'node:path'
import {fileURLToPath} from 'node:url'

const HERE = dirname(fileURLToPath(import.meta.url))
const ARMS = ['review-old', 'review-new']
const USAGE = `usage:
  node compare/arm.mjs start --arm A --out DIR --session ID
  node compare/arm.mjs stop  --arm A --out DIR --session ID --result FILE
  node compare/arm.mjs judge --out DIR --arm A --defect D01 --found true|false
`

// A usage error exits 2; any other error exits 1.
class UsageError extends Error {}

function parseFlags(argv, required) {
  const flags = {}
  for (let i = 0; i < argv.length; i += 2) {
    const key = argv[i]
    if (!key || !key.startsWith('--') || !required.includes(key.slice(2))) {
      throw new UsageError(`unknown argument ${key}`)
    }
    const value = argv[i + 1]
    if (value === undefined || value.startsWith('--')) {
      throw new UsageError(`missing value for ${key}`)
    }
    flags[key.slice(2)] = value
  }
  for (const name of required) {
    if (!(name in flags)) throw new UsageError(`missing --${name}`)
  }
  if (flags.arm !== undefined && !ARMS.includes(flags.arm)) {
    throw new UsageError('--arm must be review-old or review-new')
  }
  if (flags.found !== undefined && flags.found !== 'true' && flags.found !== 'false') {
    throw new UsageError('--found must be true or false')
  }
  return flags
}

// Writes through a temp file so a reader never sees half a file.
function writeAtomic(path, text) {
  const tmp = path + '.' + process.pid + '.tmp'
  writeFileSync(tmp, text)
  renameSync(tmp, path)
}

// The session's cost in dollars, or null with a message. Zero would pass off
// an unpriced session as a free one, so null is the only answer for it.
function readCost(session) {
  const notReported = () => {
    process.stderr.write(`cost of session ${session} is not reported\n`)
    return null
  }
  let cost
  try {
    const out = execFileSync('agent-exec', ['usage', '--session', session, '--json'], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    })
    cost = JSON.parse(out).cost
  } catch {
    return notReported()
  }
  if (!cost || !Array.isArray(cost.priced_sources) || !cost.priced_sources.includes('claude')) {
    return notReported()
  }
  return {
    usd: cost.estimated_micro_usd / 1e6,
    unpriced: Array.isArray(cost.unpriced_sources) ? cost.unpriced_sources : [],
  }
}

function startPath(out, arm) {
  return join(out, arm + '.start.json')
}

function resultPath(out, arm) {
  return join(out, arm + '.jsonl')
}

function cmdStart(argv) {
  const f = parseFlags(argv, ['arm', 'out', 'session'])
  const path = resultPath(f.out, f.arm)
  if (existsSync(path)) {
    throw new Error(`${path} exists: remove it to record this arm again`)
  }
  const cost = readCost(f.session)
  const startedMs = Date.now()
  mkdirSync(f.out, {recursive: true})
  writeAtomic(startPath(f.out, f.arm), JSON.stringify({
    arm: f.arm,
    session: f.session,
    started_ms: startedMs,
    cost_usd: cost ? cost.usd : null,
  }) + '\n')
  console.log(`started ${f.arm} in ${f.out}`)
}

function readResult(file) {
  const result = JSON.parse(readFileSync(file, 'utf8'))
  if (result.error) throw new Error(result.error)
  return result
}

function loadSeeds() {
  const file = join(HERE, 'seeds.json')
  if (!existsSync(file)) return new Map()
  const list = JSON.parse(readFileSync(file, 'utf8'))
  return new Map(list.map(seed => [seed.id, seed]))
}

function cmdStop(argv) {
  const f = parseFlags(argv, ['arm', 'out', 'session', 'result'])
  const path = resultPath(f.out, f.arm)
  if (existsSync(path)) {
    throw new Error(`${path} exists: remove it to record this arm again`)
  }
  // The clock is read before the cost, so the cost covers no more than the time.
  const endMs = Date.now()
  const end = readCost(f.session)
  const result = readResult(f.result)
  if (result.arm !== f.arm) {
    throw new Error(`result is for ${result.arm}, not ${f.arm}`)
  }
  if (!Array.isArray(result.cases)) {
    throw new Error(`${f.result} has no cases list`)
  }
  const casesFile = join(f.out, 'cases.json')
  if (!existsSync(casesFile)) {
    throw new Error(`${casesFile} is missing: run the comparison that writes it first`)
  }
  const defectOf = JSON.parse(readFileSync(casesFile, 'utf8'))
  for (const c of result.cases) {
    if (!(c.id in defectOf)) throw new Error(`case ${c.id} is not in ${casesFile}`)
  }

  let seconds = null
  let costUsd = null
  const startFile = startPath(f.out, f.arm)
  const start = existsSync(startFile) ? JSON.parse(readFileSync(startFile, 'utf8')) : null
  if (start && start.session === f.session) {
    seconds = Math.round((endMs - start.started_ms) / 100) / 10
    if (start.cost_usd != null && end) {
      costUsd = Number((end.usd - start.cost_usd).toFixed(4))
    }
  } else {
    process.stderr.write(`no start recorded for ${f.arm} and session ${f.session}: time and cost are not measured\n`)
  }

  const lines = result.cases.map(c => ({
    arm: f.arm,
    defect: defectOf[c.id],
    // A finding counts only once the instructor has judged its note.
    found: c.found === true ? null : false,
    seconds: null,
    cost_usd: null,
    note: c.note ?? '',
  }))
  lines.sort((a, b) => (a.defect < b.defect ? -1 : a.defect > b.defect ? 1 : 0))

  const unpriced = end ? end.unpriced : []
  lines.push({
    arm: f.arm,
    defect: null,
    found: null,
    seconds,
    cost_usd: costUsd,
    note: unpriced.length ? `cost is partial: unpriced ${unpriced.join(', ')}` : '',
  })

  mkdirSync(f.out, {recursive: true})
  writeAtomic(path, lines.map(l => JSON.stringify(l)).join('\n') + '\n')
  if (existsSync(startFile)) unlinkSync(startFile)

  const returned = new Set(result.cases.map(c => c.id))
  for (const [caseId, defect] of Object.entries(defectOf)) {
    if (!returned.has(caseId)) console.log(`${caseId} (${defect}): not reviewed`)
  }

  const seeds = loadSeeds()
  for (const line of lines) {
    if (line.defect === null || line.found !== null) continue
    const seed = seeds.get(line.defect)
    console.log(seed ? `${line.defect} (${seed.kind}): ${seed.summary}` : line.defect)
    console.log(`  note: ${line.note}`)
    if (seed && seed.kind === 'control') {
      console.log('  control: true means the reviewer rejected a harmless change')
    }
    console.log(`  node compare/arm.mjs judge --out ${f.out} --arm ${f.arm} --defect ${line.defect} --found true|false`)
  }
}

function cmdJudge(argv) {
  const f = parseFlags(argv, ['out', 'arm', 'defect', 'found'])
  const path = resultPath(f.out, f.arm)
  const rows = existsSync(path)
    ? readFileSync(path, 'utf8').split('\n').filter(l => l.trim() !== '').map(l => JSON.parse(l))
    : []
  const row = rows.find(r => r.defect === f.defect)
  if (!row) throw new Error(`no line for ${f.defect} in ${path}`)
  row.found = f.found === 'true'
  writeAtomic(path, rows.map(r => JSON.stringify(r)).join('\n') + '\n')
  console.log(`${f.defect} ${f.arm}: found ${row.found}`)
}

try {
  const [sub, ...rest] = process.argv.slice(2)
  if (sub === 'start') cmdStart(rest)
  else if (sub === 'stop') cmdStop(rest)
  else if (sub === 'judge') cmdJudge(rest)
  else throw new UsageError(sub ? `unknown subcommand ${sub}` : 'missing subcommand')
} catch (e) {
  if (e instanceof UsageError) {
    process.stderr.write(`${e.message}\n${USAGE}`)
    process.exit(2)
  }
  process.stderr.write(`${e.message}\n`)
  process.exit(1)
}
