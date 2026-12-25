# Lean (id `lean`, version 4.37.0)

Lean 4 checks proofs. It can establish two means: `judge` (an executable that decides about real runs is correct) and `proof` (a theorem holds for all inputs). It makes no runs. Core Lean only: a check that needs Mathlib is out of scope.

## When it is the right tool

- Yes: a property must hold for all inputs, and a test would only sample them. Example: no two clients ever hold a lock.
- Yes: a judge must be trusted. Lean proves the judge, and a property test feeds it real runs.
- No: a few cases are enough. Use tests.
- No: a property with one input and a second way to know the answer. Use pbt.

## Install

Run `agent-exec tools install lean`, by the user or with their consent. Nothing else downloads.

- Download on macOS arm64: 974 MB (3.5 GB unpacked).
- If the user already has a toolchain under `~/.elan/toolchains`, the adapter uses it.
- For another pin in `lean-toolchain`, run `elan toolchain install <pin>`.

## The source

`source` is a lake project directory. It holds:

- `lakefile.toml`
- `lean-toolchain`, one line, for example `leanprover/lean4:v4.37.0`
- `lake-manifest.json`. Commit it. Without dependencies it never changes.
- your `.lean` sources

Put `.lake/` in `.gitignore`. The adapter does not read it.

A claim has three fields:

- `name`: the name as Lean writes it, fully qualified (`Lock.neverBoth`).
- `module`: the module that declares it (`Lock`).
- `statement`: the full type of the theorem. Do not use a `private` definition in it. The statement must be readable outside the module.

The check runs `lake build` first. If the build fails, every obligation is refuted. Then, for each claim, it elaborates `example : <statement> := @<name>` and reads the axioms. A claim is proved only when they are among `propext`, `Classical.choice` and `Quot.sound`.

The lakefile of the example, one entry per line:

```toml
name = "lock"
defaultTargets = ["Lock"]

[[lean_lib]]
name = "Lock"
```

The module `spec/lock/Lock.lean`:

```lean
namespace Lock
structure State where
  locked : Bool
  first : Bool
  second : Bool
inductive Op where
  | enterFirst | enterSecond | leaveFirst | leaveSecond
def step (s : State) : Op → State
  | .enterFirst => if s.locked then s else { s with locked := true, first := true }
  | .enterSecond => if s.locked then s else { s with locked := true, second := true }
  | .leaveFirst => if s.first then { s with locked := false, first := false } else s
  | .leaveSecond => if s.second then { s with locked := false, second := false } else s
def init : State := ⟨false, false, false⟩
def run (ops : List Op) : State := ops.foldl step init
/-- Whoever is inside holds the lock and is alone. -/
def Inv (s : State) : Prop :=
  (s.first = true → s.locked = true ∧ s.second = false) ∧ (s.second = true → s.locked = true ∧ s.first = false)
theorem inv_step (s : State) (o : Op) (h : Inv s) : Inv (step s o) := by
  obtain ⟨l, f, g⟩ := s
  cases l <;> cases f <;> cases g <;> cases o <;> simp_all [Inv, step]
theorem inv_foldl (ops : List Op) (s : State) (h : Inv s) : Inv (ops.foldl step s) := by
  induction ops generalizing s with
  | nil => exact h
  | cons o rest ih => exact ih _ (inv_step s o h)
theorem neverBoth (ops : List Op) : ¬((run ops).first = true ∧ (run ops).second = true) := by
  intro ⟨a, b⟩
  have h : Inv (run ops) := inv_foldl ops init (by simp [Inv, init])
  have := (h.1 a).2
  simp_all
end Lock
```

## Example

The `spec_checks` entry for the source above:

```json
{"id":"lock-proof","tool":"lean","source":"spec/lock","files":["spec/lock/"],"claims":[{"property":"P1","name":"Lock.neverBoth","module":"Lock","statement":"∀ (ops : List Lock.Op), ¬((Lock.run ops).first = true ∧ (Lock.run ops).second = true)"}]}
```

## What a pass means

- `proved`: the claim holds for all inputs. The proof rests on the Lean kernel and the three listed axioms.
- `refuted`: the statement does not elaborate, the axioms are not the three listed, or the build failed. The note holds the message or the last 40 lines of the build output.
- `not-run`: Lean is not installed. The note says so.

The adapter also checks `sound`. It holds when no `.lean` file in `source` (not `.lake`) contains `sorry`, `admit`, `axiom`, `unsafe`, `implemented_by`, `extern` or `native_decide` outside comments and strings, and when `lake env leanchecker <module>` exits 0 for every module the claims name.

## Hollow passes

The adapter refutes a source that uses `sorry`, `admit`, an own `axiom`, `unsafe`, `implemented_by`, `extern` or `native_decide`. It reads identifiers, and it ignores comments and strings.

Not caught: a statement that says less than the property (the freeze review reads it), and a definition that is not the code (a property also needs a means that looks at the code).

## Common errors

- The statement does not elaborate: the name is not fully qualified, the module is wrong, or a definition is `private`.
- The build fails. Every obligation is then refuted, and the last 40 lines of the build output are the note.
- The `lean-toolchain` pin is not installed. Run `elan toolchain install <pin>`, as the install section says.
