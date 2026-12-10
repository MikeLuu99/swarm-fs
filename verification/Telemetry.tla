------------------------------ MODULE Telemetry -------------------------------
CONSTANTS RequireView, CheckTaskGrants, RejectFixtures

Views == {"before", "after"}
Owners == {"self", "peer"}

VARIABLES work, queued, delivered, captured, admitted, current, reviewer,
          shown, readGrant, fixture, typed, dataset

vars == <<work, queued, delivered, captured, admitted, current, reviewer,
          shown, readGrant, fixture, typed, dataset>>

Init ==
    /\ work = "idle"
    /\ queued = FALSE /\ delivered = FALSE
    /\ captured = "none" /\ admitted = "none"
    /\ current = "before"
    /\ reviewer = FALSE
    /\ shown = {} /\ readGrant = {}
    /\ fixture \in BOOLEAN /\ typed \in BOOLEAN
    /\ dataset = FALSE

Dispatch ==
    /\ work = "idle"
    /\ work' = "running"
    /\ captured' = current
    /\ UNCHANGED <<queued, delivered, admitted, current, reviewer,
                   shown, readGrant, fixture, typed, dataset>>

\* Completion here means that the outcome has reached the durable spool.
Finish ==
    /\ work = "running"
    /\ work' = "finished"
    /\ queued' = TRUE
    /\ UNCHANGED <<delivered, captured, admitted, current, reviewer,
                   shown, readGrant, fixture, typed, dataset>>

Replay(ack) ==
    /\ queued
    /\ (~RequireView \/ current = captured)
    /\ delivered' = TRUE
    /\ admitted' = IF delivered THEN admitted ELSE current
    /\ queued' = ~ack
    /\ UNCHANGED <<work, captured, current, reviewer, shown, readGrant,
                   fixture, typed, dataset>>

Publish ==
    /\ current' \in Views
    /\ reviewer' \in BOOLEAN
    /\ UNCHANGED <<work, queued, delivered, captured, admitted,
                   shown, readGrant, fixture, typed, dataset>>

Task ==
    /\ readGrant' = IF reviewer THEN Owners ELSE {"self"}
    /\ shown' = IF CheckTaskGrants THEN readGrant' ELSE Owners
    /\ UNCHANGED <<work, queued, delivered, captured, admitted, current,
                   reviewer, fixture, typed, dataset>>

BuildDataset ==
    /\ delivered /\ typed
    /\ (~RejectFixtures \/ ~fixture)
    /\ dataset' = TRUE
    /\ UNCHANGED <<work, queued, delivered, captured, admitted, current,
                   reviewer, shown, readGrant, fixture, typed>>

Next ==
    \/ Dispatch
    \/ Finish
    \/ \E acknowledged \in BOOLEAN : Replay(acknowledged)
    \/ Publish
    \/ Task
    \/ BuildDataset

Spec == Init /\ [][Next]_vars

Recoverable == work = "finished" => queued \/ delivered
CaptureView == delivered => admitted = captured
TaskVisibility == shown \subseteq readGrant
TrainingProvenance == dataset => delivered /\ typed /\ ~fixture
================================================================================
