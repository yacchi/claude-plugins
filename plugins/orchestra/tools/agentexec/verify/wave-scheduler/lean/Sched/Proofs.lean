import Sched.Spec
namespace Sched

theorem overlaps_iff (a b : Pat) : a.overlaps b = true ↔ ∃ f, a.Matches f ∧ b.Matches f := by
  obtain ⟨pa, ta⟩ := a
  obtain ⟨pb, tb⟩ := b
  cases ta <;> cases tb <;> simp [Pat.overlaps, Pat.Matches]
  constructor
  · rintro (h | h)
    · exact ⟨pb, h, List.prefix_refl _⟩
    · exact ⟨pa, List.prefix_refl _, h⟩
  · rintro ⟨f, h1, h2⟩
    exact List.prefix_or_prefix_of_prefix h1 h2

theorem judgeFrom_none (plan : Plan) (tr h0 : Trace) :
    judgeFrom plan h0 tr = none ↔ ∀ h e t, tr = h ++ e :: t → StepOk plan (h0 ++ h) e := by
  induction tr generalizing h0 with
  | nil => simp [judgeFrom]
  | cons x xs ih =>
    unfold judgeFrom
    split
    · rename_i hx
      rw [ih]
      constructor
      · intro H h e t heq
        cases h with
        | nil => simp at heq; obtain ⟨rfl, rfl⟩ := heq; simpa using hx
        | cons y ys =>
          simp at heq
          obtain ⟨rfl, rfl⟩ := heq
          have := H ys e t rfl
          simpa using this
      · intro H h e t heq
        have := H (x :: h) e t (by simp [heq])
        simpa using this
    · rename_i hx
      simp
      exact ⟨[], x, ⟨xs, by simp⟩, by simpa using hx⟩

theorem judge_iff (plan : Plan) (tr : Trace) : judge plan tr = none ↔ Permitted plan tr := by
  simpa [judge, Permitted] using judgeFrom_none plan tr []

/-- After a sequential prefix: exactly `done` was started, each of them finished well, no stop. -/
structure Settled (h : Trace) (done : List String) : Prop where
  started_iff : ∀ p, started h p = true ↔ p ∈ done
  finished_ok : ∀ p ∈ done, finishedOk h p = true
  no_stop : Ev.stop ∉ h
  finished_done : ∀ p, finished h p = true → p ∈ done

theorem finished_of_ok {h : Trace} {p : String} (hp : finishedOk h p = true) : finished h p = true := by
  simp [finishedOk] at hp
  simp [finished]
  exact ⟨_, hp, by simp⟩

theorem Settled.idle {h done} (S : Settled h done) (p : String) : inFlight h p = false := by
  unfold inFlight
  cases hs : started h p with
  | false => simp
  | true => simp [finished_of_ok (S.finished_ok p ((S.started_iff p).1 hs))]

theorem Settled.running_zero {h done} (S : Settled h done) (plan : Plan) : running plan h = 0 := by
  simp [running, S.idle]

theorem Settled.widthOk {h done} (S : Settled h done) (plan : Plan) : WidthOk plan h := by
  unfold WidthOk; rw [S.running_zero]; omega

theorem Settled.step {h done} (S : Settled h done) (p : String) (sees : List String) :
    Settled (h ++ [.start p sees, .finish p true]) (done ++ [p]) where
  started_iff q := by
    have := S.started_iff q
    simp [started] at this ⊢
    constructor
    · rintro (hq | hq)
      · exact Or.inl (this.1 hq)
      · exact Or.inr hq.symm
    · rintro (hq | hq)
      · exact Or.inl (this.2 hq)
      · exact Or.inr hq.symm
  finished_ok q hq := by
    simp at hq
    simp [finishedOk]
    rcases hq with hq | hq
    · have := S.finished_ok q hq
      simp [finishedOk] at this
      exact Or.inl this
    · exact Or.inr hq
  no_stop := by simpa using S.no_stop
  finished_done q hq := by
    simp [finished] at hq ⊢
    rcases hq with hq | hq
    · exact Or.inl (S.finished_done q (by simpa [finished] using hq))
    · exact Or.inr hq.symm

def Distinct (plan : Plan) : Prop := ∀ q ∈ plan.pkgs, ∀ r ∈ plan.pkgs, q.id = r.id → q = r

