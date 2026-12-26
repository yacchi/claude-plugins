import { test } from 'node:test'
import assert from 'node:assert/strict'
import { report } from './report.mjs'

const SEEDS = [
  { id: 'D01', kind: 'latent', rule: 'dependency', file: 'a.go', find: 'a', replace: 'b', summary: 'latent change' },
  { id: 'D02', kind: 'defect', rule: 'dependency', file: 'a.go', find: 'a', replace: 'b', summary: 'first defect' },
  { id: 'D03', kind: 'defect', rule: 'overlap', file: 'a.go', find: 'a', replace: 'b', summary: 'second defect' },
  { id: 'C01', kind: 'control', rule: null, file: 'a.go', find: 'a', replace: 'b', summary: 'control change' },
]

const JUDGE = {
  means: 'judge',
  packages: ['sched-lean', 'sched-judge'],
  files: [],
  arm: 'judge',
  cannot_see: 'A start that should have happened and did not.',
}

function seedLine(arm, defect, found, note = '') {
  return { arm, defect, found, seconds: null, cost_usd: null, note }
}

function totalLine(arm, seconds, costUSD = null) {
  return { arm, defect: null, found: null, seconds, cost_usd: costUSD, note: '' }
}

function dispatchEnd(pkg, seconds) {
  return JSON.stringify({
    at: 1.0,
    pkg,
    from: null,
    to: null,
    event: 'dispatch-end',
    detail: JSON.stringify({ status: 'ok', executor: null, seconds }),
  })
}

function run(parts) {
  return report({ seeds: SEEDS, means: [], results: [], verify: null, events: null, lines: {}, ...parts })
}

function section(md, title) {
  const head = `## ${title}\n`
  const start = md.indexOf(head)
  assert.notEqual(start, -1, `no section "${title}"`)
  const body = md.slice(start + head.length)
  const end = body.indexOf('\n## ')
  return end === -1 ? body : body.slice(0, end)
}

// The cells of the row that starts with the label, within the named section.
function cells(md, title, label) {
  const row = section(md, title).split('\n').find(line => line.startsWith(`| ${label} |`))
  assert.ok(row, `no row "${label}" in "${title}"`)
  return row.split('|').slice(1, -1).map(cell => cell.trim())
}

test('a control with found true is a false alarm, not a found defect', () => {
  const md = run({
    results: [
      seedLine('review-new', 'D01', false),
      seedLine('review-new', 'D02', false),
      seedLine('review-new', 'D03', false),
      seedLine('review-new', 'C01', true),
    ],
  })
  const row = cells(md, 'Per arm', 'review-new')
  assert.equal(row[1], '0 of 2')
  assert.equal(row[4], '1 of 1')
  assert.equal(cells(md, 'Which seed each arm found', 'C01')[8], 'false alarm')
})

test('a latent seed that no run shows is not counted against the machines', () => {
  const md = run({
    results: [
      seedLine('replay', 'D01', false),
      seedLine('replay', 'D02', true),
      seedLine('replay', 'D03', false),
      seedLine('replay', 'C01', false),
    ],
  })
  assert.equal(cells(md, 'Which seed each arm found', 'D01')[4], 'no run shows it')
  assert.equal(cells(md, 'Per arm', 'replay')[1], '1 of 2')
})

test('a missing arm, seed or number is not measured, never missed or zero', () => {
  const md = run({
    results: [
      seedLine('tests', 'D02', false),
      seedLine('tests', 'D03', true),
      seedLine('review-new', 'D02', null),
      seedLine('review-new', 'D03', null, 'needs a decision'),
    ],
  })
  const d02 = cells(md, 'Which seed each arm found', 'D02')
  assert.equal(d02[5], 'not measured')
  assert.equal(d02[9], 'not measured')
  assert.equal(cells(md, 'Per arm', 'judge')[1], 'not measured')
  assert.equal(cells(md, 'Per arm', 'judge')[5], 'not measured')
  assert.ok(md.includes('- review-new D02: waits for arm.mjs judge'))
  assert.ok(md.includes('- review-new D03: needs a decision'))
})

test('a partial arm says how many seeds it covers and how many it left unmeasured', () => {
  const md = run({
    results: [
      seedLine('tests', 'D02', true),
      seedLine('tests', 'D03', false),
      totalLine('tests', 10.4),
      seedLine('review-old', 'D02', true),
      totalLine('review-old', 5, 0.5),
    ],
  })
  assert.equal(cells(md, 'Per arm', 'tests')[1], '1 of 2')
  assert.equal(cells(md, 'Per arm', 'tests')[5], '10 s (covers 2 of 4 seeds)')
  assert.equal(cells(md, 'Per arm', 'review-old')[1], '1 of 2 (1 not measured)')
  assert.equal(cells(md, 'Per arm', 'review-old')[6], '$0.50 (covers 1 of 4 seeds)')
})

test('worker time needs every package of a means and sums repeated dispatches', () => {
  const partial = run({ means: [JUDGE], events: `${dispatchEnd('sched-lean', 5)}\n` })
  assert.equal(cells(partial, 'Per means', 'judge')[1], 'not measured')

  const full = run({
    means: [JUDGE],
    events: `${[
      dispatchEnd('sched-lean', 5),
      dispatchEnd('sched-judge', 10),
      dispatchEnd('sched-judge', 20.4),
    ].join('\n')}\n`,
  })
  assert.equal(cells(full, 'Per means', 'judge')[1], '35 s')
})
