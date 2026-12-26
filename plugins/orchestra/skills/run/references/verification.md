# Spec verification

How a plan checks its spec before any code is written. Read it when a plan has requirements, properties or spec checks, or when a spec check fails.

## 1. The idea
Requirements become properties. Models, claims, judges and property-based tests (PBT) are checked and frozen before the code exists. After that, machines decide correctness. `orchestra-review` judges only what no machine can: intent, security, cost and development policy. No formal tool is special or required. A plan that names no tool needs none.

## 2. Choosing the means
Choosing the means. Take the first row that can establish the property; a heavier one only when the lighter one cannot. Every requirement needs a property that looks at the code.

| What the property says | Means | With | What it leaves open |
|---|---|---|---|
| a wrong value cannot be written down, a wrong call does not compile | types | the compiler | what the code computes |
| a rule over the source: no call of X outside Y, every error wrapped | static | linter, vet, a search | what happens at run time |
| a few known cases, one format, one message | tests | the repo's test runner | every other input |
| holds for any input of one call, and a second way to know the answer exists (inverse, brute force, older version) | pbt | rapid, fast-check, Hypothesis, native fuzzing | inputs nobody drew |
| holds for any sequence of calls on one object | stateful-pbt | the same, with a plain model as oracle | interleavings of real threads |
| many answers are right and the referee is itself easy to get wrong | judge | Lean proves the referee, a PBT feeds it real runs | runs nobody drew |
| the code must do what a checked model does, step by step | replay | runs that Quint makes from the model, a driver in the project's language | runs nobody made, state nobody compares |
| every order of events: concurrency, stop and resume, crash, "in the end" | model-check | Quint with TLC | sizes beyond the bound; the code |
| finite arithmetic, configuration, a rule that must hold for any size | solver | Z3 | what the encoding leaves out; the code |
| a statement about all inputs of a small pure definition | proof | Lean | whether that definition is the code |

A formal tool plays one of three roles. It checks the design (`model-check`, `solver`, `proof`). It proves the judge that decides about real runs (`judge`). Or it makes the runs that are replayed against the code.

## 3. What a result means

| Result | Meaning | What it does not say |
|---|---|---|
| `proved` | holds for all inputs | that the definition is the code |
| `no-counterexample` | none within the stated extent and bound: every reachable state of a finite model, or the cases a PBT generated | that it is proved |
| random runs (a simulator, a random generator) | they find things: a counterexample, a reach class, runs to replay | absence. They never show it. |

`refuted` comes with a counterexample. `holds` means the existing tests or type checks passed. `killed` or `survived` says whether a broken variant was rejected; `reached` or `unreached` whether a reach class was looked at. `not-run` means the check could not run; the note says why.

Broken variants (wrong models or records the check must reject) and reach classes (situations it must have looked at) guard against a pass that checked nothing.

## 4. plan.json keys
- Requirements: `id`, `text`. Properties: `id`, `requirement`, `text`, `by` (a list of `{"means", "check"}`). Package: `properties` or `existing_checks`, one of the two.
- Spec check fields, with defaults: `id` (1 to 40 letters, digits, `-` or `_`); `tool`; `source` (must be under `files`); `run`; `cwd` (`.`); `timeout_seconds` (300, at most 1800); `files` (frozen; a trailing `/` marks a directory); `claims` (`{property, role, name, module, statement}`); `broken`; `reach`; `bound` (one line); `runs` (`{file, count, steps, seed}`: the runs a tool generates from a model). A claim's `role` is `""` (the property), or `consistent`, `nonvacuous` or `equivalence` (whole check, property `""`).

What each means owes before the freeze:

| Means | Looks at | Engine | Owes |
|---|---|---|---|
| types, static, tests | the code | run | nothing; the check has no files and runs after integration only |
| pbt, stateful-pbt | the code | run | `reference`, and `broken:<id>` and `reach:<class>` for each |
| judge | the code | tool and run | `claim:<name>` for each, sound; then as pbt |
| replay | the code | run | as pbt; its files hold the runs file of a check that has runs |
| model-check | the design | tool | `claim:<name>` for each, sound; `broken:<id>` and `reach:<class>` for each; runs when it has runs |
| solver | the design | tool | `claim:<name>` for each, sound; `broken:<id>` and `reach:<class>` for each, when it has any |
| proof | the design | tool | `claim:<name>` for each, sound |

