namespace Sched

/-- A `files_owned` entry: exactly `path`, or everything under it when `tree`. -/
structure Pat where
  path : List String
  tree : Bool
deriving Repr, DecidableEq

def Pat.Matches (a : Pat) (f : List String) : Prop :=
  if a.tree then a.path <+: f else f = a.path

def Pat.overlaps (a b : Pat) : Bool :=
  match a.tree, b.tree with
  | false, false => a.path == b.path
  | true, false => a.path.isPrefixOf b.path
  | false, true => b.path.isPrefixOf a.path
  | true, true => a.path.isPrefixOf b.path || b.path.isPrefixOf a.path

structure Pkg where
  id : String
  deps : List String
  files : List Pat
deriving Repr, DecidableEq

/-- `width` 0 means unbounded. -/
structure Plan where
  width : Nat
  pkgs : List Pkg
deriving Repr, DecidableEq

/-- `sees` is the packages whose integrated work is in the tree `p` starts from. -/
inductive Ev where
  | start (p : String) (sees : List String)
  | finish (p : String) (ok : Bool)
  | stop
deriving Repr, DecidableEq

abbrev Trace := List Ev

def started (h : Trace) (p : String) : Bool :=
  h.any fun | .start q _ => q == p | _ => false
def finished (h : Trace) (p : String) : Bool :=
  h.any fun | .finish q _ => q == p | _ => false
def finishedOk (h : Trace) (p : String) : Bool := h.contains (.finish p true)
def failed (h : Trace) (p : String) : Bool := h.contains (.finish p false)
def inFlight (h : Trace) (p : String) : Bool := started h p && !finished h p
def running (plan : Plan) (h : Trace) : Nat :=
  (plan.pkgs.filter fun q => inFlight h q.id).length

def Overlapping (p q : Pkg) : Prop :=
  ∃ a ∈ p.files, ∃ b ∈ q.files, a.overlaps b = true

instance (p q : Pkg) : Decidable (Overlapping p q) := by unfold Overlapping; infer_instance

/-- R1: a package starts only from a tree that holds every dependency. -/
def DependencyOk (p : Pkg) (sees : List String) : Prop := ∀ d ∈ p.deps, d ∈ sees

/-- R2: an overlapping package already started has failed, or its work is in the tree. -/
def OverlapOk (plan : Plan) (h : Trace) (p : Pkg) (sees : List String) : Prop :=
  ∀ q ∈ plan.pkgs, q.id ≠ p.id → Overlapping p q → started h q.id = true →
    failed h q.id = true ∨ q.id ∈ sees

/-- R4: a start never makes more than `width` packages run at once. -/
def WidthOk (plan : Plan) (h : Trace) : Prop := plan.width = 0 ∨ running plan h < plan.width

/-- What had to hold for the scheduler to have picked `p` before the event after `h`. -/
def StartableAt (plan : Plan) (h : Trace) (p : Pkg) : Prop :=
  (∀ d ∈ p.deps, finishedOk h d = true) ∧
  (∀ q ∈ plan.pkgs, q.id ≠ p.id → Overlapping p q → inFlight h q.id = false) ∧
  WidthOk plan h

/-- R3: a package started after a stop request was startable when the request was made. -/
def StopOk (plan : Plan) (h : Trace) (p : Pkg) : Prop :=
  ∀ j, j < h.length → h[j]? = some .stop → StartableAt plan (h.take j) p

/-- The record itself makes sense: known packages, one start each, a finish only while running. -/
def WellFormed (plan : Plan) (h : Trace) : Ev → Prop
  | .start p sees => (∃ q ∈ plan.pkgs, q.id = p) ∧ started h p = false ∧ ∀ s ∈ sees, finishedOk h s = true
  | .finish p _ => inFlight h p = true
  | .stop => True

def StepOk (plan : Plan) (h : Trace) : Ev → Prop
  | .start p sees => WellFormed plan h (.start p sees) ∧
      ∀ q ∈ plan.pkgs, q.id = p →
        DependencyOk q sees ∧ OverlapOk plan h q sees ∧ StopOk plan h q ∧ WidthOk plan h
  | e => WellFormed plan h e

/-- The run was permitted: every event was allowed by what came before it. -/
def Permitted (plan : Plan) (tr : Trace) : Prop :=
  ∀ h e t, tr = h ++ e :: t → StepOk plan h e

instance (p : Pkg) (s) : Decidable (DependencyOk p s) := by unfold DependencyOk; infer_instance
instance (plan h p s) : Decidable (OverlapOk plan h p s) := by unfold OverlapOk; infer_instance
instance (plan h) : Decidable (WidthOk plan h) := by unfold WidthOk; infer_instance
instance (plan h p) : Decidable (StartableAt plan h p) := by unfold StartableAt; infer_instance
instance (plan h p) : Decidable (StopOk plan h p) := by unfold StopOk; infer_instance
instance (plan h e) : Decidable (WellFormed plan h e) := by cases e <;> (unfold WellFormed; infer_instance)
instance (plan h e) : Decidable (StepOk plan h e) := by cases e <;> (unfold StepOk; infer_instance)

/-- The judge: index and name of the first broken rule. -/
def brokenRule (plan : Plan) (h : Trace) (e : Ev) : String :=
  if ¬ WellFormed plan h e then "malformed" else
  match e with
  | .start p sees =>
    if ¬ ∀ q ∈ plan.pkgs, q.id = p → DependencyOk q sees then "dependency"
    else if ¬ ∀ q ∈ plan.pkgs, q.id = p → OverlapOk plan h q sees then "overlap"
    else if ¬ ∀ q ∈ plan.pkgs, q.id = p → StopOk plan h q then "stop"
    else "width"
  | _ => "malformed"

def judgeFrom (plan : Plan) (h : Trace) : Trace → Option (Nat × String)
  | [] => none
  | e :: t => if StepOk plan h e then judgeFrom plan (h ++ [e]) t
      else some (h.length, brokenRule plan h e)

def judge (plan : Plan) (tr : Trace) : Option (Nat × String) := judgeFrom plan [] tr

/-- Packages listed after their dependencies, ids distinct. -/
def Ordered : List String → List Pkg → Prop
  | _, [] => True
  | done, p :: ps => (∀ d ∈ p.deps, d ∈ done) ∧ p.id ∉ done ∧ Ordered (done ++ [p.id]) ps

/-- The reference run: one package at a time, in order. -/
def sequentialFrom : List String → List Pkg → Trace
  | _, [] => []
  | done, p :: ps => .start p.id done :: .finish p.id true :: sequentialFrom (done ++ [p.id]) ps

def sequential (plan : Plan) : Trace := sequentialFrom [] plan.pkgs

end Sched
