---------------------------- MODULE RunRetention ----------------------------
CONSTANT ProtectActive
VARIABLES active, expired, present, owned, enabled
vars == <<active, expired, present, owned, enabled>>

Init == /\ active \in BOOLEAN /\ expired \in BOOLEAN
        /\ owned \in BOOLEAN /\ enabled \in BOOLEAN
        /\ present = TRUE

Finish == /\ active /\ active' = FALSE
          /\ UNCHANGED <<expired, present, owned, enabled>>
Age == /\ ~expired /\ expired' = TRUE
       /\ UNCHANGED <<active, present, owned, enabled>>
Sweep == /\ enabled /\ present /\ owned /\ expired
         /\ (~ProtectActive \/ ~active)
         /\ present' = FALSE
         /\ UNCHANGED <<active, expired, owned, enabled>>
Idle == UNCHANGED vars
Spec == Init /\ [][Finish \/ Age \/ Sweep \/ Idle]_vars
RunPreserved == active => present
RemovalAuthorized == ~present => (owned /\ expired /\ enabled)
=============================================================================