"Sound" means the tool's own part of the pass. Lean has no `sorry`, no `admit`, no own axioms and no unchecked code. A model checker has no run over one state, no unfinished search and no unstated bound. A solver has no `unknown`, no timeout and no contradictory premises.

## 5. The command protocol
The run gets `ORCHESTRA_VERIFY` (`spec` before the freeze, `impl` after integration), `ORCHESTRA_VERIFY_VARIANT` (`reference`, a broken id or `implementation`) and `ORCHESTRA_VERIFY_OUT` (an absolute path; the command appends its records there).

A record is one JSON line with lower-case keys, and `outcome` is `no-counterexample` or `refuted`. A line that is not a record is counted as bad:

`{"property":"P1","outcome":"no-counterexample","cases":65,"classes":{"contended":12},"counterexample":null,"note":""}`

Judging, by obligation:

- `reference`: exit 0, and a `no-counterexample` record for the property with at least one case. Otherwise `refuted`.
- `broken:<id>`: killed only when the exit is not 0 AND some record is `refuted` with a counterexample. Otherwise `survived`.
- `reach:<class>`: reached when the reference run counts the class at least `MinReach` (5) times. Otherwise `unreached`.
- `implementation`: for types, static and tests, exit 0 is `holds`, else `refuted`. Other means: as `reference`.
- Exit 127, a timeout or a command that cannot start: `not-run`. A test that fails because it was told a variant's name has checked nothing.

## 6. A complete example that needs no formal tool

This is a PBT. In 500 cases it finds nothing. It proves nothing.

`dedupe.py` is the code. An implementing package owns it:

```python
def dedupe(items):
    return list(dict.fromkeys(items))
```

`checks/check_dedupe.py` is frozen:

```python
#!/usr/bin/env python3
"""PBT for P1: dedupe returns every item once, ordered by first appearance."""
import json
import os
import pathlib
import random
import sys

def reference(items):
    """A model of the code, written from the property."""
    out = []
    for item in items:
        if item not in out:
            out.append(item)
    return out

def keep_last(items):
    """Broken on purpose: orders by last appearance."""
    return list(reversed(reference(list(reversed(items)))))

def binding():
    """The one place that reaches the code; imported late, so this file runs before it exists."""
    sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent.parent))
    from dedupe import dedupe
    return dedupe

def holds(items, got):
    return (len(got) == len(set(got)) and set(got) == set(items)
            and got == sorted(got, key=items.index))

def main():
    variant = os.environ.get("ORCHESTRA_VERIFY_VARIANT", "reference")
    if variant == "reference":
        subject = reference
    elif variant == "keepLast":
        subject = keep_last
    elif variant == "implementation":
        subject = binding()
    else:
        sys.exit(f"unknown variant: {variant}")

    rng = random.Random(1)
    record = {"property": "P1", "outcome": "no-counterexample", "cases": 0,
              "classes": {"duplicate": 0}, "counterexample": None, "note": ""}
    for _ in range(500):
        items = [rng.randrange(4) for _ in range(rng.randrange(7))]
        record["cases"] += 1
        record["classes"]["duplicate"] += len(set(items)) < len(items)
        got = subject(list(items))
        if not holds(items, got):
            record["outcome"] = "refuted"
            record["counterexample"] = {"input": items, "got": got}
            break

    out = os.environ.get("ORCHESTRA_VERIFY_OUT")
    if out:
        with open(out, "a", encoding="utf-8") as file:
            file.write(json.dumps(record) + "\n")
    sys.exit(0 if record["outcome"] == "no-counterexample" else 1)

if __name__ == "__main__":
    main()
```

An excerpt of plan.json that goes with it:

```json
{
  "requirements": [{"id": "R1", "text": "A list keeps one copy of each item, in the order they first appeared."}],
  "properties": [{"id": "P1", "requirement": "R1", "text": "dedupe returns every item once, ordered by first appearance.",
                  "by": [{"means": "pbt", "check": "dedupe"}]}],
  "spec_checks": [{"id": "dedupe", "run": "python3 checks/check_dedupe.py", "files": ["checks/check_dedupe.py"],
                   "broken": ["keepLast"], "reach": ["duplicate"]}]
}
```

To try it from the project root, run `ORCHESTRA_VERIFY_VARIANT=reference ORCHESTRA_VERIFY_OUT=out.jsonl python3 checks/check_dedupe.py`. It exits 0 and appends `{"property": "P1", "outcome": "no-counterexample", "cases": 500, "classes": {"duplicate": 263}, ...}`. With `keepLast` it exits 1, and the record is `refuted` with a counterexample.

## 7. The binding file
Frozen files must build before the code exists. They reach the code through one small binding file, which an implementing package owns. The frozen file says what that file must define. Without it, only the reference can run.

## 8. `agent-exec plan verify`
`agent-exec plan verify --plan P [--check ID]... [--repo DIR] [--max-wait SECONDS]` runs what the checks owe, in a detached child. The default wait is 150 seconds, at most 170. It prints one JSON line: `{"status":"pass|fail|running|tool-missing|nothing","checks":[...],"problems":[...],"install":[...]}`.

Exit codes: 0 for `pass`, `running` and `nothing`; 1 for `fail`; 4 for `tool-missing`; 2 for a usage error; 3 for an invalid plan. `running` exits 0, so run the same command again. Problem lines read `<check>: <obligation> <outcome>`, with `: <note>` when there is one. The results are kept beside the plan, in `<plan stem>.verify.json`.

A pass stands for the code it ran on, which is the code a wave starts from:

1. the base of the integration tree that the plan's last `wave run --into` named, when that tree exists;
2. else the HEAD of the session's request assembly;
3. else what git tracks in the checkout, as it is on disk, uncommitted edits included.

Each run of a check gets a new scratch tree with that code and the frozen files, and the tree is removed afterwards. A file git does not track is not in the code of case 3: a note in the repository costs nothing, and a failed check names such files, so `git add` those that the code needs.

What makes a check run again:

| Change | Checks that run again |
|---|---|
| its entry, its properties or their requirements in the plan, or one of its frozen files | that check |
| the code above: a tracked file, a newly added file, another start | every check with a `run` command |
| a frozen file of another check | every check with a `run` command |
| the version of its tool, which `<plan stem>.verify.json` records | that check |

Committing the same content changes nothing. Ignored files and the content of submodules are not looked at.

## 9. The stage and who writes what
`plan next` runs stage 5 after the spec integration, and skips it when no spec check has files. The planner writes requirements, properties and checks. The verifier writes the frozen files. Implementing packages own the code and the binding file.

- `install`: a check still needs a pass and a tool is missing. Nothing is spawned; `plan next` goes on once the user has installed the tool.
- `verify`: the agent `orchestra:orchestra-verifier` writes the frozen files under the plan's `frozen/` overlay. One per check that has files and is not yet verified.
  Verifiers run at the same time, except two checks that share a file. While they do, a check runs without the frozen files of the checks that have not passed, so a half-written file costs it no attempt. Once all have passed, the checks that ran without some file run once more. A verifier with `Fix: ... passed, but the code, its tool or another check's frozen files changed` only runs `plan verify` again.
- `review`: the agent `orchestra:orchestra-review`, in mode freeze, once every check passes.
- `done`: after the freeze manifest is written.

`wave run` starts only from the code that the checks passed on, and refuses anything else before it creates a tree. Settle uncommitted work before `plan next` reaches stage 5: `agent-exec isolate request start --uncommitted include|ignore` makes the assembly, and the checks then run on it. Without that step, the checks run on the checkout, and `wave run` answers:

- `--uncommitted ignore` with tracked edits: they were verified, HEAD was not. Run `isolate request start --uncommitted ignore`, then `plan next` until `done`.
- `--uncommitted include` with untracked files: no check ran with them. Run `isolate request start --uncommitted include`, then `plan next` until `done`; or list files that are not code in `.git/info/exclude`, which keeps the passes.
- the code or a tool version changed since: run `plan next` until `done`. Only the checks named in the table of section 8 run again, and an unchanged spec is not reviewed again.

