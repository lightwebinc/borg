# Running a borg host

A borg host is an overlay host that loads the borg module, `module/` in
this repository, written to bcommon's engine-neutral contract
(`github.com/lightwebinc/bcommon/module`).
[overlay-engine](https://github.com/lightwebinc/overlay-engine) compiles it
in and mounts it when `OVERLAY_MODULES` names `borg`: one topic manager
`tm_borg_<name>_<suffix>` for each hall `BORG_HALLS` names, and the lookup
service `ls_borg` for all of them ([spec.md](spec.md) sections 10 and 11).

The TypeScript module under `host/` carries version 1 only and is frozen
with it; it does not admit version 2 objects.

The host must run with no broadcaster, and must not enable an unordered
synchronization of unspent outputs for `tm_borg_` topics. A host that
missed part of a hall is given it by ordered replay (below).

## Running the image

The overlay-engine image, `ghcr.io/lightwebinc/overlay-engine:<version>`,
is the host with the borg module compiled in. Run it by digest, with
`OVERLAY_MODULES=borg`, one `tm_borg_` topic per hall, and the module's
state directory under the image's volume:

```sh
docker volume create engine
docker run -d --name engine -p 8280:8280 -v engine:/var/lib/overlay-engine \
  -e OVERLAY_MODULES=borg \
  -e OVERLAY_TOPICS=tm_borg_example_qzxkvbmwtr \
  -e BORG_HALLS=example_qzxkvbmwtr \
  -e BORG_STATE_DIR=/var/lib/overlay-engine/borg \
  -e OVERLAY_CHAIN_TRACKER_URL=http://headers.example.com:8090 \
  ghcr.io/lightwebinc/overlay-engine:<version>
curl -s http://127.0.0.1:8280/readyz
```

The image's contract (its port, volume, healthcheck and the engine's own
settings) is overlay-engine's
[docs/container.md](https://github.com/lightwebinc/overlay-engine/blob/main/docs/container.md).
[QUICKSTART.md](../QUICKSTART.md) runs two such hosts in a compose project.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `BORG_HALLS` | required | the halls this host carries, a comma list. Every `tm_borg_` topic in `OVERLAY_TOPICS` must be one of them, or the module refuses to start |
| `BORG_STATE_DIR` | required | an absolute directory kept for the host's life (below) |
| `BORG_HEADERS_URL` | the host's own header source when it is an `http` or `https` URL | the header source admission checks proofs against |
| `BORG_RETENTION_DAYS` | 31 | how long a committed carrier is kept after it leaves the state (below). At least 31 |
| `BORG_MAX_BEEF` | 262144 | the host's BEEF bound, in bytes. At least 262144 |
| `BORG_JOURNAL_SYNC_MS` | 100 | the journal's group commit window: lines are written at once and fsynced together this often. 0 fsyncs each line before the admission completes. At most 60000 |
| `BORG_LISTEN`, `BORG_PAYEE_KEY`, `BORG_SESSIONS` ... `BORG_RESPONSE_BURST` | none / bcommon defaults | the terms route and its budgets, as [the host module](https://github.com/lightwebinc/bcommon/blob/main/docs/host-module.md) describes for `<APP>_` |
| `BORG_PRICES` | none | refused for every class: version 2 prices nothing (below) |

Version 1's `BORG_MAX_SWEEP_INPUTS` and `BORG_SPEND_TABLE` are gone:
version 2 has no sweeps, and the host keeps no spend table.

## Admission

A submission is admitted or refused on its own bytes and the host's
headers, nothing else. Every refusal is raised, so the engine records
nothing, and the same object is decided again when it is offered again.

**The BEEF.** Version 1 or 2 BEEF (not Atomic BEEF), at most `BORG_MAX_BEEF`
bytes. It carries exactly the transactions the subject needs, each whole
and once, and for each block one BUMP that is the union of those
transactions' minimal paths. Anything more or less is `beef`.

| Subject | Transactions carried besides the subject |
| --- | --- |
| first token (seq 0) | its chain tree |
| step | its parent |
| root step | its parent, and the anchor's transaction when that is not the parent |
| resume | its parent, whose anchor it spends |
| recovery | the root token whose recovery anchor it spends |
| carrier (grant, group, policy, wrap, page) | its funding tree |
| group record at `gseq` above 0 | its funding tree, its predecessor record and the predecessor's funding tree |

Every transaction but an unmined carrier is proven against the host's
headers. A transaction that must carry a proof and carries none is a
shape fault (`beef`), as is a carrier that carries one. Byte rules run
before proofs, so a malformed object is refused for its bytes even when
a proof it carries also fails.

**What is admitted.** A token admits output 0, and a root token also its
anchor (output 1) and recovery anchor (output 2). A carrier admits its
record output. Tokens are never spent by the host's view: it learns spends
only from tokens it admits.

**The readers' spend source.** A host keeps no spend source; the readers of
its halls do. The spend source must keep spent outputs for at least 1,008 blocks (the
recovery window) plus margin. A node with shorter retention makes
organizations older than its retention unreadable, and the reader fails
closed. Teranode's default `global_blockHeightRetention` is 288 blocks,
too short: set it to 2016 or more on a node borg reads.

**Refusals.** Each refusal carries a reason label, the record rules' labels
of the spec ([spec.md](spec.md), section 2 and each rule) and these of the host:

| Reason | Meaning | Final |
| --- | --- | --- |
| `beef` | the BEEF breaks its shape or bound, or a transaction that must carry a proof carries none | yes |
| `unmined` | a proof is carried but does not verify against the host's headers (they may not reach its block yet), or the header source did not answer | no |
| `not-borg` | the subject is not a borg token or carrier | yes |
| `wrong-hall` | the subject names a hall this topic is not | yes |
| `cap` | the funding outpoint already holds 8 uncommitted carriers with lower commitments | no |

A refusal that is not final can change with time or with what else
arrives; a client offers the object again later.

## The index

The index holds every admitted token, by organization `[hall, origin]`,
and every admitted carrier, by commitment (its txid). From them it reads,
at the canonical tip (`borgrec.Walk`):

| Thing | Statuses |
| --- | --- |
| organization | `live`, `halted`, `unverified` (spec section 7) |
| token | `path` (on the canonical path) or `voided` |
| set (`roll`, `policy`, `groups`, `index`) | `resolved` or `unresolved`; a step whose lists did not fold the set is listed as `inconsistent` for it |
| entry of a set | `current` (carrier held and counting), `mismatch` (held, disagrees with its entry), `missing` (not held) |
| group | `ok` or `group-mismatch`, with reports `custody-missing`, `custody-stale`, `shortened` |

### Retention and the cap

| What | Kept |
| --- | --- |
| tokens | forever, voided ones included |
| a named carrier: an entry of the state after its organization's tip names it, whatever the entry's status (`mismatch` included), or a group record so named names it as a wrap | while it is named, and at least `BORG_RETENTION_DAYS` after the last prune that saw it named |
| a carrier no prune saw named | 24 hours after it arrived |

When a set after the tip is unresolved, or the host lacks a token the fold
needs, every carrier a token of the organization adds (and the wraps of
those that are group records) counts as named: an unresolved view never
lets a committed carrier age out. A restore counts every committed
carrier as named at the restore.

The host refuses to evict a committed carrier (spec section 9.3): an
eviction the engine asks for is answered with an error and the carrier is
kept.

At most 8 uncommitted carriers are held per funding outpoint, the lowest
commitments. A new one with a lower commitment than the highest held
evicts that one (deleted from storage, even inside its 24 hours); a higher
one is refused `cap`. A carrier refused `cap` is admitted once a token
commits it.

## Questions and answers

`ls_borg` answers a BRC-24 lookup whose query is one JSON question.
A question has one spelling. It is one JSON object; each field name is
exactly as below, in lowercase, and appears at most once; every value is a
string except `limit`, an integer from 1 to the class's bound. Refused: an
unknown field, a field name in another case, a field given twice, a field
the class does not take (even empty), `null` or another type, `limit` 0,
and hexadecimal that is not lowercase. A field is absent or it is given:
an empty string is not absent. Every class names the
organization by `hall` and `origin` (the 36-byte outpoint the first token spends, 72 lowercase hex digits), but
`origins` and `token`. Every class is free.

| Class | Fields | Answer |
| --- | --- | --- |
| `org` | `hall`, `origin` | outputs: the tip token |
| `path` | `hall`, `origin`, `token` (default the first token), `limit` (at most 256) | outputs: tokens of the canonical path from `token` on; the last carries context `more` when the path goes on |
| `carrier` | `hall`, `origin`, `commitment` | outputs: the carrier |
| `group` | `hall`, `origin`, `group` | outputs: the group's records, one line |
| `set` | `hall`, `origin`, `set`, `token` (default the tip), `after`, `limit` (at most 1024) | freeform: the set after `token` (any held token of the organization, voided ones included): its status, its count and root (the folded state's when resolved, the token's declared ones when not, and when the host lacks a token the fold needs), and its entries after `after` with their statuses |
| `origins` | `hall`, `key` | freeform: the organizations in the hall whose canonical spine has had `key` as a root key, ascending |
| `token` | `hall`, `token` | outputs: the token with that txid if the host holds it in the hall, voided ones included, with context `origin`, `seq`, `height`, `kind` and `status` (`path` or `voided`). A reader folding on a voided base asks for it here |

Version 1's priced `history` classes are gone; the terms route still runs
when `BORG_LISTEN` is set, and a price for any class is refused.

## The state directory

`borg-v2.jsonl` is the journal: one JSON line per admitted token
(`token`), admitted carrier (`carrier`) and dropped carrier (`drop`), each
with the transaction and the time it was first seen. It is appended
before the admission completes (fsynced within `BORG_JOURNAL_SYNC_MS`),
never edited, and backed up with the database. A line of another kind
stops the host at start: a version 1 journal (`borg-rows.jsonl`) is not
read.

**Restore.** At start the module reads the journal, then the outputs the
host's storage holds, and rebuilds the index; answers after a restore are
the answers before it. Retention clocks restart at the restore, so a
restore can only lengthen what is kept.

**Failures.** A write cut short is cut back off the file, so the next line
starts on its own. A failed fsync closes the journal: every later
admission fails until the host restarts, because a later fsync that
succeeds proves nothing about the lines before it.

`payments.jsonl` and `unsettleable.jsonl` are the generic payee files of
the host module.

## Ordered replay

The lookup service is also a replayer (bcommon `module.Replayer`). For
each organization the host knows, it asks a sibling's `ls_borg`, in four
phases:

1. tokens: `path` pages from the first token the host lacks, each
   submitted with the transactions its rule needs, parents first; a first
   token's chain tree is read with its proof from the chain source;
2. voided: each token a held token names as its prev or base that the
   host lacks, by `token`, each after its parent: a resume or a recovery
   may fold on a voided token, and without it every set is unresolved;
3. carriers: each entry the host's state lacks, by `carrier`, a group
   record with its predecessor;
4. wraps named by committed group records.

Everything goes through the host's ordinary admission. Not replayed:
a voided token no held token names, carriers no entry names, an organization the host knows
nothing of, and an entry whose carrier the sibling does not hold either
(it stays `missing`, and is asked again on the next walk).

## Frozen with version 2

These are fixed by the vectors and do not change within version 2:

- the submission shapes in the table under "Admission", the group
  record's predecessor and its tree, and a root step's anchor carried only
  when it is not the parent;
- the question forms and fields, each with one spelling (above), `set` and `origins` answering freeform,
  `path` starting at the first token by default, and the page limits 256
  (`path`) and 1024 (`set`);
- the `token` class: any held token of the hall by txid, voided ones
  included, with its context;
- the cap of 8 uncommitted carriers per funding outpoint, a lower
  commitment evicting the highest, a higher one refused `cap`;
- retention counting a `mismatch` entry as committed;
- the status and report names under "The index".

## Metrics

| Metric | What |
| --- | --- |
| `borg_admitted_total{kind}`, `borg_admitted_repeats_total{kind}` | admitted, by token rule (`first`, `step`, `root-step`, `resume`, `recovery`) or carrier kind (`grant`, `group`, `policy`, `wrap`, `page`) |
| `borg_refused_total{reason}` | refusals, by the labels above |
| `borg_dropped_total{why}` | carriers dropped by the `cap` or by `retention` |
| `borg_halls`, `borg_tokens`, `borg_orgs`, `borg_carriers`, `borg_carriers_uncommitted` | what the index holds |
| `borg_journal_lines_total`, `borg_journal_wait_seconds_total`, `borg_journal_syncs_total{result}`, `borg_journal_sync_seconds_total` | the journal |
| `borg_sessions_evicted_total{why}` and the terms route's own | the terms route |

## Tests and vectors

`index/` and `module/` are tested against `testdata/vectors/refusal-v2.json`
(every refusal and every admitted step of one scenario),
`index-v2.json` (the index's report at each tip) and `query-v2.json`
(each question and its answer), generated by `go run ./cmd/vectors` and
checked by `-check`.
