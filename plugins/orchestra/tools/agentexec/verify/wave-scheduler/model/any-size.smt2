; The scheduler's rules keep P1, P2 and P4 for any number of packages: a state that satisfies the invariant still does after any one step.
; sched.qnt checks every order of events for three packages; this file says nothing about order, only that no step can break the rules.
; The Z3 solver reads this file. any_size.py beside it takes the same formulas through every state of two packages and a sample of
; three, as a second opinion. Labels as the interface tool-z3 wants them.
(set-logic ALL)
(declare-sort Pkg 0)
(declare-datatypes ((St 0)) (((pending) (chosen) (running) (finished) (integrated) (failed))))

; The plan: any set of packages, any dependencies, any shared paths.
(declare-fun dep (Pkg Pkg) Bool)   ; the first depends on the second
(declare-fun ov (Pkg Pkg) Bool)    ; they own a common path
(assert (forall ((p Pkg) (q Pkg)) (= (ov p q) (ov q p))))

; The state before a step, and after it (name ending in 1).
(declare-fun st (Pkg) St)
(declare-fun st1 (Pkg) St)
(declare-fun sees (Pkg Pkg) Bool)  ; the tree of the first holds the work of the second
(declare-fun sees1 (Pkg Pkg) Bool)
(declare-const stop Bool)
(declare-const stop1 Bool)
(declare-fun atStop (Pkg) Bool)    ; not pending when the stop was requested
(declare-fun atStop1 (Pkg) Bool)

(define-fun busy ((s St)) Bool (or (= s chosen) (= s running) (= s finished)))
(define-fun hasTree ((s St)) Bool (or (= s running) (= s finished) (= s integrated)))

; The invariant before the step ...
(define-fun inv () Bool (and
  (forall ((p Pkg) (q Pkg)) (=> (and (dep p q) (hasTree (st p))) (sees p q)))
  (forall ((p Pkg) (q Pkg)) (=> (and (dep p q) (= (st p) chosen)) (= (st q) integrated)))
  (forall ((p Pkg) (q Pkg)) (=> (and (ov p q) (not (= p q))) (not (and (busy (st p)) (busy (st q))))))
  (forall ((p Pkg) (q Pkg)) (=> (sees p q) (= (st q) integrated)))
  (forall ((p Pkg)) (=> (and stop (not (= (st p) pending))) (atStop p)))))
; ... and each part of it after the step.
(define-fun dependency1 () Bool (forall ((p Pkg) (q Pkg)) (=> (and (dep p q) (hasTree (st1 p))) (sees1 p q))))
(define-fun chosen1 () Bool (forall ((p Pkg) (q Pkg)) (=> (and (dep p q) (= (st1 p) chosen)) (= (st1 q) integrated))))
(define-fun overlap1 () Bool (forall ((p Pkg) (q Pkg)) (=> (and (ov p q) (not (= p q))) (not (and (busy (st1 p)) (busy (st1 q)))))))
(define-fun seesOnly1 () Bool (forall ((p Pkg) (q Pkg)) (=> (sees1 p q) (= (st1 q) integrated))))
(define-fun stopOnly1 () Bool (forall ((p Pkg)) (=> (and stop1 (not (= (st1 p) pending))) (atStop1 p))))

; The steps. x is the package a step is about, sel the packages the scheduler picks in one round.
(declare-const x Pkg)
(declare-fun sel (Pkg) Bool)
(declare-fun kept (Pkg) Bool)
(declare-const asksDeps Bool)      ; true in the design; a broken variant drops one rule
(declare-const asksOverlap Bool)
(declare-const asksStop Bool)
(define-fun sameSees () Bool (forall ((p Pkg) (q Pkg)) (= (sees1 p q) (sees p q))))
(define-fun sameStop () Bool (and (= stop1 stop) (forall ((p Pkg)) (= (atStop1 p) (atStop p)))))
(define-fun choose () Bool (and
  (=> asksStop (not stop))
  (exists ((p Pkg)) (sel p))
  (forall ((p Pkg)) (=> (sel p) (= (st p) pending)))
  (=> asksDeps (forall ((p Pkg) (q Pkg)) (=> (and (sel p) (dep p q)) (= (st q) integrated))))
  (=> asksOverlap (forall ((p Pkg) (q Pkg)) (=> (and (sel p) (ov p q) (not (= p q))) (not (or (busy (st q)) (sel q))))))
  (forall ((p Pkg)) (= (st1 p) (ite (sel p) chosen (st p))))
  sameSees sameStop))
