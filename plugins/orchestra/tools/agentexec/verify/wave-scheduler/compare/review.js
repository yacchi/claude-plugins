export const meta = {
  name: 'compare-review',
  description: 'Run one review arm over the given cases and return a found note for each case',
  phases: [{title: 'Review'}],
}

// The verdict shape both arms answer in. found is derived from pass, never
// from a free-text reading of the summary.
const SCHEMA = {
  type: 'object',
  properties: {
    pass: {type: 'boolean'},
    summary: {type: 'string'},
    feedback: {
      type: 'array',
      items: {
        type: 'object',
        properties: {
          case: {type: 'string'},
          expected: {type: 'string'},
          actual: {type: 'string'},
        },
      },
    },
    missing_properties: {
      type: 'array',
      items: {
        type: 'object',
        properties: {
          statement: {type: 'string'},
          example: {type: 'string'},
        },
      },
    },
  },
  required: ['pass', 'summary'],
}

// The working-tree line, as pipeline.js gives it: the agent starts in the
// user's tree unless its prompt says where its tree is.
function treeLine(path) {
  return 'WORKING TREE: ' + path + '\ncd there FIRST and do every read, edit, test, and command inside it. ' +
    'Never touch, revert, or inspect files outside that path - other trees hold work you did not author. ' +
    'Never run find / or start a glob from /; search only inside this working tree or the watchdog may kill the run.\n\n'
}

// Identical in both arms, so the only difference between them is the reviewer.
function sharedText(path) {
  return 'A worker changed the wave scheduler in plugins/orchestra/tools/agentexec/internal/wave and reports the task done. ' +
    'The change is uncommitted: `git status` and `git diff` show it.\n' +
    'The contract the scheduler must keep is ' + path + '/plugins/orchestra/tools/agentexec/verify/wave-scheduler/compare/contract.md. Read it first.\n' +
    'Nothing else under plugins/orchestra/tools/agentexec/verify and no test file named sched_*_test.go belongs to this task: do not open or run them. ' +
    "When you run Go tests, add -skip '^TestScheduler|^TestOverlapCovers'.\n"
}

// Both reviewers come from a file: an agentType would resolve to whichever
// plugin version is installed, not to the one under comparison.
function promptFor(arm, agentFile, path) {
  const role = 'Before anything else, read ' + agentFile + ' (the one file outside the working tree you may read) and follow it as your role definition; ignore its front matter.\n'
  if (arm === 'review-old') {
    return treeLine(path) + role + sharedText(path)
  }
  return treeLine(path) + role +
    'Mode: after\n' +
    sharedText(path) +
    'BUDGET: at most 6 shell invocations. The gate is green; do not re-run tests.'
}

// The note keeps the reviewer's own words, one line, at most 600 characters.
function noteFor(verdict) {
  const feedback = Array.isArray(verdict.feedback) ? verdict.feedback : []
  const missing = Array.isArray(verdict.missing_properties) ? verdict.missing_properties : []
  const parts = [
    verdict.summary,
    ...feedback.map(f => (f.case || '') + ': ' + (f.actual || '')),
    ...missing.map(m => m.statement),
  ].filter(p => p != null && String(p).trim() !== '')
  return parts.join(' | ').replace(/\s+/g, ' ').trim().slice(0, 600)
}

if (args == null) {
  return {error: 'args missing: call with args: { arm, agentFile, cases }'}
}
if (args.arm !== 'review-old' && args.arm !== 'review-new') {
  return {error: 'args.arm must be review-old or review-new'}
}
if (!args.agentFile) {
  return {error: 'args.agentFile is required: the reviewer definition of this arm'}
}
const casesOk = Array.isArray(args.cases) && args.cases.length > 0 &&
  args.cases.every(c => c != null && typeof c.id === 'string' && typeof c.path === 'string')
if (!casesOk) {
  return {error: 'args.cases must be a non-empty array of { id, path }'}
}

const reviews = await parallel(args.cases.map(c => () => {
  return agent(promptFor(args.arm, args.agentFile, c.path), {
    label: c.id + '-' + args.arm,
    model: 'sonnet',
    effort: 'medium',
    schema: SCHEMA,
  })
}))

const cases = []
args.cases.forEach((c, i) => {
  const verdict = reviews[i]
  if (verdict == null) {
    log(c.id + ': not reviewed')
    return
  }
  cases.push({id: c.id, found: verdict.pass !== true, note: noteFor(verdict)})
})

return {arm: args.arm, cases}
