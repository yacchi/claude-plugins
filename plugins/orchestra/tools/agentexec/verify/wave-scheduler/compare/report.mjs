// The pilot's report: which seeded change each arm found, what each arm cost,
// and what each means of checking could and could not see. report() reads
// nothing but its arguments, so the tests can call it with small objects; the
// command line below does the reading.
import { readFileSync, readdirSync, realpathSync, statSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const ARMS = ['tests', 'replay', 'judge', 'overlap', 'review-old', 'review-new']

// These arms run the code. A latent seed is one no run can show, so their
// silence says nothing about it; a review can still find it, so review arms do not get that wording.
const RUN_ARMS = new Set(['replay', 'judge', 'overlap'])

const METHODS = {
  today: { arms: ['tests', 'review-old'], review: 'review-old' },
  new: { arms: ['tests', 'replay', 'judge', 'overlap', 'review-new'], review: 'review-new' },
}

const NOT_MEASURED = 'not measured'

const FIXED_LIMITS = [
  'One component: the wave scheduler.',
  'Twelve seeded changes, chosen by the planner who also wrote the first model and judge.',
  'One run per reviewer, so chance is not measured.',
  'Two latent seeds that no run can show.',
  'Packages without properties are not compared.',
]

const byId = (a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)

// An arm may have two lines for one seed; the last one wins. defect null is the arm's totals line.
function lastLine(results, arm, defect) {
  let hit
  for (const r of results) {
    if (r.arm === arm && (r.defect ?? null) === defect) hit = r
  }
  return hit
}

// true or false is an answer; null is no answer, whether the line is missing or says found: null.
function answer(line) {
  return line && typeof line.found === 'boolean' ? line.found : null
}

function armCell(seed, arm, found) {
  if (found === null) return NOT_MEASURED
  if (seed.kind === 'control') return found ? 'false alarm' : 'quiet'
  if (found) return 'found'
  if (seed.kind === 'latent' && RUN_ARMS.has(arm)) return 'no run shows it'
  return 'missed'
}

// A method finds a seed when any of its arms does; it misses it only when every arm answered false.
function unionState(results, seed, method) {
  const states = METHODS[method].arms.map(arm => answer(lastLine(results, arm, seed.id)))
  if (states.includes(true)) return true
  if (states.every(state => state === false)) return false
  return null
}

function unionCell(seed, state) {
  if (state === null) return NOT_MEASURED
  if (seed.kind === 'control') return state ? 'false alarm' : 'quiet'
  return state ? 'found' : 'missed'
}

// The count cell: "k of n", with the seeds nobody measured called out so a gap never reads as a miss.
function countCell(list, stateOf) {
  const n = list.length
  let m = 0
  let k = 0
  for (const item of list) {
    const state = stateOf(item)
    if (state === null) continue
    m++
    if (state) k++
  }
  if (m === 0) return NOT_MEASURED
  if (m < n) return `${k} of ${n} (${n - m} not measured)`
  return `${k} of ${n}`
}

function coverage(seeds, results, arm) {
  return seeds.filter(seed => lastLine(results, arm, seed.id)).length
}

// A partial arm says how far it reaches, so its totals are not read as the whole comparison.
function withCoverage(text, covered, n) {
  return covered < n ? `${text} (covers ${covered} of ${n} seeds)` : text
}

function armSeconds(seeds, results, arm) {
  const total = lastLine(results, arm, null)
  if (!total || typeof total.seconds !== 'number') return NOT_MEASURED
  return withCoverage(`${Math.round(total.seconds)} s`, coverage(seeds, results, arm), seeds.length)
}

function armCost(seeds, results, arm) {
  const total = lastLine(results, arm, null)
  if (!total || typeof total.cost_usd !== 'number') return NOT_MEASURED
  return withCoverage(`$${total.cost_usd.toFixed(2)}`, coverage(seeds, results, arm), seeds.length)
}

// A method's seconds need every one of its arms; its coverage is that of its least-covered arm.
function methodSeconds(seeds, results, method) {
  const { arms } = METHODS[method]
  const totals = arms.map(arm => lastLine(results, arm, null))
  if (totals.some(total => !total || typeof total.seconds !== 'number')) return NOT_MEASURED
  const sum = totals.reduce((acc, total) => acc + total.seconds, 0)
  const covered = Math.min(...arms.map(arm => coverage(seeds, results, arm)))
  return withCoverage(`${Math.round(sum)} s`, covered, seeds.length)
}

// Worker seconds per package. The events file has one dispatch-end per dispatch;
// its detail is a JSON string that carries the seconds. Repeated dispatches add up.
function dispatchSeconds(text) {
  const sums = new Map()
  for (const raw of text.split('\n')) {
    if (raw.trim() === '') continue
    const event = JSON.parse(raw)
    if (event.event !== 'dispatch-end') continue
    const detail = typeof event.detail === 'string' ? JSON.parse(event.detail) : event.detail
    if (typeof detail?.seconds !== 'number') continue
    sums.set(event.pkg, (sums.get(event.pkg) ?? 0) + detail.seconds)
  }
  return sums
}

function workerTime(entry, dispatched) {
  if (dispatched === null) return NOT_MEASURED
  let total = 0
  for (const pkg of entry.packages) {
    const seconds = dispatched.get(pkg)
    if (seconds === undefined) return NOT_MEASURED
    total += seconds
  }
  return `${Math.round(total)} s`
}

function linesWritten(entry, lines) {
  let total = 0
  for (const file of entry.files ?? []) {
    const count = lines[file]
    if (typeof count !== 'number') return NOT_MEASURED
    total += count
  }
  return String(total)
}

// The check time sums the seconds of every result of the means across all checks of plan.verify.json.
function checkTime(entry, verify) {
  if (!verify) return NOT_MEASURED
  let total = 0
  let found = false
  for (const check of Object.values(verify.checks ?? {})) {
    for (const result of check.results ?? []) {
      if (result.means !== entry.means) continue
      found = true
      if (typeof result.seconds !== 'number') return NOT_MEASURED
      total += result.seconds
    }
  }
  return found ? `${total.toFixed(1)} s` : NOT_MEASURED
}

function table(header, rows) {
  return [
    `| ${header.join(' | ')} |`,
    `| ${header.map(() => '---').join(' | ')} |`,
    ...rows.map(row => `| ${row.join(' | ')} |`),
  ].join('\n')
}

export function report({ seeds, means, results, verify = null, events = null, lines = {} }) {
  const sorted = seeds.slice().sort(byId)
  const seedsOfKinds = kinds => sorted.filter(seed => kinds.includes(seed.kind))

  // The four counts of an arm row: defect, latent, outside, false alarms.
  const kindCells = stateOf => [
    countCell(seedsOfKinds(['defect']), stateOf),
    countCell(seedsOfKinds(['latent']), stateOf),
    countCell(seedsOfKinds(['outside']), stateOf),
    countCell(seedsOfKinds(['control']), stateOf),
  ]

  const seedRows = sorted.map(seed => [
    seed.id,
    seed.kind,
    seed.rule ?? '-',
    ...ARMS.map(arm => armCell(seed, arm, answer(lastLine(results, arm, seed.id)))),
    unionCell(seed, unionState(results, seed, 'today')),
    unionCell(seed, unionState(results, seed, 'new')),
    seed.summary,
  ])

  const open = []
  for (const arm of ARMS) {
    for (const seed of sorted) {
      const line = lastLine(results, arm, seed.id)
      if (line && answer(line) === null) {
        open.push(`- ${arm} ${seed.id}: ${line.note || 'waits for arm.mjs judge'}`)
      }
    }
  }

  const armRows = ARMS.map(arm => [
    arm,
    ...kindCells(seed => answer(lastLine(results, arm, seed.id))),
    armSeconds(sorted, results, arm),
    armCost(sorted, results, arm),
  ])
  for (const method of Object.keys(METHODS)) {
    armRows.push([
      method,
      ...kindCells(seed => unionState(results, seed, method)),
      methodSeconds(sorted, results, method),
      armCost(sorted, results, METHODS[method].review),
    ])
  }

  const dispatched = events === null ? null : dispatchSeconds(events)
  const meansRows = means.map(entry => [
    entry.means,
    workerTime(entry, dispatched),
    linesWritten(entry, lines),
    checkTime(entry, verify),
    entry.arm ?? 'none',
    entry.arm == null
      ? NOT_MEASURED
      : countCell(seedsOfKinds(['defect', 'outside']), seed => answer(lastLine(results, entry.arm, seed.id))),
    entry.cannot_see,
  ])

  const blocks = [
    '# Pilot report: wave scheduler',
    '## Which seed each arm found',
    table(
      ['seed', 'kind', 'rule', ...ARMS, 'today', 'new', 'change'],
      seedRows,
    ),
  ]
  if (open.length > 0) blocks.push(`Open results:\n\n${open.join('\n')}`)
  blocks.push(
    '## Per arm',
    table(['arm', 'defect', 'latent', 'outside', 'false alarms', 'seconds', 'model cost'], armRows),
    'Machine arms run no model; their cost is not measured.',
    '## Per means',
    table(
      ['means', 'worker time', 'lines written', 'check time', 'arm', 'seeds found', 'cannot see'],
      meansRows,
    ),
    'Seeds found counts the kinds defect and outside. The spec work done while planning is in no wave event.',
    '## What this does not show',
    FIXED_LIMITS.map(text => `- ${text}`).join('\n'),
  )
  return `${blocks.join('\n\n')}\n`
}

function isMain() {
  if (!process.argv[1]) return false
  try {
    return import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href
  } catch {
    return false
  }
}

function fail(message) {
  process.stderr.write(`${message}\n`)
  process.exit(1)
}

function usage(message) {
  process.stderr.write(`${message}\nusage: node compare/report.mjs --out DIR [--wave STATE.json]\n`)
  process.exit(2)
}

function parseArgs(argv) {
  const opts = {}
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]
    if (arg !== '--out' && arg !== '--wave') usage(`unknown argument: ${arg}`)
    const value = argv[++i]
    if (value === undefined) usage(`${arg} needs a value`)
    opts[arg.slice(2)] = value
  }
  if (opts.out === undefined) usage('--out is required')
  return opts
}

