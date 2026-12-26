# The wave scheduler's contract

The scheduler decides which packages of a plan start, and when. It lives in `plugins/orchestra/tools/agentexec/internal/wave/` (`plan/` and `runner/`).

## Must hold
- P1 Dependency: a package starts only from a tree that holds the work of every package it depends on.
- P2 Overlap: two packages that own a common path never run together, and the later one starts from the earlier one's work.
- P4 Stop: after a stop request nothing starts that was not already chosen.
- P5 Width: never more than max_in_flight packages run.
- P6 Progress: every run ends, and one that was not stopped leaves behind only packages whose dependency failed.
- P7 Order: among packages that may start, a higher `prio` goes first, then the longest chain of dependents, then plan order.

## What blocks a package
- A dependency in the plan that is not integrated yet: the package waits.
- A dependency that is failed, needs or blocked, also further up the chain: the package is blocked. A dependency that is not a package of the plan blocks nothing.
- A path it owns is also owned by a package in flight, or by one chosen in the same round: it waits. In flight means implementing, verifying, fixing or ready (finished, not yet integrated).
- No free slot: the width minus the packages in flight.
- A stop request.

## Everything else
Behaviour that this file does not name must not change.