## 10. Replaying a model
A runs file has one JSON object per line, with keys sorted and no spaces. `variant` is `reference`, or a broken id: a run of a wrong model that ends in a violation. `reach` is the class the run ends in, or `""`. `steps[0]` is always `init`. `action` is the model's step name, `picks` its choices, and `state` the model's variables after the step.

A driver in the project's language makes each action happen to the code with its picks, waits until the code did what the model did, and compares the state after every step. A run it cannot follow is reported as `{"run", "step", "action", "expected", "actual"}`.

## 11. Changing a frozen spec
A worker never edits a frozen file; the wave sends the change back. A worker that finds the spec wrong answers `ESCALATE: <reason>`. The reason goes back through `plan next`, and the spec is verified and frozen again.

## 12. Formal tools
Only plans whose checks name a tool need one. `agent-exec tools install <id>` installs it, run by the user or with their consent. Nothing else downloads. With a tool missing, `plan next` answers `install` and waits; nothing weaker is used. `agent-exec doctor` lists the tools under `formal_tools`, with their download size. One page each: [Lean](tools/lean.md), [Quint](tools/quint.md), [Z3](tools/z3.md).

## 13. Adding a tool
Add one adapter file, `tools/agentexec/internal/formal/<id>.go`, which calls `formal.Register` in `init()`, and its page under `tools/`. "Taken" means orchestra ships the adapter or the pilot uses it. Versions and sizes are from each project's releases, unchecked here.

| Tool | Taken | Why |
|---|---|---|
| Quint 0.35.1, simulator | yes | fast random runs, with action names and choices, so one model also gives the runs to replay; it samples, so it never shows absence |
| Quint 0.35.1, TLC backend | yes | exhaustive over a finite model, any length, also "in the end"; the same source as the simulator |
| Quint, Apalache backend | no | symbolic but bounded in steps; weaker than TLC for small protocols |
| Quint, Veil backend | no | proves for any size, but about 5 GB on disk and a build of up to an hour |
| TLA+ with TLC 1.8.0 | next | the smallest exhaustive checker; second, because its traces need a parser before replay |
| Apalache 0.63 alone | no | reached through Quint when it is needed |
| FizzBee 0.6.0 | no | liveness and test generation for Go, but lost states in this release and no Windows build |
| P | no | made for message-passing machines written in P; two runtimes |
| Alloy 6.2 | no | strong for relations; its traces are bounded, and we have no structural property |
| Z3 5.5.0 | yes | one self-contained binary on every platform; the solver inside most of the others |
| cvc5 1.5.0 | no | reads the same files; a second opinion when an answer is doubted |
| Lean 4.37.0, core | yes | proves a referee equal to its specification for all inputs; the heaviest, so only plans with a proof need it |
| Dafny 4.11 | no | would prove a copy, since our code is Go and TypeScript |
| Verus, Kani | no | Rust only |
| Gobra | no | the only prover for Go, but a prototype, with no released binary |
| CBMC 6.11 | no | C and C++ only |
| CrossHair 0.0.118 | no | Python only; for Python an ordinary pbt command needs no adapter |
| Porcupine | no | linearizability of a shared object; a Go project can use it as a pbt command |
| rapid 1.2.0 | yes | property-based tests with shrinking, test-only |
| Go native fuzzing | no | finds crashes in byte-like inputs; our inputs are plans, which rapid builds directly |

## 14. The same checks in the project's CI
A check with a `run` command: run it in its `cwd` with `ORCHESTRA_VERIFY=impl`, `ORCHESTRA_VERIFY_VARIANT=implementation` and `ORCHESTRA_VERIFY_OUT=<an absolute path>`. The exit code decides. For models and proofs, run `agent-exec plan verify --plan <plan.json> --repo .` while the status is `running`; it exits 0 then, so read the status.

## 15. The pilot
The wave scheduler is the first plan to use this stage. See [the wave scheduler](../../../tools/agentexec/verify/wave-scheduler/README.md).
