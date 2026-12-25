# Quint (id `quint`, version 0.35.1)

Quint checks a model of a design: states and actions over time. It can establish `model-check`, and it generates runs of a checked model (`runs`) for replay against the code. Two engines are involved, and they say different things:

- `quint verify --backend tlc` is exhaustive over a finite model. Only its answer is a claim.
- `quint run` is a random simulator. It finds things: a reached class, a broken variant, runs to replay. It never shows that something cannot happen.

## When it is the right tool

- Yes: the question is about how states and actions interleave over time, for example "can two clients hold the lock at once?" or "does every run end?"
- Yes: a model must be checked before the code is written, and runs of it must later be replayed against the code.
- No: the property is about one function over inputs. Use z3 (one call) or lean (for all inputs, with a proof).
- No: a few cases are enough. Use tests.

## Install

Run `agent-exec tools install quint`, by the user or with their consent. Nothing else downloads.

- Download on macOS arm64: 270 MB.
- Quint needs `node` on PATH. The install includes Java.

## The source

`source` is one `.qnt` file. Its main module is named like the file: `spec/lock.qnt` holds `module lock`. That module is the design.

Each broken id is another module of the same file, with one rule wrong. The usual way is a constant that switches one rule off. Every module has the actions `init` and `step`. A module may also have `replayInit` and `replayStep`: one step of the environment, with all that the system does in answer. The runs are drawn from those when they exist.

`claims` name definitions of the main module. A claim is a `temporal <name>` when the file declares it that way. Otherwise it is a state predicate, which must hold in every reachable state. `reach` names `observation` definitions of the main module.

`files` must hold the source and, with `runs`, the runs file.

Writing rules:

- Every variable is assigned in every action.
- Strings can only be compared, with `==` or `!=`. Do not order them.
- An `assume` is not checked. State it as a claim instead.
- A stuck state is not an error. "Every run ends" is a `temporal` claim.
- Fairness is per action that must happen: `and { a.weakFair(Set(s)), b.weakFair(Set(s)) }`, with `s` the state variable or variables. `step.weakFair` alone lets two actions repeat and starve the rest.

The example, `spec/lock.qnt`. Each broken id is a module. The constant `WRONG` turns one rule off: with `WRONG = "ignoreOwner"`, a client may enter while the lock is held.

```quint
module twoClients {
  const WRONG: str
  pure val CLIENTS: Set[str] = Set("A", "B")
  var inside: Set[str]
  var owner: str          // "" when the lock is free
  action init = all { inside' = Set(), owner' = "" }
  action enter = {
    nondet c = CLIENTS.exclude(inside).oneOf()
    all { or { WRONG == "ignoreOwner", owner == "" }, inside' = inside.union(Set(c)), owner' = c }
  }
  action leave = {
    nondet c = inside.oneOf()
    all { inside' = inside.exclude(Set(c)), owner' = "" }
  }
  action step = any { enter, leave }
  val neverBoth = inside.size() <= 1
  observation held = inside != Set()
}
module lock { import twoClients(WRONG = "").* }
module ignoreOwner { import twoClients(WRONG = "ignoreOwner").* }
```

## Example

The `spec_checks` entry for the source above. `bound` states the model size. `runs` names the runs file, which agent-exec makes from the model: 20 reference runs, 8 steps each, seed 1.

```json
{"id":"lock-model","tool":"quint","source":"spec/lock.qnt","files":["spec/lock.qnt","spec/runs.jsonl"],"bound":"2 clients","claims":[{"property":"P1","name":"neverBoth"}],"broken":["ignoreOwner"],"reach":["held"],"runs":{"file":"spec/runs.jsonl","count":20,"steps":8,"seed":1}}
```

## What a pass means

- `no-counterexample`: no reachable state of the model breaks the claim. The note gives the number of states, from "N distinct states found", and the `bound`.
- The word "proved" is never used for a model check. The bound is what the claim leaves out.
- A broken id is `killed` when a violation shows up, and `survived` when none does.
- A reach class is `reached` when the simulator ends a run in it, and `unreached` when it does not.

The runs file holds one JSON object per line. Each object is a run. `reference` runs follow the model. Each broken id and each reach class has runs of its own. agent-exec writes the file. Do not write it by hand.

## Hollow passes

A pass can check nothing. The adapter refuses these:

- One state only: the model never moves. The adapter asks for "0 states left on queue" and 2 or more distinct states.
- An unfinished search: the adapter asks for "Model checking completed. No error has been found" as well.
- A model so constrained that nothing happens. The reach class is then unreached.
- An unstated bound. Every model check needs a `bound`.

Some broken ids get no run at all. A difference that lies between two steps of `replayStep` cannot be shown by a run. Make sure the broken module differs from the main module in a way that a step of the model can show.

## Common errors

- A module lacks `init` or `step`.
- An action leaves a variable unassigned. Assign it in every action, even as `x' = x`.
- A claim name is not a definition of the main module, or the module has none.
- `observation` is missing for a `reach` class.
- A broken id has no module of the same name in the file.
- A string is ordered with `<`. Compare strings with `==` only.
- Fairness is written with a single `step.weakFair`. Write one `weakFair` per action that must happen.
- An `assume` is used where a claim is needed. Make it a named claim.
- `node` is not on PATH. Install Node, then run the check again.
