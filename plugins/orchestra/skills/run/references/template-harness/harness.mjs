// Regression guard for the plugin's pipeline workflow (workflows/pipeline.js):
// runs it with stubbed Workflow globals and checks the args refusal, the meta
// literal, the size gate (removed keys and the non-waivable fields), the
// machine gate (quoting, red and green paths, retries, the give-up rules), the
// review after a green gate, the suspicions, the correction packet, the delegate branch for
// Claude and agent-dispatch winners, and the run-end relay. No dependencies.
//
//   node plugins/orchestra/skills/run/references/template-harness/harness.mjs
import { execFileSync } from 'node:child_process'
import { chmodSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const source = readFileSync(join(here, '..', '..', '..', '..', 'workflows', 'pipeline.js'), 'utf8')
const body = source.replace(/^export const meta/m, 'const meta')
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor
const script = new AsyncFunction('agent', 'pipeline', 'parallel', 'log', 'args', body)

// Gate replies, as the last stdout line of `agent-exec gate` would carry them.
const green = () => ({ status: 'pass', findings: [], seconds: 1, reason: '' })
const red = family => ({
  status: 'fail', seconds: 1, reason: '',
  findings: [{ id: 'f-' + family, family, case: 'c', expected: 'e', actual: 'a', cites: 'Reference A' }],
})
const gateError = reason => ({ status: 'error', findings: [], seconds: 0.1, reason })
const running = () => ({ status: 'running', findings: [], seconds: 150, reason: '' })

// One stubbed run. `gates` are gate replies in order (past the end: green);
// `reviews` are review verdicts in order (past the end: a pass); `answers` are
// the workers' replies in order (past the end: `done`). `calls` records every
// agent() call with its label, prompt and options.
async function run(tasks, { gates = [], reviews = [], answers = [], dispatchWait, ...rest } = {}) {
  let gateHop = 0
  let reviewHop = 0
  let answerHop = 0
  const calls = []
  const logs = []
  const agent = async (prompt, opts) => {
    const label = opts.label || ''
    calls.push({ label, prompt, opts })
    let out
    if (opts.agentType === 'orchestra:orchestra-relay') {
      if (prompt.includes('agent-exec gate ')) {
        out = JSON.stringify(gateHop < gates.length ? gates[gateHop] : green())
        gateHop++
      } else if (prompt.includes('write-file')) {
        out = JSON.stringify({ status: 'ok' })
      } else {
        out = prompt.includes('dispatch wait')
          ? JSON.stringify(dispatchWait || { status: 'ok', answer: answerHop < answers.length ? answers[answerHop++] : 'done', isolation: { isolate: true, path: '/wt/' + label } })
          : JSON.stringify({ status: 'detached' })
      }
    } else if (opts.agentType === 'orchestra:orchestra-review') {
      out = reviewHop < reviews.length ? reviews[reviewHop] : { pass: true, summary: 'ok' }
      reviewHop++
    } else {
      out = 'swept'
    }
    return out
  }
  const pipeline = async (items, fn) => Promise.all(items.map(fn))
  const parallel = async fns => Promise.all(fns.map(f => f()))
  // `args` given explicitly (even undefined) overrides the default run input.
  const args = 'args' in rest ? rest.args : { runId: 'run-1', tasks }
  const out = await script(agent, pipeline, parallel, m => logs.push(m), args)
  // A completed run returns {results, runEnd}; a failed size gate returns its own object.
  const result = out && Array.isArray(out.results) ? out.results : out
  return { result, calls, logs }
}

// The labels of the steps a run took, in order. A dispatch shows as its work
// label (its start hop is labelled `<work>-dispatch-start`, its waits are dropped);
// the run-end cleanup is not a step of the task.
const steps = calls => calls
  .map(c => c.label.replace(/-dispatch-start$/, ''))
  .filter(l => !/-dispatch-wait$/.test(l) && l !== 'cleanup')

const base = id => ({
  id, cls: 'light', dispatchToken: 'tok-' + id, workerPromptFile: '/c/' + id + '.md',
  workerPrompt: 'contract', reviewBrief: 'intent: A; budget: 2 s; policies: none',
  verification: 'node test.js', correctionPromptFile: '/c/' + id + '-fix.md',
  files_owned: ['src/a.js', 'test/'], est_seconds: 200,
})

let passed = 0
let failed = 0
async function check(name, fn) {
  try {
    await fn()
    passed++
    console.log('PASS ' + name)
  } catch (e) {
    failed++
    console.log('FAIL ' + name + ': ' + e.message)
  }
}
function assert(cond, msg) { if (!cond) throw new Error(msg) }

await check('(a) oversized task fails the size gate with zero agent() calls', async () => {
  const big = { ...base('big'), est_seconds: 900 }
  const wide = { ...base('wide'), files_owned: ['a', 'b', 'c', 'd'] }
  const bare = { ...base('bare'), files_owned: [], est_seconds: undefined }
  const { result, calls } = await run([base('ok'), big, wide, bare])
  assert(calls.length === 0, 'agent() called ' + calls.length + ' times')
  assert(result.sizeGate === 'failed', 'sizeGate=' + result.sizeGate)
  const ids = result.violations.map(v => v.id).join(',')
  assert(ids === 'big,wide,bare', 'violations ' + ids)
  assert(result.violations.find(v => v.id === 'bare').problems.length === 2, 'bare should have 2 problems')
  assert(result.violations.every(v => /split by file ownership/.test(v.hint) && /allowLarge/.test(v.hint)), 'hint')
})

await check('(b) allowLarge passes the gate and is echoed in the result', async () => {
  const big = { ...base('big'), est_seconds: 900, allowLarge: 'one generated file' }
  const { result, logs } = await run([big])
  assert(Array.isArray(result) && result[0].pass === true, 'task did not run to a pass')
  assert(result[0].allowLarge === 'one generated file', 'allowLarge not echoed')
  assert(logs.some(l => l.includes('allowLarge') && l.includes('one generated file')), 'allowLarge not logged')
})

await check('(c) removed keys and missing verification/reviewBrief are refused, allowLarge does not waive them', async () => {
  const tasks = [
    { ...base('v'), verification: undefined },
    { ...base('r'), reviewBrief: '' },
    { ...base('p'), verifierPrompt: 'x', allowLarge: 'a reason' },
    { ...base('q'), probeDir: '/probes/q' },
    { ...base('n'), noProbes: 'docs only' },
    { ...base('f'), frozen: 'src/' },
  ]
  const { result, calls } = await run(tasks)
  assert(calls.length === 0, 'agent() called ' + calls.length + ' times')
  assert(result.sizeGate === 'failed', 'sizeGate=' + result.sizeGate)
  const ids = result.violations.map(v => v.id).join(',')
  assert(ids === 'v,r,p,q,n,f', 'violations ' + ids)
  const problemsOf = id => result.violations.find(v => v.id === id).problems.join(' | ')
  assert(problemsOf('v').includes('verification missing (the exact command the gate runs)'), 'verification: ' + problemsOf('v'))
  assert(problemsOf('r').includes('reviewBrief missing (intent, threat assumptions, budget, policies)'), 'reviewBrief')
  assert(problemsOf('p').includes('verifierPrompt was removed: put intent, threat assumptions, budget and policies in reviewBrief, and mistakes to detect in the contract\'s tests'), 'verifierPrompt')
  assert(problemsOf('q').includes('probeDir was removed: nothing authors probes any more; the gate runs the task\'s verification command'), 'probeDir')
  assert(problemsOf('n').includes('noProbes was removed: nothing authors probes any more; the gate runs the task\'s verification command'), 'noProbes')
  assert(problemsOf('f').includes('frozen must be an array of paths'), 'frozen')
})

await check('(d) verification, owned paths and frozen reach agent-exec gate as one argument each', async () => {
  const verification = "node test.js 'a b' && echo `date`"
  const t = { ...base('t1'), verification, files_owned: ['src/a file.js', 'test/'], frozen: ['src/x file/', 'src/y/'] }
  const { calls } = await run([t])
  const gate = calls.find(c => c.label === 't1-gate-1').prompt
  const cmd = gate.split('--- BEGIN COMMAND ---\n')[1].split('\n--- END COMMAND ---')[0]
  // Run the command with a fake agent-exec on PATH that prints each argument on its own line.
  const fakeDir = mkdtempSync(join(tmpdir(), 'pipeline-harness-'))
  writeFileSync(join(fakeDir, 'agent-exec'), '#!/bin/sh\nfor a in "$@"; do printf \'%s\\n\' "$a"; done\n')
  chmodSync(join(fakeDir, 'agent-exec'), 0o755)
  const argv = execFileSync('/bin/sh', ['-c', cmd], {
    encoding: 'utf8', env: { ...process.env, PATH: fakeDir + ':' + process.env.PATH },
  }).split('\n')
  const valueOf = flag => argv[argv.indexOf(flag) + 1]
  assert(valueOf('--task') === 't1', 'task: ' + valueOf('--task'))
  assert(valueOf('--owned') === 'src/a file.js,test/', 'owned: ' + valueOf('--owned'))
  assert(valueOf('--frozen') === 'src/x file/,src/y/', 'frozen: ' + valueOf('--frozen'))
  assert(valueOf('--run') === verification, 'run: ' + valueOf('--run'))
  assert(valueOf('--max-wait') === '150', 'max-wait')
})

await check('(e) a red gate reaches no review, uses up a review only when it is not the first green', async () => {
  const t = base('t1')
  const reviews = [{ pass: false, summary: 'no', feedback: [{ id: 'x', family: 'intent', case: 'c', expected: 'e', actual: 'a', cites: 'Ref' }] }]
  const { result, calls } = await run([t], { gates: [red('checks')], reviews })
  assert(JSON.stringify(steps(calls)) === JSON.stringify([
    't1-work-1', 't1-gate-1', 't1-correction-write-1', 't1-work-2', 't1-gate-2', 't1-verify-2',
    't1-correction-write-2', 't1-work-3', 't1-gate-3', 't1-verify-3',
  ]), 'steps ' + JSON.stringify(steps(calls)))
  assert(result[0].pass === true && result[0].rounds === 3 && result[0].reds === 1, 'result ' + JSON.stringify(result[0]))
  const v3 = calls.find(c => c.label === 't1-verify-3').prompt
  assert(v3.includes('RE-GATE MODE') && v3.includes('BUDGET: at most 6 shell invocations'), 'second review is not a re-review')
  const v2 = calls.find(c => c.label === 't1-verify-2').prompt
  assert(v2.includes(t.reviewBrief) && !v2.includes('RE-GATE MODE'), 'first review')
})

await check('(f) every agent() call in the script states model and effort', async () => {
  // Comments are stripped first so prose mentions of `agent()` do not count as calls.
  const code = body.replace(/^\s*\/\/.*$/gm, '').replace(/\s\/\/.*$/gm, '')
  const found = []
  const re = /\bagent\(/g
  let m
  while ((m = re.exec(code))) {
    let depth = 0
    let quote = null
    let i = m.index + m[0].length - 1
    for (; i < code.length; i++) {
      const ch = code[i]
      if (quote) {
        if (ch === '\\') i++
        else if (ch === quote) quote = null
      } else if (ch === '\'' || ch === '"' || ch === '`') quote = ch
      else if (ch === '(') depth++
      else if (ch === ')' && --depth === 0) break
    }
    found.push(code.slice(m.index, i + 1))
  }
  assert(found.length >= 5, 'expected the script to have agent() calls, found ' + found.length)
  for (const c of found) {
    assert(/\bmodel\s*:/.test(c) && /\beffort\s*:/.test(c), 'agent() call lacks model or effort: ' + c.slice(0, 120))
  }
})

await check('(g) run-end relay ends the run with agent-exec run-end for args.runId', async () => {
  const { calls } = await run([base('t1')])
  const cleanup = calls.find(c => c.label === 'cleanup')
  assert(cleanup && cleanup.prompt.includes('agent-exec run-end --run run-1'), 'cleanup relay lacks agent-exec run-end for runId')
})

await check('(h) missing args, runId or tasks refuses with zero agent() calls', async () => {
  const cases = [
    ['args undefined', undefined, 'args missing'],
    ['args null', null, 'args missing'],
    ['runId missing', { tasks: [base('t1')] }, 'args.runId missing'],
    ['tasks not an array', { runId: 'run-1', tasks: {} }, 'args.tasks is not an array'],
    ['tasks missing', { runId: 'run-1' }, 'args.tasks is not an array'],
  ]
  for (const [name, args, want] of cases) {
    const { result, calls } = await run([], { args })
    assert(calls.length === 0, name + ': agent() called ' + calls.length + ' times')
    assert(result && typeof result.error === 'string' && result.error.includes(want), name + ': ' + JSON.stringify(result))
  }
})

await check('(i) meta is a pure literal named pipeline', async () => {
  const start = source.indexOf('export const meta = ')
  assert(start >= 0, 'no export const meta')
  let depth = 0
  let end = -1
  for (let i = source.indexOf('{', start); i < source.length; i++) {
    if (source[i] === '{') depth++
    else if (source[i] === '}' && --depth === 0) { end = i + 1; break }
  }
  const literal = source.slice(source.indexOf('{', start), end)
  assert(!literal.includes('${'), 'meta interpolates')
  // A free identifier or call in the literal throws here, so this is the purity check.
  const meta = new Function('return (' + literal + ')')()
  assert(meta.name === 'pipeline', 'meta.name=' + meta.name)
  assert(Array.isArray(meta.phases) && meta.phases.length > 0, 'phases')
})

await check('(j) a Claude winner gets agentType, model and effort and no flag text', async () => {
  const dispatchWait = {
    status: 'delegate', executor: 'claude', dispatch: 'claude', agent_type: 'orchestra:orchestra-light',
    model: 'haiku', effort: 'low', isolation: { isolate: true, path: '/wt/t1' },
  }
  const { calls } = await run([base('t1')], { dispatchWait })
  const work = calls.find(c => c.label === 't1-work-1')
  assert(work, 'no delegated worker call')
  assert(work.opts.agentType === 'orchestra:orchestra-light' && work.opts.model === 'haiku' && work.opts.effort === 'low', 'options ' + JSON.stringify(work.opts))
  assert(!/--model|--effort/.test(work.prompt), 'flag text on a Claude winner')
})

await check('(k) an agent-dispatch winner gets its flag text plus agentType, model and effort', async () => {
  const dispatchWait = {
    status: 'delegate', executor: 'pi-worker', dispatch: 'agent', agent_type: 'pi:worker',
    model: 'gpt-x', effort: 'high', isolation: { isolate: true, path: '/wt/t1' },
  }
  const { calls } = await run([base('t1')], { dispatchWait })
  const work = calls.find(c => c.label === 't1-work-1')
  assert(work, 'no delegated worker call')
  assert(work.opts.agentType === 'pi:worker' && work.opts.model === 'gpt-x' && work.opts.effort === 'high', 'options ' + JSON.stringify(work.opts))
  assert(work.prompt.includes('--model gpt-x --effort high'), 'flag text missing on agent-dispatch winner')
})

await check('(l) the third red gate returns needsInstructor with reds 3 and no review', async () => {
  const { result, calls } = await run([base('t1')], { gates: [red('checks'), red('policy'), red('checks')] })
  assert(!calls.some(c => c.label.startsWith('t1-verify')), 'a review ran after a red gate')
  assert(result[0].needsInstructor === true && result[0].reds === 3, 'result ' + JSON.stringify(result[0]))
  assert(result[0].summary === '3 red gates - instructor re-analysis required', 'summary ' + result[0].summary)
  assert(Array.isArray(result[0].feedback) && result[0].feedback.length === 1, 'feedback')
})

await check('(m) the same family red at two gates running dispatches the next round at --class standard', async () => {
  const t = { ...base('t1'), correctionTokenFull: 'tok-full-t1' }
  const { calls } = await run([t], { gates: [red('checks'), red('checks')] })
  const starts = calls.filter(c => c.prompt.includes('--token tok-full-t1'))
  assert(starts.some(c => c.prompt.includes('--token tok-full-t1 --class standard')), 'no standard-class dispatch on the escalated round')
  assert(!calls.some(c => c.label === 't1-work-2' && c.prompt.includes('--class standard')), 'round 2 escalated too early')
})

await check('(n) a running gate is repeated until its verdict; the review follows a green gate', async () => {
  const { result, calls } = await run([base('t1')], { gates: [running(), running(), green()] })
  assert(steps(calls).filter(l => l === 't1-gate-1').length === 3, 'gate hops ' + JSON.stringify(steps(calls)))
  assert(calls.some(c => c.label === 't1-verify-1'), 'no review after the green gate')
  assert(result[0].pass === true, 'result ' + JSON.stringify(result[0]))
})

await check('(o) two gate errors in a row give up with the reply reason, and reach neither review nor pass', async () => {
  const { result, calls } = await run([base('t1')], { gates: [gateError('no tree for task t1'), gateError('no tree for task t1')] })
  assert(!calls.some(c => c.label.startsWith('t1-verify')), 'review ran after two gate errors')
  assert(result[0].needsInstructor === true && result[0].pass === false, 'result ' + JSON.stringify(result[0]))
  assert(result[0].summary === 'gate could not run: no tree for task t1', 'summary ' + result[0].summary)
})

await check('(p) one gate error followed by a green gate reaches the review', async () => {
  const { result, calls } = await run([base('t1')], { gates: [gateError('busy')] })
  assert(calls.filter(c => c.label === 't1-gate-1').length === 2, 'gate not repeated once')
  assert(calls.some(c => c.label === 't1-verify-1'), 'review did not run after the green gate')
  assert(result[0].pass === true && result[0].reds === 0 && result[0].rounds === 1, 'result ' + JSON.stringify(result[0]))
})

await check('(q) findings with quotes and backticks reach the correction packet intact', async () => {
  const finding = { id: 'f1', family: 'checks', case: "it's `x`", expected: 'say "hi"', actual: 'a\\b', cites: 'Reference A' }
  const { calls } = await run([base('t1')], { gates: [{ status: 'fail', findings: [finding], seconds: 1, reason: '' }] })
  const write = calls.find(c => c.label === 't1-correction-write-1').prompt
  const cmd = write.split('--- BEGIN COMMAND ---\n')[1].split('\n--- END COMMAND ---')[0]
  const m = cmd.match(/--expect-chars (\d+) <<'([A-Z_]+)'\n([\s\S]*)\n\2$/)
  assert(m, 'heredoc shape: ' + cmd.slice(0, 200))
  const text = m[3]
  assert(Number(m[1]) === [...text].length, 'expect-chars ' + m[1] + ' vs ' + [...text].length)
  assert(text.includes('"case":"it\'s `x`"') && text.includes('"expected":"say \\"hi\\""'), 'findings not verbatim')
  assert(text.includes('--- CORRECTION PACKET (gate 1) ---'), 'packet heading')
})

await check('(r) a missing_properties verdict starts no correction round and never passes', async () => {
  const missing = [{ requirement: 'R1', statement: 'every job ends', example: 'job 0' }]
  for (const pass of [false, true]) {
    const { result, calls } = await run([base('t1')], { reviews: [{ pass, summary: 's', missing_properties: missing }] })
    assert(!calls.some(c => c.label === 't1-work-2'), 'correction round started (pass=' + pass + ')')
    assert(result[0].needsInstructor === true && result[0].pass === false, 'pass=' + pass + ': ' + JSON.stringify(result[0]))
    assert(result[0].missingProperties.length === 1 && result[0].summary === 'missing properties: s', 'missingProperties')
  }
})

await check('(s) preimplementedPath skips the dispatch but not the gate', async () => {
  const t = { ...base('t1'), preimplementedPath: '/wt/pre' }
  const { calls } = await run([t], { gates: [red('checks')] })
  assert(!calls.some(c => c.label === 't1-work-1-dispatch-start'), 'round 1 dispatched')
  assert(steps(calls)[0] === 't1-gate-1', 'first step ' + steps(calls)[0])
  assert(calls.some(c => c.label === 't1-work-2-dispatch-start' || c.label === 't1-work-2'), 'no correction after the red gate')
})

await check('(t) the worker\'s suspicions reach the review as claims and the result, on a PASS too', async () => {
  const mine = 'src/b.js:3 | reads a closed file | close it first | open'
  const found = 'src/c.js | no lock | run two | confirmed'
  const answers = [
    'IMPLEMENTED\n\n- a choice | with a bar\n\n**Suspicions:**\n- ' + mine + '\nnot_verified: e2e',
    'IMPLEMENTED\nSuspicions:\n- ' + mine + '\n- src/d.js | second round | look | open',
  ]
  const fail = { pass: false, summary: 'no', suspicions: [found], feedback: [{ id: 'x', family: 'intent', case: 'c', expected: 'e', actual: 'a', cites: 'Ref' }] }
  const t = { ...base('t1'), correctionTokenFull: 'tok-full-t1' }
  const { result, calls } = await run([t], { answers, reviews: [fail] })
  const first = calls.find(c => c.label === 't1-verify-1').prompt
  assert(first.includes('claims to check, not facts') && first.includes('\n- ' + mine + '\n'), 'review prompt: ' + first)
  assert(!first.includes('a choice') && !first.includes('e2e'), 'more than the suspicions reached the review')
  assert(first.endsWith('The gate is green; do not re-run tests.'), 'the budget is not the last line')
  const second = calls.find(c => c.label === 't1-verify-2').prompt
  assert(second.includes('second round') && !second.includes(mine), 'the re-review gets only what is new')
  assert(result[0].pass === true, 'result ' + JSON.stringify(result[0]))
  assert(JSON.stringify(result[0].suspicions) === JSON.stringify([
    { from: 'worker', text: mine }, { from: 'review', text: found },
    { from: 'worker', text: 'src/d.js | second round | look | open' },
  ]), 'suspicions ' + JSON.stringify(result[0].suspicions))
})

await check('(u) a task that ends without a review still returns its suspicions; none means an empty list', async () => {
  const s = 'a | b | c | open'
  const answers = ['ESCALATE\nreason: x\nblocked_on: y\n\nSuspicions:\n- ' + s]
  const { result } = await run([{ ...base('t1'), cls: 'deep' }], { answers })
  assert(result[0].needsInstructor === true, 'result ' + JSON.stringify(result[0]))
  assert(JSON.stringify(result[0].suspicions) === JSON.stringify([{ from: 'worker', text: s }]), JSON.stringify(result[0].suspicions))
  const quiet = await run([base('t1')], { answers: ['IMPLEMENTED\nSuspicions: none'] })
  assert(JSON.stringify(quiet.result[0].suspicions) === '[]', JSON.stringify(quiet.result[0].suspicions))
  const prompt = quiet.calls.find(c => c.label === 't1-verify-1').prompt
  assert(!prompt.includes('WORKER SUSPICIONS') && prompt.includes('Return in `suspicions`'), 'prompt without claims: ' + prompt)
})

await check('(v) a reply that was cut names the file with the whole one', async () => {
  const dispatchWait = {
    status: 'ok', answer: 'IMPLEMENTED\n- long', answer_truncated: true, answer_path: '/s/t1.answer.txt',
    isolation: { isolate: true, path: '/wt/t1' },
  }
  const { result, calls } = await run([base('t1')], { dispatchWait })
  assert(result[0].suspicions.length === 1 && result[0].suspicions[0].text.startsWith('/s/t1.answer.txt | '), JSON.stringify(result[0].suspicions))
  assert(calls.find(c => c.label === 't1-verify-1').prompt.includes('/s/t1.answer.txt'), 'the review is not told of the file')
})

console.log(passed + ' passed, ' + failed + ' failed')
process.exit(failed ? 1 : 0)
