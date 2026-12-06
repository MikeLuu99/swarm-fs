---------------------------- MODULE Publish ----------------------------
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS Actors, Files, MaxVersions, CheckExpected, CheckGrant
VARIABLES bytes, history, drafts, grants
vars == <<bytes, history, drafts, grants>>

NoDraft == {}
Bodies == {0, 1}
Draft == [file : Files, expected : 0..MaxVersions, body : Bodies]
Entry == [actor : Actors, before : 0..MaxVersions, version : 1..MaxVersions,
          body : Bodies, authorized : BOOLEAN]

Init ==
  /\ bytes = [file \in Files |-> <<>>]
  /\ history = [file \in Files |-> <<>>]
  /\ drafts = [actor \in Actors |-> NoDraft]
  /\ grants = Actors \X Files

TypeOK ==
  /\ bytes \in [Files -> Seq(Bodies)]
  /\ history \in [Files -> Seq(Entry)]
  /\ drafts \in [Actors -> SUBSET Draft]
  /\ grants \subseteq Actors \X Files

Stage(actor, file, expected, body) ==
  /\ drafts[actor] = NoDraft
  /\ expected <= Len(history[file])
  /\ drafts' = [drafts EXCEPT ![actor] = {[file |-> file, expected |-> expected, body |-> body]}]
  /\ UNCHANGED <<bytes, history, grants>>

ChangeGrant(actor, file) ==
  LET pair == <<actor, file>> IN
    /\ grants' = IF pair \in grants THEN grants \ {pair} ELSE grants \cup {pair}
    /\ UNCHANGED <<bytes, history, drafts>>

Commit(actor) ==
  /\ drafts[actor] # NoDraft
  /\ LET d == CHOOSE item \in drafts[actor] : TRUE
         file == d.file
         h == history[file]
         authorized == <<actor, file>> \in grants
     IN /\ (~CheckGrant \/ authorized)
        /\ Len(h) < MaxVersions
        /\ d.expected < MaxVersions
        /\ (~CheckExpected \/ d.expected = Len(h))
        /\ history' = [history EXCEPT ![file] =
             Append(@, [actor |-> actor, before |-> d.expected, version |-> d.expected + 1,
                        body |-> d.body, authorized |-> authorized])]
        /\ bytes' = [bytes EXCEPT ![file] = Append(@, d.body)]
  /\ drafts' = [drafts EXCEPT ![actor] = NoDraft]
  /\ UNCHANGED grants

\* A stale request may match its own earlier event. Replay and rejection
\* both finish the request without installing another artifact.
FinishWithoutCommit(actor) ==
  /\ drafts[actor] # NoDraft
  /\ LET d == CHOOSE item \in drafts[actor] : TRUE IN
       \/ <<actor, d.file>> \notin grants
       \/ d.expected # Len(history[d.file])
       \/ Len(history[d.file]) = MaxVersions
  /\ drafts' = [drafts EXCEPT ![actor] = NoDraft]
  /\ UNCHANGED <<bytes, history, grants>>

Next ==
  \/ \E actor \in Actors, file \in Files, expected \in 0..MaxVersions, body \in Bodies :
       Stage(actor, file, expected, body)
  \/ \E actor \in Actors, file \in Files : ChangeGrant(actor, file)
  \/ \E actor \in Actors : Commit(actor) \/ FinishWithoutCommit(actor)

Spec == Init /\ [][Next]_vars

VersionChain ==
  \A file \in Files :
    \A n \in 1..Len(history[file]) :
      /\ history[file][n].version = n
      /\ history[file][n].before = n - 1

AuthorizedAtCommit ==
  \A file \in Files : \A n \in 1..Len(history[file]) : history[file][n].authorized

ContentMatchesHistory ==
  \A file \in Files :
    /\ Len(bytes[file]) = Len(history[file])
    /\ \A n \in 1..Len(bytes[file]) : bytes[file][n] = history[file][n].body

=============================================================================
