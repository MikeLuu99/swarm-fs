------------------------------ MODULE RBAC ------------------------------
EXTENDS Naturals, Sequences
CONSTANT RecheckRequests

Agents == {"alice", "bob"}
Dirs == {"front", "back", "shared", "hidden"}
Kinds == {"read", "write", "rename", "link"}
SessionIDs == 1..2

RoleRights ==
    [frontEditor |-> {<<"front", "read">>, <<"front", "write">>},
     frontReader |-> {<<"front", "read">>},
     backEditor  |-> {<<"back", "read">>, <<"back", "write">>},
     sharedReader |-> {<<"shared", "read">>},
     sharedEditor |-> {<<"shared", "read">>, <<"shared", "write">>}]

Assignments ==
    [alice |-> <<{"frontEditor", "sharedEditor"}, {"frontReader", "sharedReader"}, {},
                 {"frontEditor", "sharedEditor"}>>,
     bob   |-> <<{"frontReader", "backEditor"}, {"sharedEditor"}, {}>>]

Revision(agent, version) == Assignments[agent][version]

Rights(agent, version) ==
    UNION {RoleRights[role] : role \in Revision(agent, version)}

VARIABLES current, session, effect
vars == <<current, session, effect>>
Closed(id) == [phase |-> "closed", version |-> 0, id |-> id]
NoEffect == [actor |-> "alice", op |-> "none", source |-> "hidden",
             target |-> "hidden", admittedVersion |-> 0, currentVersion |-> 0,
             requestID |-> 0, workerID |-> 0]

Init ==
    /\ current = [a \in Agents |-> 1]
    /\ session = [a \in Agents |-> Closed(0)]
    /\ effect = NoEffect

Publish(a) ==
    /\ current[a] < Len(Assignments[a])
    /\ current' = [current EXCEPT ![a] = @ + 1]
    /\ UNCHANGED <<session, effect>>

Login(a) ==
    /\ session[a].phase = "closed"
    /\ session[a].id + 1 \in SessionIDs
    /\ Revision(a, current[a]) # {}
    /\ session' = [session EXCEPT ![a] =
                       [phase |-> "login", version |-> current[a], id |-> @.id + 1]]
    /\ UNCHANGED <<current, effect>>

Admit(a) ==
    /\ session[a].phase = "login"
    /\ Revision(a, session[a].version) = Revision(a, current[a])
    /\ session' = [session EXCEPT ![a].phase = "active"]
    /\ UNCHANGED <<current, effect>>

Close(a) ==
    /\ session[a].phase # "closed"
    /\ session' = [session EXCEPT ![a] = Closed(@.id)]
    /\ UNCHANGED <<current, effect>>

StaleWorker(a) ==
    /\ session[a].phase = "active"
    /\ Revision(a, session[a].version) # Revision(a, current[a])

Watch(a) == StaleWorker(a) /\ Close(a)

CanOperate(rights, kind, src, dst) ==
    CASE kind = "read"  -> <<src, "read">> \in rights
      [] kind = "write" -> <<src, "write">> \in rights
      [] kind = "rename" -> src = dst /\ <<src, "write">> \in rights
      [] kind = "link" -> src = dst /\ <<dst, "write">> \in rights
                          /\ <<src, "read">> \in rights

Perform(a, id, kind, src, dst) ==
    /\ session[a].phase = "active"
    /\ id = session[a].id
    /\ ~RecheckRequests \/ Revision(a, session[a].version) = Revision(a, current[a])
    /\ kind \in {"read", "write"} => src = dst
    /\ CanOperate(Rights(a, session[a].version), kind, src, dst)
    /\ effect' = [actor |-> a, op |-> kind, source |-> src, target |-> dst,
                  admittedVersion |-> session[a].version,
                  currentVersion |-> current[a],
                  requestID |-> id, workerID |-> session[a].id]
    /\ UNCHANGED <<current, session>>

Next ==
    \E a \in Agents :
        \/ Publish(a)
        \/ Login(a)
        \/ Admit(a)
        \/ Close(a)
        \/ Watch(a)
        \/ \E id \in SessionIDs, op \in Kinds, src, dst \in Dirs :
               Perform(a, id, op, src, dst)

Spec == Init /\ [][Next]_vars /\ \A a \in Agents : WF_vars(Watch(a))

\* The footprint of a successful operation, including both endpoints.
Required(e) ==
    CASE e.op = "read" -> {<<e.source, "read">>}
      [] e.op = "write" -> {<<e.source, "write">>}
      [] e.op = "rename" -> {<<e.source, "write">>, <<e.target, "write">>}
      [] e.op = "link" -> {<<e.source, "read">>, <<e.target, "write">>}

WithinSnapshot ==
    IF effect.op = "none" THEN TRUE
    ELSE Required(effect) \subseteq Rights(effect.actor, effect.admittedVersion)

SameGrantForRenameAndLink ==
    IF effect.op = "none" THEN TRUE
    ELSE effect.op \in {"rename", "link"} => effect.source = effect.target

FreshAdmission ==
    [][\A a \in Agents :
         (session[a].phase # "active" /\ session'[a].phase = "active")
            => Revision(a, session'[a].version) = Revision(a, current[a])]_vars

\* Restoring the same policy can restore a revision, never a closed connection.
NoSessionReuse ==
    [][\A a \in Agents :
         (session[a].phase = "closed" /\ session'[a].phase # "closed")
            => session'[a].id > session[a].id]_vars

OnlyLiveConnection ==
    effect.op = "none" \/ effect.requestID = effect.workerID

EventuallyCurrentOrClosed ==
    \A a \in Agents : StaleWorker(a) ~> ~StaleWorker(a)

\* Policy at packet admission. The model treats admission as an atomic step.
WithinCurrentPolicy ==
    IF effect.op = "none" THEN TRUE
    ELSE Required(effect) \subseteq Rights(effect.actor, effect.currentVersion)

=========================================================================
