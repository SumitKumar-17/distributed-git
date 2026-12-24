------------------------------ MODULE Halyard ------------------------------
(***************************************************************************)
(* Abstract model of the Halyard WAL-on-object-storage protocol (see       *)
(* docs/protocol.md, docs/design-decisions.md D1-D15).                     *)
(*                                                                         *)
(* Object store: one mutable key (the index) with single-key CAS, every    *)
(* other key write-once and content-deterministic.  Clients stage then     *)
(* publish; compactors merge adjacent pointers with one CAS; a collector   *)
(* deletes unreferenced objects after a retention window; replicas apply   *)
(* pointers in order and may rebuild.  Crashes and lost acknowledgements   *)
(* are modelled.  Ghost variable hist is the linearised publication order. *)
(*                                                                         *)
(* The CONSTANTS CasOn, CheckOn, AdjOn, CompactRefs, GcUnsafe are mutation *)
(* switches.  RetSafe, GcSnapshot, Win, AckAlready select the assumptions  *)
(* and weak spots discussed in docs/formal-verification.md.  FreshKeys and *)
(* Deadline select the garbage collection fix: every attempt (client       *)
(* retry, compaction plan) writes keys no other attempt writes, and an     *)
(* attempt past its publish deadline may no longer publish.                *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    Refs,          \* set of ref names
    NV,            \* values are 1..NV, 0 means absent
    NP,            \* number of logical pushes (started in index order)
    NC,            \* number of compactors
    NR,            \* number of replicas
    MaxK,          \* highest entry id suffix a push may use (retries with new id)
    MaxCmp,        \* bound on compaction plans started
    MaxGC,         \* bound on collector scans started
    Win,           \* recent_ids window (implementation: 256)
    CasOn,         \* FALSE: mutant, index write ignores the version precondition
    CheckOn,       \* FALSE: mutant, old ref values are not validated
    AdjOn,         \* FALSE: mutant, compaction CAS skips the adjacency check
    CompactRefs,   \* "keep" | "dropIdx" | "dropEntry" (mutants)
    GcUnsafe,      \* TRUE: mutant, collector may delete referenced objects
    RetSafe,       \* TRUE: retention exceeds staged-to-publish time
    GcSnapshot,    \* TRUE: collector deletes from a stale scan (as the code does)
    AckAlready,    \* TRUE: node.Push alreadyApplied path acks when ref == new
    FreshKeys,     \* TRUE: a retry or a new compaction plan writes new keys
    Deadline,      \* TRUE: an attempt past its deadline may only crash
    MaxA           \* extra attempts per push under FreshKeys (at most 1)

VARIABLES idx, objs, hist, ps, started, cps, nCmp, gc, nGC, reps

vars == <<idx, objs, hist, ps, started, cps, nCmp, gc, nGC, reps>>

Pushes == 1..NP
Comps  == 1..NC
Reps   == 1..NR
Vals0  == 0..NV
ZeroRefs == [r \in Refs |-> 0]

(* ---- keys ------------------------------------------------------------- *)
\* Keys are <<kind, a, b, attempt>>.  The attempt is always 0 unless FreshKeys.
PackK(p, a)     == <<"pk", p, 0, a>>
EntK(p, k, a)   == <<"e", p, k, a>>
CPackK(f, t, n) == <<"cpk", f, t, n>>
CEntK(f, t, n)  == <<"ce", f, t, n>>
PackOf(key)  == IF key[1] = "e" THEN PackK(key[2], key[4])
                ELSE CPackK(key[2], key[3], key[4])
IsEntry(key) == key[1] \in {"e", "ce"}
\* All attempts of one entry id are one id.
SameId(a, b) == a = b \/ (a[1] = "e" /\ b[1] = "e" /\ a[2] = b[2] /\ a[3] = b[3])

(* ---- ghost history and replay ------------------------------------------ *)
RECURSIVE ReplayTo(_, _)
ReplayTo(h, n) ==
    IF n = 0 THEN ZeroRefs
    ELSE LET s == ReplayTo(h, n - 1)
         IN [s EXCEPT ![h[n].ref] = h[n].new]

Referenced(ix, key) == \E i \in 1..Len(ix.ents) : ix.ents[i].key = key
Protected(ix, key)  == \E i \in 1..Len(ix.ents) :
                          ix.ents[i].key = key \/ PackOf(ix.ents[i].key) = key
HasId(ix, key) == (\E i \in 1..Len(ix.ents) : SameId(ix.ents[i].key, key))
                  \/ \E i \in 1..Len(ix.recent) : SameId(ix.recent[i], key)
TrimRecent(s) == IF Len(s) > Win THEN SubSeq(s, Len(s) - Win + 1, Len(s)) ELSE s

(* Content of a compaction entry: absolute ref state at its range end. *)
EntryRefsAfter(key) ==
    IF CompactRefs = "dropEntry" THEN ZeroRefs ELSE ReplayTo(hist, key[3])

(* ---- initial state ----------------------------------------------------- *)
NoPush == [st |-> "idle", ref |-> CHOOSE r \in Refs : TRUE, old |-> 0, new |-> 0,
           k |-> 0, a |-> 0, exp |-> FALSE, obs |-> [ver |-> 0, last |-> 0, front |-> 0, ents |-> <<>>,
                              refs |-> ZeroRefs, recent |-> <<>>], way |-> "none"]
NoCmp  == [st |-> "idle", grp |-> <<>>, pi |-> 0, from |-> 0, to |-> 0,
           at |-> 0, exp |-> FALSE]
NoRep  == [applied |-> 0, refs |-> ZeroRefs, has |-> FALSE, snap |-> <<>>]

Init ==
    /\ idx = [ver |-> 0, last |-> 0, front |-> 0, ents |-> <<>>,
              refs |-> ZeroRefs, recent |-> <<>>]
    /\ objs = {} /\ hist = <<>>
    /\ ps = [p \in Pushes |-> NoPush] /\ started = 0
    /\ cps = [c \in Comps |-> NoCmp] /\ nCmp = 0
    /\ gc = [st |-> "idle", dE |-> {}, dP |-> {}] /\ nGC = 0
    /\ reps = [r \in Reps |-> NoRep]

\* A re-put of an object cancels a pending collector deletion of that key when
\* the collector deletes conditionally (GcSnapshot = FALSE).
Reput(key) == IF GcSnapshot THEN gc
              ELSE [gc EXCEPT !.dE = @ \ {key}, !.dP = @ \ {key}]

(* ---- clients ------------------------------------------------------------ *)
Start(p) ==
    /\ ps[p].st = "idle"
    /\ IF p = 1 THEN TRUE ELSE ps[p - 1].st /= "idle"   \* symmetry reduction: start in order
    /\ \E r \in Refs, o \in Vals0, n \in Vals0 :
         /\ o /= n
         /\ ps' = [ps EXCEPT ![p] = [NoPush EXCEPT !.st = "begin", !.ref = r,
                                      !.old = o, !.new = n]]
    /\ started' = started + 1
    /\ UNCHANGED <<idx, objs, hist, cps, nCmp, gc, nGC, reps>>

