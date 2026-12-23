--------------------------- MODULE Experiment ---------------------------
EXTENDS Naturals, Sequences

CONSTANTS Workers, Payloads, MaxVersions, CheckDigest
VARIABLES bodies, local, drafts, versions
vars == <<bodies, local, drafts, versions>>

Empty == {}
Blob == [key : Payloads, bytes : Payloads]
Transfer == [blob : Blob, expected : 0..MaxVersions]
Init ==
  /\ bodies = {}
  /\ local = [worker \in Workers |-> Empty]
  /\ drafts = [worker \in Workers |-> Empty]
  /\ versions = <<>>

TypeOK ==
  /\ bodies \subseteq Blob
  /\ local \in [Workers -> SUBSET Blob]
  /\ drafts \in [Workers -> SUBSET Transfer]
  /\ versions \in Seq(Blob)

Upload(worker, blob, expect) ==
  /\ drafts[worker] = Empty
  /\ expect <= Len(versions)
  /\ drafts' = [drafts EXCEPT ![worker] = {[blob |-> blob, expected |-> expect]}]
  /\ UNCHANGED <<bodies, local, versions>>

InstallBlob(worker) ==
  /\ drafts[worker] # Empty
  /\ LET d == CHOOSE d \in drafts[worker] : TRUE IN
       /\ (~CheckDigest \/ d.blob.key = d.blob.bytes)
       /\ bodies' = bodies \cup {d.blob}
  /\ UNCHANGED <<local, drafts, versions>>

Save(worker) ==
  /\ drafts[worker] # Empty
  /\ Len(versions) < MaxVersions
  /\ LET d == CHOOSE d \in drafts[worker] : TRUE IN
       /\ d.blob \in bodies
       /\ d.expected = Len(versions)
       /\ versions' = Append(versions, d.blob)
  /\ drafts' = [drafts EXCEPT ![worker] = Empty]
  /\ UNCHANGED <<bodies, local>>

Disconnect(worker) ==
  /\ drafts[worker] # Empty
  /\ drafts' = [drafts EXCEPT ![worker] = Empty]
  /\ UNCHANGED <<bodies, local, versions>>

\* A worker may stage a manifest input or restore a selected version. The
\* transfer can return arbitrary bytes. An existing destination is preserved.
Stage(worker, blob) ==
  /\ local[worker] = Empty
  /\ (~CheckDigest \/ blob.key = blob.bytes)
  /\ local' = [local EXCEPT ![worker] = {blob}]
  /\ UNCHANGED <<bodies, drafts, versions>>

Restart(worker) ==
  /\ local' = [local EXCEPT ![worker] = Empty]
  /\ UNCHANGED <<bodies, drafts, versions>>

Next ==
  \/ \E worker \in Workers, blob \in Blob, expect \in 0..MaxVersions : Upload(worker, blob, expect)
  \/ \E worker \in Workers : InstallBlob(worker) \/ Save(worker) \/ Disconnect(worker) \/ Restart(worker)
  \/ \E worker \in Workers, blob \in Blob : Stage(worker, blob)

Spec == Init /\ [][Next]_vars

CheckpointBytes ==
  \A n \in 1..Len(versions) : versions[n] \in bodies /\ versions[n].key = versions[n].bytes
VerifiedLocal ==
  \A worker \in Workers : \A blob \in local[worker] : blob.key = blob.bytes

=============================================================================