(define-fun start () Bool (and
  (= (st x) chosen)
  (forall ((p Pkg)) (= (st1 p) (ite (= p x) running (st p))))
  (forall ((p Pkg) (q Pkg)) (= (sees1 p q) (ite (= p x) (= (st q) integrated) (sees p q))))
  sameStop))
(define-fun finish () Bool (and (= (st x) running) (forall ((p Pkg)) (= (st1 p) (ite (= p x) finished (st p)))) sameSees sameStop))
(define-fun fail () Bool (and (= (st x) running) (forall ((p Pkg)) (= (st1 p) (ite (= p x) failed (st p)))) sameSees sameStop))
(define-fun integrate () Bool (and (= (st x) finished) (forall ((p Pkg)) (= (st1 p) (ite (= p x) integrated (st p)))) sameSees sameStop))
(define-fun stopRequest () Bool (and
  (not stop) stop1
  (forall ((p Pkg)) (= (st1 p) (st p)))
  (forall ((p Pkg)) (= (atStop1 p) (not (= (st p) pending))))
  sameSees))
(define-fun newRun () Bool (and
  (not stop1)
  (forall ((p Pkg)) (= (st1 p)
    (ite (or (= (st p) chosen) (and (= (st p) running) (not (kept p)))) pending (ite (= (st p) running) finished (st p)))))
  (forall ((p Pkg)) (= (atStop1 p) (atStop p)))
  sameSees))
; A package that failed is handed back, or one that was widened while it ran goes back when it ends: from here on it starts like any other.
(define-fun handBack () Bool (and
  (or (= (st x) failed) (= (st x) running))
  (forall ((p Pkg)) (= (st1 p) (ite (= p x) pending (st p))))
  sameSees sameStop))
(define-fun step () Bool (or choose start finish fail integrate stopRequest newRun handBack))
(define-fun design () Bool (and asksDeps asksOverlap asksStop))

; Before the first step nothing has started: the invariant holds.
(push 1)
(echo "claim initialHolds")
(assert (forall ((p Pkg)) (= (st p) pending)))
(assert (forall ((p Pkg) (q Pkg)) (not (sees p q))))
(assert (not stop))
(assert (! (not inv) :named goal))
(check-sat)
(pop 1)

(push 1)
(echo "claim dependencyStays")
(assert (and inv design step))
(assert (! (not dependency1) :named goal))
(check-sat)
(pop 1)

(push 1)
(echo "claim chosenStays")
(assert (and inv design step))
(assert (! (not chosen1) :named goal))
(check-sat)
(pop 1)

(push 1)
(echo "claim overlapStays")
(assert (and inv design step))
(assert (! (not overlap1) :named goal))
(check-sat)
(pop 1)

(push 1)
(echo "claim seesStays")
(assert (and inv design step))
(assert (! (not seesOnly1) :named goal))
(check-sat)
(pop 1)

(push 1)
(echo "claim stopStays")
(assert (and inv design step))
(assert (! (not stopOnly1) :named goal))
(check-sat)
(pop 1)

; One rule dropped: the solver has to find the step that breaks the invariant.
(push 1)
(echo "broken ignoreDependency")
(assert (and inv (not asksDeps) asksOverlap asksStop step))
(assert (! (not (and dependency1 chosen1)) :named goal))
(check-sat)
(pop 1)

(push 1)
(echo "broken ignoreOverlap")
(assert (and inv asksDeps (not asksOverlap) asksStop step))
(assert (! (not overlap1) :named goal))
(check-sat)
(pop 1)

(push 1)
(echo "broken ignoreStop")
(assert (and inv asksDeps asksOverlap (not asksStop) step))
(assert (! (not stopOnly1) :named goal))
(check-sat)
(pop 1)

; Each step can happen at all.
(push 1) (echo "reach choose") (assert (and inv design choose)) (check-sat) (pop 1)
(push 1) (echo "reach start") (assert (and inv design start)) (check-sat) (pop 1)
(push 1) (echo "reach finish") (assert (and inv design finish)) (check-sat) (pop 1)
(push 1) (echo "reach fail") (assert (and inv design fail)) (check-sat) (pop 1)
(push 1) (echo "reach integrate") (assert (and inv design integrate)) (check-sat) (pop 1)
(push 1) (echo "reach stopRequest") (assert (and inv design stopRequest)) (check-sat) (pop 1)
(push 1) (echo "reach newRun") (assert (and inv design newRun)) (check-sat) (pop 1)
(push 1) (echo "reach handBack") (assert (and inv design handBack)) (check-sat) (pop 1)