\* Past its publish deadline a client can only crash (Deadline).
Live(p) == ~(Deadline /\ ps[p].exp)

UpPack(p) ==
    /\ ps[p].st = "begin"
    /\ objs' = objs \cup {PackK(p, ps[p].a)}
    /\ gc' = Reput(PackK(p, ps[p].a))
    /\ ps' = [ps EXCEPT ![p].st = "packed"]
    /\ UNCHANGED <<idx, hist, started, cps, nCmp, nGC, reps>>

UpEntry(p) ==
    /\ ps[p].st = "packed" /\ Live(p)
    /\ objs' = objs \cup {EntK(p, ps[p].k, ps[p].a)}
    /\ gc' = Reput(EntK(p, ps[p].k, ps[p].a))
    /\ ps' = [ps EXCEPT ![p].st = "staged"]
    /\ UNCHANGED <<idx, hist, started, cps, nCmp, nGC, reps>>

ReadIdx(p) ==
    /\ ps[p].st = "staged" /\ Live(p)
    /\ LET e == EntK(p, ps[p].k, ps[p].a) IN
       \/ /\ HasId(idx, e)                                 \* Duplicate
          /\ ps' = [ps EXCEPT ![p].st = "published", ![p].way = "dup"]
       \/ /\ ~HasId(idx, e) /\ CheckOn /\ idx.refs[ps[p].ref] /= ps[p].old
          \* alreadyApplied compares Have with New literally, so a delete
          \* (New = zero sha) never matches an absent ref (Have = "").
          /\ IF AckAlready /\ ps[p].new /= 0 /\ idx.refs[ps[p].ref] = ps[p].new
               THEN ps' = [ps EXCEPT ![p].st = "published", ![p].way = "already"]
               ELSE ps' = [ps EXCEPT ![p].st = "rejected"]
       \/ /\ ~HasId(idx, e)
          /\ (~CheckOn \/ idx.refs[ps[p].ref] = ps[p].old)
          /\ ps' = [ps EXCEPT ![p].st = "read", ![p].obs = idx]
    /\ UNCHANGED <<idx, objs, hist, started, cps, nCmp, gc, nGC, reps>>

