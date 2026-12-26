import Lean.Data.Json
import Sched.Spec
namespace Sched
open Lean

instance : FromJson Pat where
  fromJson? j := do
    return { path := ← j.getObjValAs? (List String) "path", tree := ← j.getObjValAs? Bool "tree" }

instance : FromJson Pkg where
  fromJson? j := do
    return { id := ← j.getObjValAs? String "id", deps := ← j.getObjValAs? (List String) "deps",
             files := ← j.getObjValAs? (List Pat) "files" }

instance : FromJson Ev where
  fromJson? j := do
    match ← j.getObjValAs? String "ev" with
    | "start" => return .start (← j.getObjValAs? String "pkg") (← j.getObjValAs? (List String) "sees")
    | "finish" => return .finish (← j.getObjValAs? String "pkg") (← j.getObjValAs? Bool "ok")
    | "stop" => return .stop
    | other => throw s!"unknown ev: {other}"

structure Case where
  id : String
  plan : Plan
  events : Trace

instance : FromJson Case where
  fromJson? j := do
    let width ← j.getObjValAs? Nat "width"
    let pkgs ← j.getObjValAs? (List Pkg) "packages"
    return { id := ← j.getObjValAs? String "id", plan := { width, pkgs },
             events := ← j.getObjValAs? (List Ev) "events" }

def reply (line : String) : Json :=
  match (Json.parse line >>= fromJson? : Except String Case) with
  | .error e => Json.mkObj [("id", Json.null), ("ok", false), ("rule", "parse"), ("at", Json.null), ("detail", e)]
  | .ok c =>
    match judge c.plan c.events with
    | none => Json.mkObj [("id", c.id), ("ok", true), ("rule", Json.null), ("at", Json.null), ("detail", "")]
    | some (i, rule) => Json.mkObj [("id", c.id), ("ok", false), ("rule", rule), ("at", i), ("detail", "")]

end Sched
