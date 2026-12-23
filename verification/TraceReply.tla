----------------------------- MODULE TraceReply ------------------------------
EXTENDS Naturals
CONSTANT RequireCommitBeforeReply

VARIABLES actual, reply, delivery, recorded, gatewayOptIn, runOptIn
vars == <<actual, reply, delivery, recorded, gatewayOptIn, runOptIn>>
TraceEnabled == gatewayOptIn /\ runOptIn

Init == /\ actual = "pending" /\ reply = "pending"
        /\ delivery = "idle" /\ recorded = 0
        /\ gatewayOptIn \in BOOLEAN /\ runOptIn \in BOOLEAN

\* A full handoff may drop the observation, independent of the actual result.
Complete(result, room) ==
    /\ actual = "pending"
    /\ actual' = result
    /\ delivery' = IF TraceEnabled THEN (IF room THEN "queued" ELSE "dropped") ELSE "idle"
    /\ UNCHANGED <<reply, recorded, gatewayOptIn, runOptIn>>

Reply ==
    /\ actual # "pending" /\ reply = "pending"
    /\ (~TraceEnabled \/ ~RequireCommitBeforeReply \/ recorded = 2)
    /\ reply' = actual
    /\ UNCHANGED <<actual, delivery, recorded, gatewayOptIn, runOptIn>>

\* The remote writer commits both records together. A lost acknowledgement
\* retains the queued observation and its replay cannot append another pair.
Upload(ack) ==
    /\ delivery = "queued"
    /\ recorded' = 2
    /\ delivery' = IF ack THEN "delivered" ELSE "queued"
    /\ UNCHANGED <<actual, reply, gatewayOptIn, runOptIn>>

Idle == reply # "pending" /\ UNCHANGED vars

Next ==
    \/ \E result \in {"ok", "error"}, room \in BOOLEAN : Complete(result, room)
    \/ Reply
    \/ \E ack \in BOOLEAN : Upload(ack)
    \/ Idle
Spec == Init /\ [][Next]_vars

ReplyIndependent == (actual # "pending" /\ reply = "pending") => ENABLED Reply
ReplyPreservesOutcome == reply # "pending" => reply = actual
AtomicPair == recorded \in {0, 2}
NoObservationWithoutOptIn == ~TraceEnabled => (delivery = "idle" /\ recorded = 0)
=============================================================================