PubIdx(ob, p) ==
    LET q == ps[p] IN
    [ob EXCEPT !.ver = idx.ver + 1, !.last = ob.last + 1,
       !.ents = Append(ob.ents, [from |-> ob.last + 1, to |-> ob.last + 1,
                                 key |-> EntK(p, q.k, q.a)]),
       !.refs[q.ref] = q.new,
       !.recent = TrimRecent(Append(ob.recent, EntK(p, q.k, q.a)))]

Cas(p) ==
    /\ ps[p].st = "read" /\ Live(p)
    /\ \/ /\ (~CasOn \/ idx.ver = ps[p].obs.ver)
          /\ idx' = PubIdx(ps[p].obs, p)
          /\ hist' = Append(hist, [p |-> p, k |-> ps[p].k, ref |-> ps[p].ref,
                                   old |-> ps[p].old, new |-> ps[p].new])
          /\ ps' = [ps EXCEPT ![p].st = "published", ![p].way = "cas",
                             ![p].obs = NoPush.obs]
       \/ /\ CasOn /\ idx.ver /= ps[p].obs.ver                \* precondition failed
          /\ ps' = [ps EXCEPT ![p].st = "staged", ![p].obs = NoPush.obs]
          /\ UNCHANGED <<idx, hist>>
    /\ UNCHANGED <<objs, started, cps, nCmp, gc, nGC, reps>>

Ack(p) ==
    /\ ps[p].st = "published"
    /\ ps' = [ps EXCEPT ![p].st = "acked"]
    /\ UNCHANGED <<idx, objs, hist, started, cps, nCmp, gc, nGC, reps>>

\* A crash after any step, or a lost acknowledgement, leaves the client unsure.
Crash(p) ==
    /\ ps[p].st \in {"begin", "packed", "staged", "read", "published"}
    /\ ps' = [ps EXCEPT ![p].st = "unknown", ![p].obs = NoPush.obs, ![p].exp = FALSE]
    /\ UNCHANGED <<idx, objs, hist, started, cps, nCmp, gc, nGC, reps>>

\* The publish deadline passes for an attempt that holds staged objects.
Expire(p) ==
    /\ Deadline /\ ~ps[p].exp /\ ps[p].st \in {"packed", "staged", "read"}
    /\ ps' = [ps EXCEPT ![p].exp = TRUE]
    /\ UNCHANGED <<idx, objs, hist, started, cps, nCmp, gc, nGC, reps>>

NextAttempt(p) == IF FreshKeys THEN ps[p].a + 1 ELSE ps[p].a

RetrySame(p) ==
    /\ ps[p].st = "unknown" /\ (~FreshKeys \/ NextAttempt(p) <= MaxA)
    /\ ps' = [ps EXCEPT ![p].st = "begin", ![p].way = "none", ![p].a = NextAttempt(p)]
    /\ UNCHANGED <<idx, objs, hist, started, cps, nCmp, gc, nGC, reps>>

