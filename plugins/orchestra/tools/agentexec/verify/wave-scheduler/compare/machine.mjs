// Runs the machine arms of the wave scheduler comparison: the tests, replay,
// judge and overlap checks, once on the unchanged tree (the baseline) and once
// per seeded change in a disposable worktree. Also prepares blind cases for
// the review arms and removes them again. Node standard library only.
import {execFileSync, spawn} from 'node:child_process'
import {
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import {tmpdir} from 'node:os'
import {basename, dirname, join, resolve, sep} from 'node:path'
import {fileURLToPath} from 'node:url'

const HERE = dirname(fileURLToPath(import.meta.url))
const SEEDS = JSON.parse(readFileSync(join(HERE, 'seeds.json'), 'utf8'))
const ARM_ORDER = ['tests', 'replay', 'judge', 'overlap']
const RECORD_ARMS = ['replay', 'judge', 'overlap']
// The arms' go test arguments, after "go test -count=1".
const ARM_TEST = {
  tests: ['./internal/wave/...', '-skip', '^TestScheduler|^TestOverlapCovers'],
  replay: ['-timeout', '550s', './internal/wave/runner', '-run', '^TestSchedulerReplay$'],
  judge: ['-timeout', '550s', './internal/wave/runner', '-run', '^TestSchedulerJudge$'],
  overlap: ['-timeout', '550s', './internal/wave/runner', '-run', '^TestOverlapCoversEveryCommonPath$'],
}
// Paths relative to the repository root.
const WS_REL = 'plugins/orchestra/tools/agentexec/verify/wave-scheduler'
const AGENT_REL = 'plugins/orchestra/tools/agentexec'
const HIDDEN_REL = [`${WS_REL}/compare/seeds.json`, `${WS_REL}/README.md`]

// A usage error exits 2; any other error exits 1.
class UsageError extends Error {}

// Worktrees this process created and has not removed, with the scratch
// directory to delete along with each one (null for a kept case).
const liveTrees = new Map()
// Scratch directories not tied to a worktree, such as the record files.
const scratch = new Set()
// The long command now running; a signal kills its process group.
let child = null
let root = null

function parseArgs(argv) {
  const opts = {out: null, only: null, arm: null, prepare: false, clean: false}
  for (let i = 0; i < argv.length; i++) {
    const flag = argv[i]
    if (flag === '--prepare') {
      opts.prepare = true
    } else if (flag === '--clean') {
      opts.clean = true
    } else if (flag === '--out' || flag === '--only' || flag === '--arm') {
      const value = argv[++i]
      if (value === undefined || value.startsWith('--')) {
        throw new UsageError(`missing value for ${flag}`)
      }
      opts[flag.slice(2)] = value
    } else {
      throw new UsageError(`unknown option ${flag}`)
    }
  }
  if (opts.prepare && opts.clean) {
    throw new UsageError('--prepare and --clean cannot be used together')
  }
  if (opts.out === null) throw new UsageError('missing --out')
  if (opts.clean && (opts.arm !== null || opts.only !== null)) {
    throw new UsageError('unknown option for --clean')
  }
  if (opts.prepare && opts.arm !== null) {
    throw new UsageError('unknown option --arm for --prepare')
  }
  if (opts.arm !== null && !ARM_ORDER.includes(opts.arm)) {
    throw new UsageError(`unknown arm: ${opts.arm}`)
  }
  if (opts.only !== null) {
    const ids = opts.only.split(',')
    for (const id of ids) {
      if (!SEEDS.some(seed => seed.id === id)) throw new UsageError(`unknown seed: ${id}`)
    }
    opts.only = ids
  }
  return opts
}

// The real path of p, resolving symlinks in its deepest existing ancestor, so
// a directory that does not exist yet can still be compared with the repository.
function realPath(p) {
  const rest = []
  let cur = resolve(p)
  while (!existsSync(cur)) {
    rest.unshift(basename(cur))
    const parent = dirname(cur)
    if (parent === cur) break
    cur = parent
  }
  return join(realpathSync(cur), ...rest)
}

function isInside(real) {
  return real === root || real.startsWith(root + sep)
}

function git(args, cwd) {
  return execFileSync('git', args, {cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe']})
}

// Adds a detached worktree at path. It is registered before git runs, so a
// half-made one is still removed.
function addTree(path, parent) {
  liveTrees.set(path, parent)
  git(['worktree', 'add', '--detach', path, 'HEAD'], root)
}

// A disposable worktree of HEAD, in a scratch directory of its own.
function newScratchTree(label) {
  const parent = mkdtempSync(join(tmpdir(), 'wave-compare-'))
  const path = join(parent, label)
  addTree(path, parent)
  return path
}

// Removes a worktree and the scratch directory it sits in. A missing one is
// not an error.
function removeTree(path) {
  if (existsSync(path)) {
    try {
      git(['worktree', 'remove', '--force', path], root)
    } catch {
      rmSync(path, {recursive: true, force: true})
    }
  }
  const parent = liveTrees.get(path)
  if (parent) rmSync(parent, {recursive: true, force: true})
  liveTrees.delete(path)
}

function cleanupAll() {
  for (const path of [...liveTrees.keys()]) {
    try {
      removeTree(path)
    } catch {
      // Keep removing the rest; the first error is the one that matters.
    }
  }
  for (const dir of scratch) rmSync(dir, {recursive: true, force: true})
  scratch.clear()
}

// Replaces the one occurrence of seed.find with seed.replace. A function
// replacer keeps a "$" in the text from being read as a pattern.
function applySeed(tree, seed) {
  const file = join(tree, seed.file)
  const text = readFileSync(file, 'utf8')
  const n = text.split(seed.find).length - 1
  if (n !== 1) throw new Error(`seed ${seed.id}: find occurs ${n} times in ${seed.file}`)
  writeFileSync(file, text.replace(seed.find, () => seed.replace))
}

function isTracked(tree, rel) {
  try {
    git(['ls-files', '--error-unmatch', '--', rel], tree)
    return true
  } catch {
    return false
  }
}

// Hides the answer files from the reviewer's worktree: they stay in the index
// (so git status is quiet about them) but are gone from disk.
function hideAnswers(tree) {
  for (const rel of HIDDEN_REL) {
    if (!isTracked(tree, rel)) continue
    git(['update-index', '--skip-worktree', rel], tree)
    rmSync(join(tree, rel))
  }
}

// The lean/.lake build is untracked and slow to rebuild; a judge worktree
// starts with a copy of the main tree's.
function copyLean(tree) {
  const src = join(root, WS_REL, 'lean', '.lake')
  if (existsSync(src)) cpSync(src, join(tree, WS_REL, 'lean', '.lake'), {recursive: true})
}

// Runs a command in its own process group, without blocking the event loop,
// so a signal handler can run while it is alive.
function run(cmd, args, cwd, env) {
  return new Promise((resolveRun, reject) => {
    const started = process.hrtime.bigint()
    const proc = spawn(cmd, args, {cwd, env, detached: true, stdio: ['ignore', 'pipe', 'pipe']})
    child = proc
    let output = ''
    proc.stdout.setEncoding('utf8')
    proc.stderr.setEncoding('utf8')
    proc.stdout.on('data', chunk => {
      output += chunk
    })
    proc.stderr.on('data', chunk => {
      output += chunk
    })
    proc.on('error', err => {
      child = null
      reject(err)
    })
    proc.on('close', code => {
      child = null
      resolveRun({
        code: code ?? 128,
        output,
        ms: Number(process.hrtime.bigint() - started) / 1e6,
      })
    })
  })
}

// The environment of an arm's command. Only the record arms write records,
// and the variables are cleared otherwise so a shell setting cannot leak in.
function armEnv(recordFile) {
  const env = {...process.env}
  delete env.ORCHESTRA_VERIFY
  delete env.ORCHESTRA_VERIFY_VARIANT
  delete env.ORCHESTRA_VERIFY_OUT
  if (recordFile) {
    env.ORCHESTRA_VERIFY = 'impl'
    env.ORCHESTRA_VERIFY_VARIANT = 'implementation'
    env.ORCHESTRA_VERIFY_OUT = recordFile
  }
  return env
}

function parseRecords(text) {
  return text
    .split('\n')
    .filter(line => line.trim() !== '')
    .map(line => JSON.parse(line))
}

// Runs one arm's command in tree and returns its exit code, output, time and
// the records it wrote.
async function runArm(arm, tree) {
  const cwd = join(tree, AGENT_REL)
  const args = ['test', '-count=1', ...ARM_TEST[arm]]
  if (!RECORD_ARMS.includes(arm)) {
    return {...(await run('go', args, cwd, armEnv(null))), records: []}
  }
  const dir = mkdtempSync(join(tmpdir(), 'wave-compare-rec-'))
  scratch.add(dir)
  const file = join(dir, 'records.jsonl')
  try {
    const result = await run('go', args, cwd, armEnv(file))
    const records = existsSync(file) ? parseRecords(readFileSync(file, 'utf8')) : []
    return {...result, records}
  } finally {
    rmSync(dir, {recursive: true, force: true})
    scratch.delete(dir)
  }
}

function lastLine(output) {
  const lines = output.split(/\r?\n/).filter(line => line.trim() !== '')
  return lines.length ? lines[lines.length - 1].trim() : ''
}

function lastLines(output, n) {
  return output.trimEnd().split(/\r?\n/).slice(-n).join('\n')
}

// The baseline is green only when the arm ran and, for the record arms, wrote
// at least one record and refuted nothing. Otherwise a run that checked
// nothing would count as a green baseline.
function isGreen(arm, r) {
  if (r.code !== 0) return false
  if (arm === 'tests') return true
  return r.records.length > 0 && !r.records.some(rec => rec.outcome === 'refuted')
}

// The judged answer for a seed's run: found, and the note.
function judgeRun(arm, r) {
  if (arm === 'tests') {
    if (r.code === 0) return {found: false, note: ''}
    const names = []
    for (const match of r.output.matchAll(/--- FAIL: (\S+)/g)) {
      if (!names.includes(match[1])) names.push(match[1])
    }
    return {found: true, note: names.length ? names.join(', ') : lastLine(r.output)}
  }
  const refuted = r.records.find(rec => rec.outcome === 'refuted')
  if (refuted) return {found: true, note: counterexampleNote(arm, refuted.counterexample)}
  if (r.code !== 0) {
    return {found: null, note: `failed without a counterexample: ${lastLine(r.output)}`}
  }
  if (r.records.length === 0) return {found: null, note: 'no record written'}
  return {found: false, note: ''}
}

function counterexampleNote(arm, cx) {
  if (cx && typeof cx === 'object') {
    if (arm === 'replay' && 'run' in cx) return `run ${cx.run} step ${cx.step} (${cx.action})`
    if (arm === 'judge') {
      const verdict = cx.verdict ?? cx
      if ('rule' in verdict) return `rule ${verdict.rule} at event ${verdict.at}`
    }
    if (arm === 'overlap' && 'path' in cx) return `path ${cx.path}`
  }
  return 'refuted without a readable counterexample'
}

function resultLine(arm, defect, found, ms, note) {
  return {
    arm,
    defect,
    found,
    seconds: ms === null ? null : Number((ms / 1000).toFixed(1)),
    cost_usd: null,
    note,
  }
}

async function baseline(arm) {
  const tree = newScratchTree('baseline')
  try {
    if (arm === 'judge') copyLean(tree)
    const r = await runArm(arm, tree)
    if (!isGreen(arm, r)) {
      process.stderr.write(lastLines(r.output, 40) + '\n')
      throw new Error(`baseline of ${arm} is not green`)
    }
  } finally {
    removeTree(tree)
  }
}

async function runSeed(arm, seed) {
  const tree = newScratchTree(seed.id)
  try {
    applySeed(tree, seed)
    if (arm === 'judge') copyLean(tree)
    const vet = await run('go', ['vet', './internal/wave/...'], join(tree, AGENT_REL), armEnv(null))
    if (vet.code !== 0) return resultLine(arm, seed.id, null, null, 'does not compile')
    const r = await runArm(arm, tree)
    const {found, note} = judgeRun(arm, r)
    return resultLine(arm, seed.id, found, r.ms, note)
  } finally {
    removeTree(tree)
  }
}

// The lines of an arm's file, by seed id; the total line is not kept.
function readArm(file) {
  const kept = new Map()
  if (!existsSync(file)) return kept
  for (const line of readFileSync(file, 'utf8').split('\n')) {
    if (line.trim() === '') continue
    const obj = JSON.parse(line)
    if (obj.defect !== null) kept.set(obj.defect, obj)
  }
  return kept
}

// Writes DIR/<arm>.jsonl: this run's seed lines replace older ones, lines of
// seeds not run this time are kept, in seeds.json order, then the total line.
function writeArm(outDir, arm, ran) {
  const file = join(outDir, `${arm}.jsonl`)
  const kept = readArm(file)
  const lines = []
  for (const seed of SEEDS) {
    const line = ran.get(seed.id) ?? kept.get(seed.id)
    if (line) lines.push(line)
  }
  const total = lines.reduce((sum, line) => sum + (line.seconds ?? 0), 0)
  lines.push({arm, defect: null, found: null, seconds: Number(total.toFixed(1)), cost_usd: null, note: ''})
  const tmp = `${file}.${process.pid}.tmp`
  writeFileSync(tmp, lines.map(line => JSON.stringify(line)).join('\n') + '\n')
  renameSync(tmp, file)
}

async function measure(opts, outDir, selected) {
  const arms = opts.arm === null ? ARM_ORDER : [opts.arm]
  for (const arm of arms) {
    process.stderr.write(`${arm}: baseline\n`)
    await baseline(arm)
    const ran = new Map()
    for (const seed of selected) {
      const line = await runSeed(arm, seed)
      ran.set(seed.id, line)
      console.log(JSON.stringify(line))
      writeArm(outDir, arm, ran)
    }
  }
}

// Fisher-Yates shuffle, in place.
function shuffle(items) {
  for (let i = items.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1))
    const t = items[i]
    items[i] = items[j]
    items[j] = t
  }
  return items
}

// Removes the cases a previous --prepare left in outDir.
function cleanPrepared(outDir) {
  const file = join(outDir, 'cases.json')
  if (!existsSync(file)) return
  const cases = JSON.parse(readFileSync(file, 'utf8'))
  for (const name of Object.keys(cases)) removeTree(join(outDir, name))
  rmSync(file)
}

// Builds one worktree per seed in a shuffled order, named case-01, case-02, ...,
// so that the reviewer cannot read the seed's kind from the order or the name.
// The mapping goes to cases.json, which only --clean and the instructor read.
async function prepare(outDir, selected) {
  cleanPrepared(outDir)
  const order = shuffle(selected.slice())
  const cases = {}
  const listing = []
  order.forEach((seed, i) => {
    const name = `case-${String(i + 1).padStart(2, '0')}`
    const path = join(outDir, name)
    addTree(path, null)
    applySeed(path, seed)
    hideAnswers(path)
    cases[name] = seed.id
    listing.push({id: name, path})
  })
  const tmp = join(outDir, `cases.json.${process.pid}.tmp`)
  writeFileSync(tmp, JSON.stringify(cases, null, 2) + '\n')
  renameSync(tmp, join(outDir, 'cases.json'))
  liveTrees.clear()
  console.log(JSON.stringify(listing))
}

function onSignal(signal) {
  if (child) {
    try {
      process.kill(-child.pid, 'SIGKILL')
    } catch {
      // The group already ended.
    }
  }
  cleanupAll()
  process.exit(signal === 'SIGINT' ? 130 : 143)
}

async function main(argv) {
  const opts = parseArgs(argv)
  const selected = SEEDS.filter(seed => opts.only === null || opts.only.includes(seed.id))
  root = realpathSync(git(['rev-parse', '--show-toplevel'], HERE).trim())
  if (isInside(realPath(opts.out))) {
    throw new UsageError(`--out must be outside the repository: ${opts.out}`)
  }
  const outDir = resolve(opts.out)
  mkdirSync(outDir, {recursive: true})
  process.on('SIGINT', () => onSignal('SIGINT'))
  process.on('SIGTERM', () => onSignal('SIGTERM'))
  try {
    if (opts.clean) {
      cleanPrepared(outDir)
    } else if (opts.prepare) {
      await prepare(outDir, selected)
    } else {
      await measure(opts, outDir, selected)
    }
  } finally {
    cleanupAll()
  }
}

main(process.argv.slice(2)).then(
  () => {
    process.exitCode = 0
  },
  err => {
    process.stderr.write(err.message + '\n')
    process.exitCode = err instanceof UsageError ? 2 : 1
  },
)
