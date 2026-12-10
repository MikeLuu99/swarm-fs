------------------------------- MODULE RunDiff -------------------------------
EXTENDS FiniteSets

CONSTANT CheckSources

Manifests == {"from manifest", "to manifest"}
Sources == {"from source", "to source"}
Resources == Manifests \cup Sources

VARIABLES grants, required, admitted, fenced, reported
vars == <<grants, required, admitted, fenced, reported>>

\* One comparison may select an addition, deletion, modification, or no input.
Init ==
    /\ grants \in SUBSET Resources
    /\ required \in SUBSET Sources
    /\ admitted = {}
    /\ fenced = FALSE
    /\ reported = FALSE

ReadManifest(resource) ==
    /\ ~fenced /\ ~reported
    /\ resource \in grants \cap Manifests
    /\ admitted' = admitted \cup {resource}
    /\ UNCHANGED <<grants, required, fenced, reported>>

StatSource(resource) ==
    /\ ~fenced /\ ~reported
    /\ Manifests \subseteq admitted
    /\ resource \in grants \cap required
    /\ admitted' = admitted \cup {resource}
    /\ UNCHANGED <<grants, required, fenced, reported>>

Publish ==
    /\ ~fenced /\ ~reported
    /\ grants' \in (SUBSET Resources) \ {grants}
    /\ fenced' = TRUE
    /\ UNCHANGED <<required, admitted, reported>>

\* Formatting may finish after a policy change if every request already passed.
Report ==
    /\ ~reported
    /\ Manifests \subseteq admitted
    /\ (IF CheckSources THEN required \subseteq admitted
         ELSE required = {} \/ required \cap admitted # {})
    /\ reported' = TRUE
    /\ UNCHANGED <<grants, required, admitted, fenced>>

Next ==
    \/ \E resource \in Manifests : ReadManifest(resource)
    \/ \E resource \in Sources : StatSource(resource)
    \/ Publish
    \/ Report
    \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ grants \in SUBSET Resources
    /\ required \in SUBSET Sources
    /\ admitted \subseteq Manifests \cup required
    /\ fenced \in BOOLEAN
    /\ reported \in BOOLEAN

AuthorizedDiff == reported => (Manifests \cup required) \subseteq admitted
=============================================================================