RetryNew(p) ==
    /\ ps[p].st = "unknown" /\ ps[p].k < MaxK
    /\ (~FreshKeys \/ NextAttempt(p) <= MaxA)
    /\ ps' = [ps EXCEPT ![p].st = "begin", ![p].k = @ + 1, ![p].way = "none",
                         ![p].a = NextAttempt(p)]
    /\ UNCHANGED <<idx, objs, hist, started, cps, nCmp, gc, nGC, reps>>

(* ---- compactors ---------------------------------------------------------- *)
CPlan(c) ==
    /\ cps[c].st = "idle" /\ nCmp < MaxCmp
    /\ \E i \in 1..Len(idx.ents), j \in 1..Len(idx.ents) :
         /\ j > i
         /\ \A q \in 1..j : idx.ents[q].key \in objs       \* refsThrough must load them
         /\ cps' = [cps EXCEPT ![c] = [st |-> "planned", pi |-> i,
                       grp |-> SubSeq(idx.ents, i, j) , from |-> idx.ents[i].from,
                       to |-> idx.ents[j].to,
                       at |-> IF FreshKeys THEN nCmp % 2 ELSE 0, exp |-> FALSE]]
    /\ nCmp' = nCmp + 1
    /\ UNCHANGED <<idx, objs, hist, ps, started, gc, nGC, reps>>

CLive(c) == ~(Deadline /\ cps[c].exp)

CPack(c) ==
    /\ cps[c].st = "planned" /\ CLive(c)
    /\ objs' = objs \cup {CPackK(cps[c].from, cps[c].to, cps[c].at)}
    /\ gc' = Reput(CPackK(cps[c].from, cps[c].to, cps[c].at))
    /\ cps' = [cps EXCEPT ![c].st = "cpacked"]
    /\ UNCHANGED <<idx, hist, ps, started, nCmp, nGC, reps>>

CEnt(c) ==
    /\ cps[c].st = "cpacked" /\ CLive(c)
    /\ objs' = objs \cup {CEntK(cps[c].from, cps[c].to, cps[c].at)}
    /\ gc' = Reput(CEntK(cps[c].from, cps[c].to, cps[c].at))
    /\ cps' = [cps EXCEPT ![c].st = "cstaged"]
    /\ UNCHANGED <<idx, hist, ps, started, nCmp, nGC, reps>>

GrpKeys(c) == [q \in 1..Len(cps[c].grp) |-> cps[c].grp[q].key]
FindPos(c) == IF \E k \in 1..Len(idx.ents) : idx.ents[k].key = cps[c].grp[1].key
                THEN CHOOSE k \in 1..Len(idx.ents) : idx.ents[k].key = cps[c].grp[1].key
                ELSE 0
MergedPtr(c) == [from |-> cps[c].from, to |-> cps[c].to,
                 key |-> CEntK(cps[c].from, cps[c].to, cps[c].at)]
Replace(c, pos) ==
    LET n == Len(cps[c].grp)
        pre == IF pos > 1 THEN SubSeq(idx.ents, 1, pos - 1) ELSE <<>>
        suf == IF pos + n <= Len(idx.ents)
                 THEN SubSeq(idx.ents, pos + n, Len(idx.ents)) ELSE <<>>
    IN [idx EXCEPT !.ver = @ + 1, !.ents = pre \o <<MergedPtr(c)>> \o suf,
                   !.front = IF cps[c].to > @ THEN cps[c].to ELSE @,
                   !.refs = IF CompactRefs = "dropIdx" THEN ZeroRefs ELSE @]

CCas(c) ==
    /\ cps[c].st = "cstaged" /\ CLive(c)
    /\ LET pos == IF AdjOn THEN FindPos(c) ELSE cps[c].pi
           n   == Len(cps[c].grp)
           okAdj == /\ pos >= 1 /\ pos + n - 1 <= Len(idx.ents)
                    /\ \A q \in 1..n : idx.ents[pos + q - 1].key = cps[c].grp[q].key
           ok == IF AdjOn THEN okAdj ELSE (pos >= 1 /\ pos + n - 1 <= Len(idx.ents))
       IN IF ok THEN idx' = Replace(c, pos) ELSE idx' = idx
    /\ cps' = [cps EXCEPT ![c] = NoCmp]
    /\ UNCHANGED <<objs, hist, ps, started, nCmp, gc, nGC, reps>>

