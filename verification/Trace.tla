-------------------------------- MODULE Trace --------------------------------
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS Attempts, Sources, TraceScope, Deduplicate, RequireOutcomes, RecheckGrants

Kinds == {"start", "result"}
Events == [attempt : Attempts, kind : Kinds, source : Sources]
Scopes == Sources \cup {TraceScope}

VARIABLES journal, active, sealed, grants, pendingRead, exported, admittedGrants
vars == <<journal, active, sealed, grants, pendingRead, exported, admittedGrants>>

Recorded == {journal[i] : i \in 1..Len(journal)}
Keys == {<<event.attempt, event.kind>> : event \in Recorded}
Started == {a \in Attempts : <<a, "start">> \in Keys}
Finished == {a \in Attempts : <<a, "result">> \in Keys}
Required == {TraceScope} \cup {event.source : event \in Recorded}

Init ==
    /\ journal = <<>>
    /\ active = TRUE
    /\ sealed = FALSE
    /\ grants = Scopes
    /\ pendingRead = FALSE
    /\ exported = FALSE
    /\ admittedGrants = {}

Record(event) ==
    /\ ~sealed
    /\ Len(journal) < 2 * Cardinality(Attempts) + 1
    /\ (\/ <<event.attempt, event.kind>> \notin Keys
        \/ ~Deduplicate /\ event \in Recorded)
    /\ (IF event.kind = "start" THEN active ELSE event.attempt \in Started)
    /\ journal' = Append(journal, event)
    /\ UNCHANGED <<active, sealed, grants, pendingRead, exported, admittedGrants>>

\* Identical delivery retries and rejected conflicts leave the sequence unchanged.
Interrupt ==
    /\ active /\ ~sealed
    /\ active' = FALSE
    /\ UNCHANGED <<journal, sealed, grants, pendingRead, exported, admittedGrants>>

Resume ==
    /\ ~active /\ ~sealed
    /\ active' = TRUE
    /\ UNCHANGED <<journal, sealed, grants, pendingRead, exported, admittedGrants>>

Complete ==
    /\ active /\ ~sealed
    /\ (~RequireOutcomes \/ Started \subseteq Finished)
    /\ sealed' = TRUE
    /\ UNCHANGED <<journal, active, grants, pendingRead, exported, admittedGrants>>

PublishGrants ==
    /\ grants' \in (SUBSET Scopes) \ {grants}
    /\ UNCHANGED <<journal, active, sealed, pendingRead, exported, admittedGrants>>

PrepareExport ==
    /\ sealed /\ ~pendingRead
    /\ Required \subseteq grants
    /\ pendingRead' = TRUE
    /\ UNCHANGED <<journal, active, sealed, grants, exported, admittedGrants>>

ReadExport ==
    /\ pendingRead
    /\ (~RecheckGrants \/ Required \subseteq grants)
    /\ pendingRead' = FALSE
    /\ exported' = TRUE
    /\ admittedGrants' = grants
    /\ UNCHANGED <<journal, active, sealed, grants>>

RejectExport ==
    /\ pendingRead
    /\ ~(Required \subseteq grants)
    /\ pendingRead' = FALSE
    /\ UNCHANGED <<journal, active, sealed, grants, exported, admittedGrants>>

Next ==
    \/ \E event \in Events : Record(event)
    \/ Interrupt
    \/ Resume
    \/ Complete
    \/ PublishGrants
    \/ PrepareExport
    \/ ReadExport
    \/ RejectExport

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ journal \in Seq(Events)
    /\ active \in BOOLEAN
    /\ sealed \in BOOLEAN
    /\ grants \subseteq Scopes
    /\ pendingRead \in BOOLEAN
    /\ exported \in BOOLEAN
    /\ admittedGrants \subseteq Scopes

UniqueEvents == Cardinality(Keys) = Len(journal)

ResultAfterStart ==
    \A i \in 1..Len(journal) :
        journal[i].kind = "result" =>
        \E j \in 1..(i - 1) :
            journal[j].kind = "start" /\ journal[j].attempt = journal[i].attempt

CompleteCoverage == sealed => Started \subseteq Finished

AuthorizedExport == exported => sealed /\ Required \subseteq admittedGrants

AppendOnly == [][Len(journal') >= Len(journal) /\
                 \A i \in 1..Len(journal) : journal'[i] = journal[i]]_vars

SealedHistory == [][sealed => sealed' /\ journal' = journal]_vars
=============================================================================
