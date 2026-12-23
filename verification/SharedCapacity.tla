--------------------------- MODULE SharedCapacity ---------------------------
EXTENDS Naturals
CONSTANTS GlobalCap, GroupCap, CheckGroup
Groups == {"first", "second"}
VARIABLE counts

Total == counts["first"] + counts["second"]
Init == counts = [g \in Groups |-> 0]
Admit(g) == /\ Total < GlobalCap
            /\ (~CheckGroup \/ GroupCap = 0 \/ counts[g] < GroupCap)
            /\ counts' = [counts EXCEPT ![g] = @ + 1]
Release(g) == /\ counts[g] > 0
              /\ counts' = [counts EXCEPT ![g] = @ - 1]
Next == \E g \in Groups : Admit(g) \/ Release(g)
Spec == Init /\ [][Next]_counts
WithinGlobalCap == Total <= GlobalCap
WithinGroupCap == GroupCap = 0 \/ \A g \in Groups : counts[g] <= GroupCap
=============================================================================