CCrash(c) ==
    /\ cps[c].st /= "idle"
    /\ cps' = [cps EXCEPT ![c] = NoCmp]
    /\ UNCHANGED <<idx, objs, hist, ps, started, nCmp, gc, nGC, reps>>

CExpire(c) ==
    /\ Deadline /\ ~cps[c].exp /\ cps[c].st \in {"cpacked", "cstaged"}
    /\ cps' = [cps EXCEPT ![c].exp = TRUE]
    /\ UNCHANGED <<idx, objs, hist, ps, started, nCmp, gc, nGC, reps>>

(* ---- collector ------------------------------------------------------------ *)
\* The key belongs to an attempt that may still publish.  With skipExp, an
\* attempt past its deadline does not count: it can only crash.
InFlight(key, skipExp) ==
    \/ /\ key[1] = "pk"
       /\ ps[key[2]].st \in {"packed", "staged", "read"} /\ ps[key[2]].a = key[4]
       /\ ~(skipExp /\ ps[key[2]].exp)
    \/ /\ key[1] = "cpk"
       /\ \E c \in Comps : cps[c].st \in {"cpacked", "cstaged"}
                           /\ cps[c].from = key[2] /\ cps[c].to = key[3]
                           /\ cps[c].at = key[4] /\ ~(skipExp /\ cps[c].exp)
    \/ /\ key[1] = "e"
       /\ ps[key[2]].st \in {"staged", "read"} /\ ps[key[2]].k = key[3]
       /\ ps[key[2]].a = key[4] /\ ~(skipExp /\ ps[key[2]].exp)
    \/ /\ key[1] = "ce"
       /\ \E c \in Comps : cps[c].st = "cstaged"
                           /\ cps[c].from = key[2] /\ cps[c].to = key[3]
                           /\ cps[c].at = key[4] /\ ~(skipExp /\ cps[c].exp)

\* May the collector treat the key as past its retention window?
RetentionOK(k) == IF RetSafe THEN ~InFlight(k, FALSE)
                  ELSE IF Deadline THEN ~InFlight(k, TRUE) ELSE TRUE

LiveEntries == {idx.ents[i].key : i \in 1..Len(idx.ents)}
LiveReadable == \A k \in LiveEntries : k \in objs
EntryObjs == {k \in objs : IsEntry(k)}

\* Objects whose retention window may have elapsed at scan time: unprotected by
\* the index and, under the retention assumption, not owned by a live attempt.
Eligible == {k \in objs : ~Protected(idx, k) /\ RetentionOK(k)}

\* The scan lists the objects (X is the nondeterministic set of those older than
\* the retention window) and fixes what the run will delete.  Entries are
\* candidates when expired; packs when an expired entry referenced them and no
\* live or unexpired entry does (the code derives pack age from entry age).
GScan ==
    /\ gc.st = "idle" /\ nGC < MaxGC /\ LiveReadable
    /\ \E X \in SUBSET Eligible :
         LET orphE == {k \in EntryObjs : k \notin LiveEntries /\ k \in X}
             retE  == {k \in EntryObjs : k \notin LiveEntries /\ k \notin X}
             livePk == {PackOf(k) : k \in LiveEntries}
             cand == {PackOf(k) : k \in orphE} \ (livePk \cup {PackOf(k) : k \in retE})
             \* FreshKeys: an expired pack that no entry object names (its
             \* client died after the pack upload) is collected on its own stamp.
             orphP == {k \in X : ~IsEntry(k) /\ k \notin livePk
                                 /\ ~\E e \in EntryObjs : PackOf(e) = k}
         IN gc' = [st |-> "scanned", dE |-> orphE,
                   dP |-> (IF GcSnapshot THEN cand \cap objs ELSE cand \cap objs \cap X)
                          \cup (IF FreshKeys THEN orphP ELSE {})]
    /\ nGC' = nGC + 1
    /\ UNCHANGED <<idx, objs, hist, ps, started, cps, nCmp, reps>>