theorem sequentialFrom_ok (plan : Plan) (hd : Distinct plan) (ps : List Pkg) :
    ∀ (h : Trace) (done : List String), Settled h done → Ordered done ps → (∀ p ∈ ps, p ∈ plan.pkgs) →
      judgeFrom plan h (sequentialFrom done ps) = none := by
  induction ps with
  | nil => intros; simp [sequentialFrom, judgeFrom]
  | cons p ps ih =>
    intro h done S O hin
    obtain ⟨hdeps, hnew, hrest⟩ := O
    have hp : p ∈ plan.pkgs := hin p (by simp)
    have hns : started h p.id = false := by
      cases hs : started h p.id with
      | false => rfl
      | true => exact absurd ((S.started_iff _).1 hs) hnew
    have h1 : StepOk plan h (.start p.id done) := by
      refine ⟨⟨⟨p, hp, rfl⟩, hns, fun s hs => S.finished_ok s hs⟩, ?_⟩
      intro q hq hqp
      obtain rfl := hd q hq p hp hqp
      refine ⟨hdeps, ?_, ?_, S.widthOk plan⟩
      · intro r _ _ _ hr
        exact Or.inr ((S.started_iff _).1 hr)
      · intro j hj hstop
        exact absurd (List.mem_of_getElem? hstop) S.no_stop
    have h2 : StepOk plan (h ++ [.start p.id done]) (.finish p.id true) := by
      show inFlight _ _ = true
      have hnf : finished h p.id = false := by
        cases hf : finished h p.id with
        | false => rfl
        | true => exact absurd (S.finished_done _ hf) hnew
      simp [inFlight, started, finished] at *
      exact hnf
    unfold sequentialFrom
    unfold judgeFrom
    rw [ite_eq_left h1]
    unfold judgeFrom
    rw [ite_eq_left h2]
    have := ih (h ++ [.start p.id done, .finish p.id true]) (done ++ [p.id]) (S.step _ _) hrest
      (fun q hq => hin q (by simp [hq]))
    simpa using this

theorem sequential_permitted (plan : Plan) (hd : Distinct plan) (ho : Ordered [] plan.pkgs) :
    Permitted plan (sequential plan) := by
  rw [← judge_iff]
  exact sequentialFrom_ok plan hd plan.pkgs [] []
    ⟨by simp [started], by simp, by simp, by simp [finished]⟩ ho (fun _ h => h)

theorem sequentialFrom_complete (ps : List Pkg) :
    ∀ done, ∀ p ∈ ps, finishedOk (sequentialFrom done ps) p.id = true := by
  induction ps with
  | nil => simp
  | cons q qs ih =>
    intro done p hp
    simp [finishedOk, sequentialFrom] at hp ⊢
    rcases hp with rfl | hp
    · exact Or.inl rfl
    · have := ih (done ++ [q.id]) p hp
      simp [finishedOk] at this
      exact Or.inr this

/-- Not contradictory: every ordered plan has a permitted run that finishes every package. -/
theorem consistent (plan : Plan) (hd : Distinct plan) (ho : Ordered [] plan.pkgs) :
    ∃ tr, Permitted plan tr ∧ ∀ p ∈ plan.pkgs, finishedOk tr p.id = true :=
  ⟨sequential plan, sequential_permitted plan hd ho, sequentialFrom_complete plan.pkgs []⟩

/-- The entry that owns exactly the file `s`. -/
def lit (s : String) : Pat := ⟨[s], false⟩
/-- Two packages: `A` owns the file a, `B` owns `fb`. -/
def two (width : Nat) (deps : List String) (fb : String) : Plan :=
  ⟨width, [⟨"A", [], [lit "a"]⟩, ⟨"B", deps, [lit fb]⟩]⟩

/-- Not vacuous: each rule rejects some otherwise well-formed run, by its own name. -/
theorem nonvacuous :
    judge (two 0 ["A"] "b") [.start "A" [], .start "B" []] = some (1, "dependency") ∧
    judge (two 0 [] "a") [.start "A" [], .start "B" []] = some (1, "overlap") ∧
    judge (two 0 ["A"] "b") [.start "A" [], .stop, .finish "A" true, .start "B" ["A"]] = some (3, "stop") ∧
    judge (two 1 [] "b") [.start "A" [], .start "B" []] = some (1, "width") := by
  decide

end Sched