// Null when the file is absent; any other read error is a real failure.
function readText(file) {
  try {
    return readFileSync(file, 'utf8')
  } catch (error) {
    if (error.code === 'ENOENT') return null
    throw error
  }
}

function readJSONFile(file, what) {
  const text = readText(file)
  if (text === null) fail(`${what} is missing: ${file}`)
  return JSON.parse(text)
}

// Lines are the newlines, plus one for a last line without a newline.
function countLines(file) {
  const text = readText(file)
  if (text === null) return null
  if (text === '') return 0
  const newlines = text.split('\n').length - 1
  return text.endsWith('\n') ? newlines : newlines + 1
}

function isDirectory(dir) {
  try {
    return statSync(dir).isDirectory()
  } catch {
    return false
  }
}

function readResults(dir) {
  const results = []
  for (const name of readdirSync(dir).filter(file => file.endsWith('.jsonl')).sort()) {
    const text = readFileSync(path.join(dir, name), 'utf8')
    text.split('\n').forEach((raw, index) => {
      if (raw.trim() === '') return
      try {
        results.push(JSON.parse(raw))
      } catch {
        fail(`${name}:${index + 1}: not a JSON line`)
      }
    })
  }
  return results
}

function main(argv) {
  const opts = parseArgs(argv)
  const here = path.dirname(fileURLToPath(import.meta.url))
  const ws = path.resolve(here, '..')
  const outDir = path.resolve(opts.out)
  if (!isDirectory(outDir)) fail(`not a directory: ${opts.out}`)

  const seeds = readJSONFile(path.join(here, 'seeds.json'), 'seeds.json')
  const means = readJSONFile(path.join(here, 'means.json'), 'means.json')
  const results = readResults(outDir)
  const verifyText = readText(path.join(ws, 'plan.verify.json'))
  const verify = verifyText === null ? null : JSON.parse(verifyText)

  // The events file sits beside the state file, with .events.jsonl in place of .json (internal/wave/state/store.go).
  let events = null
  if (opts.wave !== undefined) {
    const state = path.resolve(opts.wave)
    const base = path.basename(state)
    const stem = base.endsWith('.json') ? base.slice(0, -'.json'.length) : base
    const eventsFile = path.join(path.dirname(state), `${stem}.events.jsonl`)
    events = readText(eventsFile)
    if (events === null) fail(`events file is missing: ${eventsFile}`)
  }

  const lines = {}
  for (const entry of means) {
    for (const file of entry.files ?? []) lines[file] = countLines(path.resolve(ws, file))
  }

  process.stdout.write(report({ seeds, means, results, verify, events, lines }))
}

if (isMain()) {
  try {
    main(process.argv.slice(2))
  } catch (error) {
    fail(error.message)
  }
}