GDelE(k) ==
    /\ gc.st = "scanned" /\ k \in gc.dE
    /\ (GcSnapshot \/ ~Referenced(idx, k))
    /\ objs' = objs \ {k}
    /\ gc' = [gc EXCEPT !.dE = @ \ {k}]
    /\ UNCHANGED <<idx, hist, ps, started, cps, nCmp, nGC, reps>>

GDelP(k) ==
    /\ gc.st = "scanned" /\ gc.dE = {} /\ k \in gc.dP
    /\ (GcSnapshot \/ (~Protected(idx, k) /\ ~\E e \in EntryObjs : PackOf(e) = k))
    /\ objs' = objs \ {k}
    /\ gc' = [gc EXCEPT !.dP = @ \ {k}]
    /\ UNCHANGED <<idx, hist, ps, started, cps, nCmp, nGC, reps>>

GEnd ==
    /\ gc.st = "scanned"
    /\ gc' = [st |-> "idle", dE |-> {}, dP |-> {}]
    /\ UNCHANGED <<idx, objs, hist, ps, started, cps, nCmp, nGC, reps>>

\* Mutant: the collector deletes any object, referenced or not.
GDelAny(k) ==
    /\ GcUnsafe /\ k \in objs
    /\ objs' = objs \ {k}
    /\ UNCHANGED <<idx, hist, ps, started, cps, nCmp, gc, nGC, reps>>

(* ---- replicas ------------------------------------------------------------- *)
RRead(r) ==
    /\ ~reps[r].has /\ idx.last > reps[r].applied
    /\ reps' = [reps EXCEPT ![r].has = TRUE, ![r].snap = idx.ents]
    /\ UNCHANGED <<idx, objs, hist, ps, started, cps, nCmp, gc, nGC>>

Todo(r) == {i \in 1..Len(reps[r].snap) : reps[r].snap[i].to > reps[r].applied}

RApply(r) ==
    /\ reps[r].has
    /\ IF Todo(r) = {}
         THEN reps' = [reps EXCEPT ![r].has = FALSE, ![r].snap = <<>>]
         ELSE LET i == CHOOSE x \in Todo(r) : \A y \in Todo(r) : x <= y
                  ptr == reps[r].snap[i]
              IN IF ptr.from > reps[r].applied + 1
                   THEN reps' = [reps EXCEPT ![r] = NoRep]              \* gap: rebuild
                   ELSE IF ~(ptr.key \in objs /\ PackOf(ptr.key) \in objs)
                     THEN reps' = [reps EXCEPT ![r].has = FALSE, ![r].snap = <<>>]
                     ELSE reps' = [reps EXCEPT ![r].applied = ptr.to,
                            ![r].refs = IF ptr.key[1] = "ce"
                                          THEN EntryRefsAfter(ptr.key)
                                          ELSE [@ EXCEPT ![ps[ptr.key[2]].ref] = ps[ptr.key[2]].new]]
    /\ UNCHANGED <<idx, objs, hist, ps, started, cps, nCmp, gc, nGC>>

RRebuild(r) ==
    /\ reps[r] /= NoRep
    /\ reps' = [reps EXCEPT ![r] = NoRep]
    /\ UNCHANGED <<idx, objs, hist, ps, started, cps, nCmp, gc, nGC>>

(* ---- spec ----------------------------------------------------------------- *)
Next ==
    \/ \E p \in Pushes : Start(p) \/ UpPack(p) \/ UpEntry(p) \/ ReadIdx(p) \/ Cas(p)
                         \/ Ack(p) \/ Crash(p) \/ RetrySame(p) \/ RetryNew(p)
                         \/ Expire(p)
    \/ \E c \in Comps : CPlan(c) \/ CPack(c) \/ CEnt(c) \/ CCas(c) \/ CCrash(c)
                         \/ CExpire(c)
    \/ \E k \in objs : GDelE(k) \/ GDelP(k) \/ GDelAny(k)
    \/ GScan \/ GEnd
    \/ \E r \in Reps : RRead(r) \/ RApply(r) \/ RRebuild(r)

Spec == Init /\ [][Next]_vars

(* ---- invariants ----------------------------------------------------------- *)
IdxT(ix) == /\ ix.ver \in Nat /\ ix.last \in Nat /\ ix.front \in Nat
            /\ ix.refs \in [Refs -> Vals0]
            /\ \A i \in 1..Len(ix.ents) : ix.ents[i].from \in Nat /\ ix.ents[i].to \in Nat
            /\ Len(ix.recent) <= Win

TypeOK ==
    /\ IdxT(idx)
    /\ started \in 0..NP /\ nCmp \in 0..MaxCmp /\ nGC \in 0..MaxGC
    /\ \A p \in Pushes : ps[p].st \in {"idle", "begin", "packed", "staged", "read",
              "published", "acked", "rejected", "unknown"}
                         /\ ps[p].ref \in Refs /\ ps[p].k \in 0..MaxK
                         /\ ps[p].a \in 0..MaxA /\ ps[p].exp \in BOOLEAN
    /\ \A r \in Reps : reps[r].refs \in [Refs -> Vals0] /\ reps[r].applied \in Nat
    /\ gc.st \in {"idle", "scanned"}
    /\ \A i \in 1..Len(hist) : hist[i].ref \in Refs

\* Refs in the index equal the replay of the published log.
RefsEqReplay == /\ Len(hist) = idx.last
                /\ idx.refs = ReplayTo(hist, Len(hist))

\* Pointers tile [1, last_seq] without gaps or overlaps.
Tiling ==
    /\ (idx.ents = <<>> => idx.last = 0)
    /\ (idx.ents /= <<>> =>
          /\ idx.ents[1].from = 1
          /\ idx.ents[Len(idx.ents)].to = idx.last)
    /\ \A i \in 1..Len(idx.ents) :
          /\ idx.ents[i].from <= idx.ents[i].to
          /\ (i > 1 => idx.ents[i].from = idx.ents[i - 1].to + 1)
          /\ (idx.ents[i].key[1] = "e" => idx.ents[i].from = idx.ents[i].to)

\* Frontier is the highest seq covered by a compaction pointer.
CmpTos == {idx.ents[i].to : i \in {j \in 1..Len(idx.ents) : idx.ents[j].key[1] = "ce"}}
FrontierOK ==
    idx.front = IF CmpTos = {} THEN 0
                ELSE CHOOSE m \in CmpTos : \A x \in CmpTos : x <= m

\* No lost update: each published push validated its expected old value
\* against the state produced by everything linearised before it.
NoLostUpdate ==
    \A i \in 1..Len(hist) : hist[i].old = ReplayTo(hist, i - 1)[hist[i].ref]

\* An acknowledged (or about to be acknowledged) push is in the published log.
AckedNotLost ==
    \A p \in Pushes :
       ps[p].st \in {"published", "acked"} =>
         /\ ps[p].way \in {"cas", "dup"} =>
              \E i \in 1..idx.last : i <= Len(hist) /\ hist[i].p = p
         /\ ps[p].way = "already" =>
              \E i \in 1..Len(hist) : hist[i].ref = ps[p].ref /\ hist[i].new = ps[p].new

\* A replica state is always the replay of a prefix of the published history.
ReplicasPrefix ==
    \A r \in Reps : /\ reps[r].applied <= Len(hist)
                    /\ reps[r].refs = ReplayTo(hist, reps[r].applied)

\* The index never points at a missing entry or pack.
NoDangling == \A i \in 1..Len(idx.ents) :
                 idx.ents[i].key \in objs /\ PackOf(idx.ents[i].key) \in objs

\* Idempotence per entry id: one id is never published twice.
IdemPerId == \A i, j \in 1..Len(hist) :
               (hist[i].p = hist[j].p /\ hist[i].k = hist[j].k) => i = j

\* Informational: one logical push is never applied twice (even across ids).
OncePerPush == \A i, j \in 1..Len(hist) : hist[i].p = hist[j].p => i = j

\* Action property: the collector never deletes what the index protects.
GcNeverDeletesProtected ==
    [][\A k \in objs \ objs' : ~Protected(idx, k)]_vars
=============================================================================
