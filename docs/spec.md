# borg: the organization contract, version 2

This is the normative text of borg's records, scripts and rules. The Go
package `borgrec` implements it and generates the vectors under
`testdata/vectors` (the `-v2` files), which pin it byte for byte.
[frozen.md](frozen.md) lists what freezes at first publish.

Version 2 replaces version 1 whole. No host admits both: every record's
magic carries its version, and a version 1 record is refused `magic`.

**Status.** The contract (this document, `borgrec`, the vectors), the host
module, the reader, enforcement and the `borg` command in this module are
all version 2 ([host.md](host.md), [usage.md](usage.md),
[packages.md](packages.md)). The TypeScript host under `host/` carries
version 1 only.

The key words MUST, MUST NOT, SHOULD and MAY are used as in RFC 2119.

## 1. The design in one page

- An organization is **one chain** of mined tokens. Each token carries the
  organization record. There is no second chain for groups.
- Everything else (a membership grant, a policy record, a group record, a
  wrap, an index page) is a record on an unmined **carrier**. A carrier
  counts only while a token's set commits it. Nothing is revoked by
  spending an output: to take a carrier away, a token removes its entry.
- The **root** key owns the chain. It may name up to 8 **signers**, each
  with a list of `borg/` permissions written in the record itself. A signer
  changes the sets its permissions cover and nothing else. Whether a
  signer's token is well formed is decided from the token and its parent
  alone.
- Root tokens are linked by an **anchor** only the root can spend. The
  chain of root tokens is the **spine**; steps hang off the latest root
  token. The root gets past a signer by spending the anchor.
- A **recovery** key can do one thing: hand the chain to a root of its
  choosing, and undo root tokens under 1,008 blocks old while doing so.
- An organization is named `[hall, origin]`: its hall and the outpoint its
  first token spent. A key does not name an organization.

## 2. Conventions

- **CBOR.** Every record is one CBOR map in the core deterministic encoding
  of RFC 8949 section 4.2.1, written and read by bcommon's `cbor` package,
  which enforces it on encode and on decode. The subset is unsigned and
  negative integers, byte strings, UTF-8 text strings, arrays, maps, `false`,
  `true` and `null`; tags, floats, indefinite lengths and nesting deeper than
  16 are refused. One value has exactly one encoding a reader accepts.
- **Record keys.** A record's top-level keys are unsigned integers, at most
  64 of them. A key this version defines is checked as its table says, and
  is always present unless its row says optional. A key above the last defined one is unknown: a reader MUST
  preserve it verbatim when it re-encodes and MUST otherwise ignore it. In
  the organization record only the root's token adds, changes or drops an
  unknown key; a step keeps the parent's unknown keys byte for byte
  (section 6.2), so a signer cannot write a field a later version reads.
- **Hashes.** SHA-256 unless stated. A txid or commitment inside a record is
  in hash byte order (the order SHA-256d produces).
- **Outpoints.** An outpoint inside a record or a hash is 36 bytes: the txid
  in hash byte order, then the output index as four bytes little endian. It
  is the outpoint as a transaction input serializes it.
- **Keys.** An identity key is a compressed secp256k1 point: 33 bytes, prefix
  `0x02` or `0x03`, an x-coordinate below the field prime, and a point on the
  curve. A reader MUST refuse any other byte string. The **anyone key** is
  BRC-43's anyone counterparty, the generator point (private key 1); it is
  never a root, a recovery key, a signer, an issuer, a member or a recipient.
- **Derived keys.** `derive(K, id)` is the BRC-42 child of the identity key
  `K` under protocol `[1, "borg organisation"]`, key id `id`, counterparty
  anyone. Anyone computes it from `K`; only `K`'s wallet signs under it. The
  key ids are `org`, `anchor`, `recover`, `carrier`, `chain` and `custody`.
- **Lists** of keys, commitments and entries in a record are strictly
  ascending by their bytes, so one set has one encoding.
- **Signatures** in a record or a locking script are strict DER with a low S
  value: the bytes MUST equal the one canonical serialization of `(r, s)`.
- **Time.** Times are Unix seconds on the writer's clock, from 1 to
  253402300799. They are claims. A host never admits or refuses by a time.
- **Refusals.** Every refusal has a fixed reason label, given in `code`
  style where a rule states it. A record that breaks several rules is
  refused for the first in this order: `too-large` (the encoded length),
  `cbor`, `too-large` (more than 64 keys), `key-type`, `magic`, then each
  defined key in ascending order (`missing`, `type`, then the key's own
  rule), then the rules across fields.

## 3. The organization record

Magic `boo` `0x02`. It is the second field of a token output (section 5).

| Key | Field | Type and bounds | Rule |
| --- | --- | --- | --- |
| 0 | `magic` | bytes(4) | `62 6f 6f 02` |
| 1 | `hall` | text | the hall grammar (section 15); `hall` |
| 2 | `org` | key | the root key; `identity` |
| 3 | `seq` | uint, 0 to 2^53 - 1 | 0 for the first token, then the parent's plus 1 |
| 4 | `prev` | bytes(32) | the parent token's txid; zero exactly at `seq` 0 |
| 5 | `base` | bytes(32) | the token whose state this token's lists apply to; zero exactly at `seq` 0; equals `prev` in a step |
| 6 | `name` | text, 1 to 64 bytes | display name; `name` |
| 7 | `opaque` | bool | grants carry no public reveal (section 10) |
| 8 | `created` | uint | a claim |
| 9 | `signers` | array of 0 to 8 `[key, permissions]` | ascending by key, keys unique. `permissions`: 0 to 8 texts, ascending, unique, each a permission of the grammar (section 13.2) under the service `borg` and at most 80 bytes; `signers`, `permission` |
| 10 | `quorum` | uint | 0 when there are no signers, else 1 to the number of signers; `signers` |
| 11 | `by` | array of uint, ascending, unique | who signed: `[0]` the root; `[255]` the recovery key; otherwise positions 1 to 8 among the parent's signers; `signers` |
| 12 | `recovery` | key or `null` | the recovery key (section 8) |
| 13 | `roll` | a set field | the grants |
| 14 | `policy` | a set field | the policy records |
| 15 | `groups` | a set field | the group records |
| 16 | `index` | a set field | the index pages |
| 17 | `origin` | bytes(36) | the outpoint the `seq` 0 token's first input spends; every later token repeats it |

The encoded record is at most **16,384 bytes**. That bound and the list
bounds are separate rules, and both apply: one list of 64 entries fits
beside the largest signer list, but every list at 64 does not. A change
that does not fit one record spans several tokens; each is a whole token
with its own fold.

Across fields, in this order:

1. `signers`: the quorum is 0 with no signers, else 1 to their number;
2. `identity`: the recovery key is not the root key, nor the root's custody
   key (section 11.5);
3. `signers`: no signer is the root key, the recovery key or the root's
   custody key (section 11.5);
4. `chain`: `prev` is zero exactly at `seq` 0, and so is `base`;
5. at `seq` 0: `signers` unless `by` is `[0]`; `count` unless every set's
   `remove` is empty and its `count` is the length of its `add`; `set`
   unless every set's `root` is the root of its `add` list;
6. `chain`: a token whose `by` is neither `[0]` nor `[255]` has `base` equal
   to `prev`.

A **root token** is one whose `by` is `[0]` or `[255]`. Every other token
is a **step**.

## 4. Sets

### 4.1 The set field and the entry

A **set field** is the array `[count, root, add, remove]`:

| Part | Type | Rule |
| --- | --- | --- |
| `count` | uint | the number of entries after this token: 0 to 65,536; the index 0 to 4,096 |
| `root` | bytes(32) | the set's root after this token |
| `add`, `remove` | arrays of 0 to 64 entries | ascending by commitment; no commitment in both |

An **entry** is `[commitment, qualifier]`: a carrier's commitment (its txid,
32 bytes, hash byte order) and a byte string that says, in the token, what
the carrier is:

| Set | Qualifier | Bytes |
| --- | --- | --- |
| `roll` | the grant's `issuer` | 33 |
| `policy` | the record's `kind` as one byte, then its `role` | 2 to 65 |
| `groups` | the group identifier, then the record's epoch as 4 bytes big endian | 20 |
| `index` | empty | 0 |

A malformed set field is refused `set`, a qualifier that is not its set's
`qualifier`. A commitment is in a set at most once.

The **root** is the RFC 6962 Merkle tree hash over the entries in ascending
order of commitment, each leaf datum `commitment || qualifier` (bcommon
`commit.RootOfBytes`). The empty set's root is SHA-256 of nothing.

The qualifier lets authority be decided from tokens alone: a token says
which role, which group or whose grant it changes, and nobody fetches a
carrier to judge the token. A carrier whose own fields do not give its
entry's qualifier, or which names another organization, is **ineffective**:
readers ignore it and an index marks it `mismatch` (`qualifier-v2.json`).

### 4.2 The state after a token

**Folding** a set field onto a state is: remove each entry of `remove`, add
each entry of `add`. The fold **holds** when every removed entry was present
with the same qualifier, no added commitment was present, and the result has
exactly the field's `count` and `root`.

- At `seq` 0 each set is its `add` list, and a first token whose `count`
  or `root` says otherwise is refused (section 3).
- **A step's lists must reproduce its root.** For each set, the state after
  a step is the fold onto the state after its parent when the fold holds.
  Otherwise the step changes nothing in that set. Each set is judged alone.
  A step whose `count` or `root` is not what its lists produce is still a
  well-formed step, with empty lists as much as with wrong ones: it is
  mined, it is the tip, and it changes nothing in that set. An index MUST
  mark such a token **inconsistent**, per set, wherever it lists the token,
  so that a figure nobody can reach from the entries is never shown as the
  set's.
- **A root token's sets are what it says.** The state of a set after a root
  token is the entries that hash to the root and count it declares. The
  lists are how a host comes to hold those entries: the fold onto the state
  after `base`. When that fold does not hold, hosts hold no entries that
  pass the test and the set is **unresolved**: readers fail closed for that
  set.
- An unresolved set stays unresolved through steps. It is mended by a later
  root token whose `base` names a token after which the set is resolved and
  whose fold holds.
- `base` names a token of this chain that the host admitted: one with the
  same `hall` and `origin`, on the path or voided. A `base` that is not
  such a token gives no state to fold onto: every set is unresolved after
  that token, and after every token that folds from it, until a root token
  names a `base` that is. A host never folds onto a transaction it has not
  admitted as a token of the chain.

A reader starts from the latest root token, takes the entries of the sets it
needs from a host, checks that they hash to that token's roots and counts,
then applies the steps after it. A signer cannot inject a state by declaring
the root of a set its lists do not produce. `fold-v2.json` pins each case.

## 5. Outputs and locks

### 5.1 The four locking scripts

`<x>` is the minimal push of `x`. `O` is the encoded record.

```text
token output, 1 satoshi, output 0. With no signers:
  <derive(org, "org")> OP_CHECKSIG
  <62 6f 01> <O> <signature> OP_2DROP OP_DROP

token output, 1 satoshi, output 0. With N >= 1 signers and quorum m:
  OP_IF <derive(org, "org")> OP_CHECKSIG
  OP_ELSE OP_m <derive(s1, "org")> ... <derive(sN, "org")> OP_N OP_CHECKMULTISIG
  OP_ENDIF
  <62 6f 01> <O> <signature> OP_2DROP OP_DROP

anchor, 1 satoshi, output 1, root tokens only:
  <derive(org, "anchor")> OP_CHECKSIG <62 6f 04> OP_DROP

recovery anchor, 1 satoshi, output 2, root tokens whose recovery is a key:
  <derive(recovery, "recover")> OP_CHECKSIG <62 6f 05> OP_DROP
```

`s1` to `sN` are the record's signers in the record's order (ascending by
identity key, not by derived key). The no-signer form has no
multisignature branch because `OP_0 OP_0 OP_CHECKMULTISIG` is true for
anyone.

The lock of a token output is always the one its own record's `org`,
`signers` and `quorum` give. A host rebuilds the script from the record and
compares it byte for byte (`lock`). So nine keys, keys out of the record's
order, a quorum of 0 with signers, and a multisignature branch on a record
with no signers are all refused from the token alone (`org-v2.json`).

The `<signature>` in the lock is the **field signature**: a strict
signature over SHA-256 of the tag `62 6f 01` followed by `O`, by the first
key `by` names:

| `by` | Field signature under |
| --- | --- |
| `[0]` | `derive(org, "org")` of the token's own `org` (the new key in a handover) |
| `[255]` | `derive(recovery, "recover")` of the recovery key of the root token whose recovery anchor is spent |
| signers | `derive(s, "org")` of the parent's signer at position `by[0]` |

Two more tagged outputs are funding, never part of a token:

```text
carrier funding:  <derive(issuer, "carrier")> OP_CHECKSIG <62 6f 02> OP_DROP
chain funding:    <derive(org, "chain")>      OP_CHECKSIG <62 6f 02> OP_DROP
```

Tags: `62 6f 01` token, `62 6f 02` funding, `62 6f 04` anchor, `62 6f 05`
recovery anchor. `62 6f 03` and `62 6f 69` are never assigned.

### 5.2 Unlocking

Tooling unlocks a token output with `<signature> OP_1` for the root (or
`<signature>` alone with no signers), and with `OP_0 <sig> ... <sig> OP_0`
for signers, signatures in the order of `by`.

**A token's unlocking script is not held to one form.** A token is judged
by its outputs, its record, and one fact about the input: for each key `by`
names, the unlocking script holds a push that is a signature of this spend
under that key with sighash byte `0x41` (`unlock`). Any other sighash byte
would not sign the outputs. **Every other push is ignored**, whatever it
holds: a second copy of a signature, bytes shaped like a signature, a
signature with another sighash byte, anything. The lock does not read such
a push, the network mines the spend with it, and so it cannot make the
spend any less the spend of the keys that signed. A rule that counted the
pushes would let anyone who relays a token add one and turn a mined, valid
step into a halt, or a root token into a burned anchor.

A copy of a token mined with its unlock encoded another way, or with pushes
added, has the same outputs and record and is the same transition under
another txid; a successor built on the first txid is rebuilt. So changing
an unlock can neither halt a chain nor burn an anchor. The script still
decides which keys can spend: with quorum 1 the lock accepts any one
signer, and the token is a step only when the signature is of the signer
`by` names.

### 5.3 Token transactions

| Token | Input 0 spends | Input 1 spends | Signed by |
| --- | --- | --- | --- |
| first token (`seq` 0) | an output of the root's chain funding tree; that outpoint is `origin` | | the root |
| step | the parent's token output | | the signers `by` names |
| root step | the parent's token output | an anchor | the parent's root key, both |
| resume | an anchor | | the parent's root key |
| recovery token | a recovery anchor | | the recovery key |

Further inputs (fees) and further outputs (change) MAY follow. A root token
has exactly one anchor, at output 1, under its own `org`, and exactly one
recovery anchor, at output 2, when its `recovery` is a key, else none. A
step has neither (`shape`).

## 6. Signers and steps

### 6.1 Where authority lives

A signer's authority is the list of `borg/` permissions beside its key in
the record's `signers`. Only a root token changes that list. Nothing else is
read: no binding, no grant, no clock, no spend.

| A step that | Needs every signing signer to hold |
| --- | --- |
| adds a grant to the roll | `borg/admit/grant`; and the entry's qualifier (its issuer) is one of the signing keys |
| removes a grant from the roll | `borg/revoke/grant` |
| adds or removes a definition of role `r` (kind 0) | `borg/define/r` |
| adds or removes a binding of role `r` (kind 1 or 2) | `borg/bind/r` |
| adds or removes a record of group `g` | `borg/group/g`, `g` as 32 lowercase hexadecimal digits |
| adds or removes index pages | `borg/index/page` |
| drops signers | `borg/drop/signer` |
| adds a signer or changes a signer's permissions; changes `org`, `name`, `opaque` or `recovery`; raises `quorum` | not possible: root only |

"Hold" is the matching of section 13.3: `borg/bind/*` covers every role,
`borg/group/*` every group, `borg/define/team-*` every role so named.

### 6.2 A well-formed step

A step is well formed when, from the step and its parent alone:

1. its input 0 spends the parent's token output, with the signatures of the
   signers `by` names (section 5.2), and `by` names exactly the parent's
   `quorum` of the parent's signers;
2. `hall`, `origin`, `org`, `name`, `opaque` and `recovery` equal the
   parent's; `seq` is the parent's plus 1; `prev` and `base` are the
   parent's txid; every key above 17 is the parent's, byte for byte
   (`step`);
3. `signers` equals the parent's, or the parent's with some entries left
   out (a drop), each kept entry unchanged; `quorum` is the parent's, or the
   number of signers left when that is smaller (`step`);
4. every change it makes (each list entry, and a drop) is covered by the
   table above, for every signing signer, under the parent's `signers`
   (`authority`);
5. it creates no anchor and no recovery anchor (`shape`);
6. **epochs only rise**: for each group it removes an entry of, it adds an
   entry of the same group whose epoch (from the qualifier) is exactly one
   above the highest epoch it removes of that group, and adds no entry of
   that group above that (`rotation`).

Rule 6 is what holding a group's permission means for removal: its holder
removes records only by starting the next epoch. Removing the record that
rotated therefore never makes an earlier epoch, or its receiving key
(section 11.6), current again, and since a record's epoch is its
predecessor's or one more (section 11.2), a holder cannot remove the latest
rotation at all; mending a fork costs a rotation. The root's
token is free of rule 6, as of every rule above.

A token that spends a token output and fails any of these is not a token:
hosts refuse it, and readers show the chain **halted** at the parent.

Because the parent carries the signers and their permissions, authority is
fixed by bytes at the step. Whether a step is well formed never changes
later. Whether it stays on the canonical path can: a resume or a recovery
may leave it behind. `step-v2.json` holds each row of the table admitted
and refused.

### 6.3 What a signer cannot do

- Add a signer, widen any signer's permissions, or change the root, the
  recovery key or the quorum upward.
- Give itself a `borg/` permission through policy: policy is not read.
- Write a state its lists do not produce (section 4.2).
- Take away what it issued after it is dropped: nothing a dropped key can
  spend or publish changes any set.

A signer that holds `borg/drop/signer` removes other signers, or itself,
from the lock in a step. With a quorum of 1 any signer can stop every other
signer by spending the token output to something that is not a token; the
root's resume restores them. With a quorum of 2 or more, one stolen signer
key can neither change anything nor halt the chain.

## 7. The spine and the canonical tip

### 7.1 The spine

The spine is the chain of root tokens, linked by anchor spends.

- The `seq` 0 token is a root token. Its `origin` is the outpoint its input
  0 spends, an output of the root's chain funding tree. An outpoint is spent
  once, so one `origin` names one chain.
- Every root token of the root's own (`by` `[0]`, `seq` above 0) spends
  exactly one anchor and creates exactly one. No step creates or spends one.
- A host checks, from the token, its parent and the transaction of the
  anchor it spends: the token keeps `hall` and `origin`, takes the parent's
  `seq` plus 1 and names the parent as `prev`; the anchor's transaction is a
  root token of the same hall and `origin` whose `org` is the parent's `org`,
  at a `seq` no higher than the parent's (`step`); a resume spends the
  anchor of its parent itself, so the anchor's transaction is the parent's
  (`step`); the anchor input, and the token-output input in a root step,
  are signed by the parent's root key.
- Whether that anchor is the chain's current one is a reader and index
  rule: a root token that spends any other anchor is not on the spine.
- A root step is on the spine only when its parent follows the latest root
  token through well-formed steps. One whose parent does not (a root step
  on a token that is not a well-formed step) spends the anchor and is not
  a token of the chain: the chain is halted at its tip with the anchor
  spent, and it continues by a recovery token.

### 7.2 Root step, resume and handover

| Kind | Spends | Parent (`prev`) | Effect |
| --- | --- | --- | --- |
| **root step** | the tip's token output and the current anchor | the tip | continues the chain |
| **resume** | the current anchor only | the latest root token | every token after the latest root token leaves the path |

A resume is how the root gets past a halted chain or a signer that keeps
winning the token output: only the root spends the anchor. Its `base` names
the last token whose state the root wants to keep, and its lists are the
corrections from there. `base` only tells hosts where to start the fold, so
a wrong `base` can make a set unresolved and can never make it wrong. Hosts
keep voided tokens, because a resume or a recovery may name one as `base`.

A **handover** is a root step or a resume whose `org` is a new key. The old
root signs the inputs; the new key signs the field signature; the new
anchor is the new key's. Carriers name the organization by `origin`, so they
stay its carriers.

### 7.3 The canonical tip

From the `seq` 0 token that spends the organization's `origin`:

1. follow the spine to the **latest root token** (section 8 says how a
   recovery token enters the spine);
2. from it, follow token-output spends through well-formed steps to the
   **tip**: the last one whose token output is unspent, or is spent by
   something that is not a well-formed step;
3. every token off that path is void.

The organization's state is the state after the tip.

| Chain is | When | Readers |
| --- | --- | --- |
| **live** | the tip's token output is unspent | use the state |
| **halted** | the tip's token output is spent by a transaction that is not a well-formed token | use the state after the tip, shown as halted |
| **unverified** | the reader has no positive answer | deny |

A reader needs a spend source that answers an outpoint with the mined
transaction that spent it, or positively with "unspent", for the latest
anchor, the tip's token output and the recovery anchors section 8 names. It
judges the spending transaction itself. Only a mined spend counts.

**A spend the reader cannot judge is no answer.** When the source says an
anchor, a recovery anchor or the tip's token output is spent and the reader
does not have the spending transaction, or does not have every transaction
from a root token's parent back to the latest root token, the reader is
unverified. It never reads "spent by something I cannot see" as "not moved":
a host that withholds a resume, a handover or a recovery token would
otherwise hold a reader on a tip the root has left.

**Fresh.** "Unspent" is an answer as of a block. The reader accepts it only
when that block is on its own header chain and at most **3 blocks** behind
its own tip.

**Final.** Steps after the latest root token can be left behind by a resume
at any time, and root tokens under 1,008 blocks old by a recovery. A verdict
is as final as the root token it rests on is old.

**Descent.** A reader keeps the spine it last walked. Given a new tip it
walks again and accepts the new tip when every root token of the held
spine is on the new spine, or the new spine leaves the held one through a
recovery token (which voids the held root tokens after the point where they
part). A new spine that stops short of a held root token is a rollback,
whatever a spend source now says: an anchor once spent stays spent. Under
the same latest root token the new walk must not end before the held tip.
So a step forward, a resume and a recovery are all accepted, and a walk of
another chain under the same key is not. A reader keeps the spine, and the
recovery anchors' final answers, across restarts. `spine-v2.json` and
`recovery-v2.json` pin the walks.

## 8. The recovery key

Every root token of an organization whose `recovery` is a key creates a
recovery anchor.

A **recovery token** has `by` `[255]`, spends the recovery anchor of a root
token `P` with its input 0, names `P` as `prev` at `P`'s `seq` plus 1, keeps
`hall` and `origin`, carries a field signature under `P`'s recovery key, and
creates its own anchor (and recovery anchor) under its own record. Its `org`
and its `recovery` are free. It is a root token: its sets are what it says,
with `base` as in a resume. A host checks all of that from the token and
`P`'s transaction.

Which of `P`'s two anchors wins is a reader and index rule. Let `N` be the
root token that spends `P`'s ordinary anchor, if any, and `X` the recovery
token that spends `P`'s recovery anchor, if any:

- only `N`: the spine goes to `N`;
- only `X`: the spine goes to `X`;
- both: the spine goes to `X` when the height of `X` less the height of `N`
  is **under 1,008** (`N` mined fewer than 1,008 blocks before `X`, or after
  it); otherwise to `N`, and `X` is void.

Heights are those of the blocks the tokens are mined in.

A reader needs a positive spend answer for the recovery anchor of every root
token on the spine it walks. "Unspent" for one root token is final only when
it is read as of a block at least 1,008 above that token's successor.

A reader acts on a recovery token only when it is **6 blocks** deep, when
the token would win, or when it loses with its height less `N`'s between
1,008 and 1,013; until then the reader is unverified. A recovery token that
loses by more is ignored at once, so a dead recovery key cannot stall
readers, and a short reorganization cannot flip the organization under a
verdict.

**Recovering to self.** When the recovery key itself is exposed, replacing
it by a root token does not work: that token is under 1,008 blocks old and
the exposed key undoes it. The owner uses the exposed key first: a recovery
token on the earliest recovery anchor still in its window (that of the root
token just before the oldest root token under 1,008 blocks old; the latest
root token's when none is that young), naming its own root and a new
recovery key, with `base` at the current tip so no state is lost.

Without a recovery key, a lost root key or a spent anchor ends root
operations for good.

## 9. Carriers

### 9.1 Shape

Every record that is not an organization record rides a carrier: a
transaction that is never mined.

- one input, spending one output of the issuer's mined funding tree,
  `<derive(issuer, "carrier")> OP_CHECKSIG <62 6f 02> OP_DROP`;
- one output of the same value: `<derive(issuer, "carrier")> OP_CHECKSIG
  <record> <signature> OP_2DROP`, the field signature a strict signature
  over SHA-256 of the record;
- `nLockTime` exactly 4102444800 and an input sequence below
  `0xffffffff`, so it is never mined.

A carrier's **commitment** is its txid in hash byte order.

Every carrier record begins with the same four keys:

| Key | Field | Type | Rule |
| --- | --- | --- | --- |
| 0 | `magic` | bytes(4) | the record's magic |
| 1 | `hall` | text | the hall grammar |
| 2 | `origin` | bytes(36) | the organization (section 15) |
| 3 | `issuer` | key | the key that issued the record and owns the carrier |

A carrier record is at most **8,192 bytes**. The root issues under its own
key. A carrier belongs to one organization: a reader ignores a committed
carrier whose `hall` and `origin` are not the chain's.

### 9.2 Admission

A host admits a carrier from the submission's bytes, the carrier and its
funding tree, in this order:

1. `shape`: one input, spending an output of the tree given; one output of
   the same value;
2. the record's own rules, for the record its magic claims;
3. `mineable`: the lock time and sequence above;
4. `unlock`: the unlocking script is one minimal push of one strict
   signature with sighash byte `0x41`;
5. `lock`: the output's script is, byte for byte, the one above for the
   record's `issuer`;
6. `signature`: the field signature verifies under `derive(issuer,
   "carrier")`;
7. `funding`: the spent output is the issuer's funding script, and the
   input's signature verifies under the same key;
8. a grant's content rules (section 10).

So only the issuer publishes a carrier on its funding output, and no
carrier names an outpoint it does not spend. A group record at `gseq` above
0 is submitted with its predecessor's carrier (section 11.2).

### 9.3 What makes a carrier count

A carrier is **current** when the state after the canonical tip holds its
commitment, with a qualifier its fields give. A wrap is current when a
current group record names it (section 12.2). That is the whole rule:

- to take a carrier away, a token removes its entry;
- no spend of any funding output retracts, retires or revokes anything for
  a borg reader;
- a host keeps every carrier a token it holds has committed, and never
  drops one while it is committed. Of carriers no token has committed it
  keeps up to **8** per funding outpoint, by ascending commitment, each
  answered by its commitment only and never in a listing.

Retention floors: a carrier is kept while current and at least **31 days**
after; one never committed at least **24 hours**.

## 10. Grants

Magic `bom` `0x02`. A grant is a BRC-52 identity certificate laid out as
CBOR, whose certifier is the `issuer`: the root or a signer.

| Key | Field | Type and bounds | Rule |
| --- | --- | --- | --- |
| 0 to 3 | the head | | section 9.1 |
| 4 | `subject` | key | the member; not the anyone key (`members`) |
| 5 | `serial` | bytes(32) | the certificate serial number |
| 6 | `revocation` | `[txid, vout]` | bytes(32), uint below 2^32 |
| 7 | `fields` | map of text to bytes | exactly `expiry` and `scope`; `fields` |
| 8 | `signature` | bytes | strict DER; `signature-form` |
| 9 | `keyring` | map of text to bytes | exactly `expiry` and `scope`, 80 bytes each |
| 10 | `reveal` | map of text to bytes | optional; exactly `expiry` and `scope`, 32 bytes each |

The certificate a BRC-52 verifier sees:

| BRC-52 element | Value |
| --- | --- |
| `type` | `base64(SHA-256("borg membership grant v2"))` = `KzJ/8GuFwAoQxydDzCOm9JCesu0IOOX5OB9fz8EAvkE=` |
| `serialNumber` | base64 of `serial` |
| `subject` | `subject` |
| `certifier` | `issuer` |
| `revocationOutpoint` | `revocation` |
| `fields` | each name to the standard padded base64 of its ciphertext |
| `signature` | `signature` |

The signature is BRC-52's: the certifier's wallet signs the certificate's
binary form without the signature under protocol `[2, "certificate
signature"]`, key id `"<type> <serialNumber>"`, counterparty anyone.

**Fields.** A grant carries an expiry and a scope and **no role**: roles
come from bindings only (section 13), so there is one way to hold a role.

| Field | Value in the clear | Rule |
| --- | --- | --- |
| `expiry` | text | exactly `YYYY-MM-DDTHH:MM:SSZ`, a real UTC time from 1970. A grant is not current at or after it, allowing a reader's clock 300 seconds of skew |
| `scope` | text, 1 to 512 bytes | the grammar below |

Each field's ciphertext is BRC-52's: AES-256-GCM under the field's
revelation key, a fresh random 32-byte key per field per grant, written
`IV || ciphertext || tag` with a 32-byte IV and a 16-byte tag. The
ciphertext of `expiry` is exactly 68 bytes and of `scope` 49 to 560.

```abnf
scope       = scope-token *( "," scope-token )
scope-token = verb [ ":" qualifier ]
verb        = 1*32( lower / DIGIT / "-" )
qualifier   = 1*64( lower / DIGIT / "-" / "_" / "." )
```

The whole-scope `*` is refused. `member` means the subject is a member of
the organization; `admin` is shown by a client and authorizes nothing on
chain. A verb this version does not define authorizes nothing, and a defined
verb that carries a qualifier is denied, never read as the bare verb.

`keyring` is BRC-52's master keyring for the subject: each field revelation
key encrypted by the certifier to the subject under protocol
`[2, "certificate field encryption"]`, key id the field name. `reveal`
carries each revelation key in the clear; an organization whose `opaque` is
`true` publishes grants without it.

**Content rules**, after the carrier's: `grant-revocation`, the revocation
outpoint is the outpoint the carrier's input spends; `grant-signature`, the
certificate verifies under BRC-52 against the issuer; `grant-reveal`, every
revealed key opens its field and every value meets its rule.

A member is **current** when its grant is current (section 9.3), verifies
under its `issuer`, grants `member` and has not expired. No outpoint is
read.

**An opaque grant's expiry binds only its subject.** Without `reveal`, a
host and an outside reader cannot see the expiry, so they cannot apply it.
In an organization whose `opaque` is `true` (the tip's record), a reader
takes a grant without `reveal` as current until its entry leaves the roll:
the organization ends it by revocation, and tooling revokes at expiry.

**A transparent organization's grants carry their reveal.** In an
organization whose `opaque` is `false`, a reader counts a grant only if it
carries `reveal`: one without it is not current, whatever it says, so a
signer cannot hide a scope or an expiry where the organization publishes
both. Hosts admit such a grant as before (a carrier is admitted before the
token that commits it, when the host may not know `opaque`); the rule is the
reader's, and tooling never issues one.

**A certifier's key alone never proves membership.** A key does not name an
organization, and a root key that was handed over or recovered from can go
on signing certificates. A verifier reads the organization by `[hall,
origin]` and checks that the grant is current. For a verifier that reads
only the revocation outpoint, the issuer's tooling spends it when a grant
leaves the roll. `grant-v2.json` pins the record, the certificate's binary
form and each refusal.

## 11. Group records

### 11.1 The record

Magic `bog` `0x02`. A group is not a chain: each change of a group is one
carrier, committed by the organization's token under the group's
identifier.

| Key | Field | Type and bounds | Rule |
| --- | --- | --- | --- |
| 0 to 3 | the head | | section 9.1 |
| 4 | `group` | bytes(16) | random at creation |
| 5 | `gseq` | uint, 0 to 2^53 - 1 | 0 for the group's first record, then one more |
| 6 | `prev` | bytes(32) | the commitment of the record at `gseq` - 1; zero exactly at 0 |
| 7 | `name` | text, 1 to 64 bytes | |
| 8 | `epoch` | uint, 0 to 2^32 - 1 | |
| 9 | `epochSeq` | uint | the `gseq` of the record that began this epoch; not after `gseq` |
| 10 | `commitment` | bytes(32) | the commitment to this epoch's key (section 12.1) |
| 11, 12 | `add`, `remove` | arrays of 0 to 64 keys | ascending, disjoint; no anyone key |
| 13 | `count` | uint, 0 to 1,024 | members after this record |
| 14 | `members` | bytes(32) | the members root after this record |
| 15 | `rotateOnJoin` | bool | adding a member also begins an epoch |
| 16 | `rotateEvery` | uint, 0 to 2^32 - 1 | the age limit of an epoch, in blocks; 0 means none. Tooling writes 4,320 (about 30 days) unless told otherwise |
| 17 | `wraps` | array of 0 to 64 commitments | ascending: the wrap carriers that release this record's epoch key, to every member when the record begins an epoch, to the added members otherwise |
| 18 | `created` | uint | a claim |
| 19 | `receive` | key | the epoch's receiving key (section 11.6); not the anyone key (`identity`) |

The first record is epoch 0 at `epochSeq` 0 (`chain`), removes nobody and
has a `count` equal to the length of its `add` (`count`).

The **members root** is the RFC 6962 tree hash whose leaves are SHA-256 of
each member's 33-byte key, in ascending order of the keys.

### 11.2 Transitions

A record at `gseq` above 0 follows its predecessor when:

- it has the same hall, `origin` and group, the next `gseq`, and `prev`
  equal to the predecessor's commitment (`step`);
- its epoch is the predecessor's or one more (`step`);
- **no removal without a new epoch, and no new epoch with the old
  commitment**: a record that removes anyone, or adds anyone while the
  predecessor's `rotateOnJoin` is true, has the next epoch; a record of the
  same epoch has the same `commitment`, `epochSeq` and `receive`; a record
  of the next epoch has another `commitment`, another `receive`, and
  `epochSeq` equal to its `gseq`
  (`rotation`);
- its `count` is the predecessor's, plus its adds, less its removes
  (`count`).

The issuer may differ from the predecessor's: any holder of the group's
permission writes the next record. A host checks the transition from bytes
when it admits the carrier.

### 11.3 The line

A group's records are the current entries of `groups` with its identifier.
Each entry's epoch is its record's; an entry whose epoch is not is no line
(`group-line`).
A reader takes those entries from the chain's state, checked against the
set's root and count, and needs the record of every one of them: with one
record missing it has no group (`group-line`), since the missing record may
be the latest rotation or removal. A record no current entry names is not
part of the group. The records must form exactly one line from `gseq` 0 by `prev`, each a transition
from the one before, and each record's member list must fold to its `count`
and `members`. If they do not (two records at one `gseq`, a gap, a record
whose `prev` is not the record before it, a record of another group or
organization), **the whole group fails closed** (`group-line`): it has no
members and keys nothing, for every reader. It is mended by removing
entries until one line is left.

The group's permission is the whole of the group (R7): its holder can add
anyone and break the line, and it removes records only by starting the next
epoch (section 6.2, rule 6). An add is not held to the line, so a holder
can also add an entry at a high epoch, up to 2^32 - 1, with no carrier
behind it. Readers then have no group (an entry without its record), and no
step can remove that entry, since a removal adds the next epoch above it:
the group is blocked, member removal and rotation included, until the
root's token removes the entry. That is accepted: the permission is the
whole group, and **retiring or mending a group is a root action**.

A member or a writer still keeps, per group, the highest `gseq` and epoch
it has seen, and refuses to key content under, or take as current,
anything lower: the root's token is free of rule 6.

### 11.4 The epoch id

```text
epoch id = SHA-256(hall || origin || group || epoch || commitment)
```

the hall as its bytes, the epoch as four bytes big endian. Every part after
the hall has a fixed length, so the hall is unambiguous, and no other
organization can make the same identifier.

### 11.5 The custody key

The custody key is `derive(org, "custody")` of the root key. Tooling keeps
it a member of every group, so the root's wallet can open every epoch
whoever began it. It follows the root key: after a handover or a recovery
the tooling begins a new epoch in every group, removing the old root's
custody key and adding the new one. No signer is the custody key.

A BRC-100 wallet decrypts as its own identity key only, so the root's
wallet opens a wrap to the custody key only where it issued that wrap
itself (BRC-2 lets the sender open what it sealed). A wrap to the custody
key that another key issued opens only with the root's private key
itself. The tooling therefore begins its epochs with the root, and alerts
while a group's current epoch was begun by another key, until the root
rotates it.

`group-v2.json` pins the line, a fork, a removed rotation, the transitions,
the epoch id and the receiving key.

### 11.6 The receiving key

Each epoch has a **receiving key**, so that anyone can seal to a group it
is not in. Its private half is derived from the epoch key `k`, so only the
epoch's members hold it:

```text
d = HKDF-SHA-256(ikm = k,
                 salt = hall || origin || group || epoch (4 bytes, big endian),
                 info = "borg group receiving v2", 32 bytes) mod n
```

`n` is the order of secp256k1. Should `d` be zero, the info takes one more
byte, 1, then 2, and so on. Every record of the epoch carries the public
half in `receive`. The salt binds the key to the hall, the organization,
the group and the epoch.

| Rule | Who checks it |
| --- | --- |
| `receive` is a canonical key, not the anyone key | a host, from the record |
| `receive` is the predecessor's in the same epoch and another in a higher epoch | a host, from the record and its predecessor (section 11.2) |
| Epochs rise one at a time, and removing a record starts the next epoch | a host, from the step (section 6.2, rule 6) |
| `receive` derives from the epoch key | a member, after it opens a wrap; one that does not derive makes the group `group-line` for that member, who raises it |
| The age limit | a reader: the height of the first token whose `groups` set holds an entry of the epoch, against its header tip. A carrier is never mined and `created` is a claim, so no host can check an age |
| The epoch key stays in the member's borg client | tooling |

**A sender** seals to `[hall, origin]` and a group, never to a list of
members. Before each send it reads the group from the chain through its
own header sources, under the same freshness as section 7.3, and seals to
the `receive` of the current epoch. It refuses a key whose epoch began more
than `rotateEvery` blocks before its header tip, and it keeps the highest
epoch it has seen per group and refuses an answer lower than that. A
lookup it cannot confirm stops the send; tooling may offer an explicit
override.

**A new member** gets the current epoch only. An earlier epoch is handed
over by a wrap of that epoch to the member, which a current record names:
a release on the chain, never a default.

## 12. Epoch keys and wraps

### 12.1 The epoch key

These are BRC-369 section 2, adopted verbatim:

- the epoch key `k` is a scalar sampled uniformly from `[1, n-1]`, fresh
  for each epoch, and MUST NOT be derived from any other secret;
- the symmetric key is `SHA-256("metanet keyed content symmetric v1" || k)`,
  `k` as 32 bytes big endian;
- the commitment is `SHA-256("metanet keyed content commitment v1" || k)`.

Whoever begins an epoch samples its key, so whoever may change a group can
read it from the epoch it begins. Give a group's permission only to a key
that may read the group.

### 12.2 The wrap record

Magic `bow` `0x02`.

| Key | Field | Type and bounds | Rule |
| --- | --- | --- | --- |
| 0 to 3 | the head | | the issuer is the releaser |
| 4 | `group` | bytes(16) | |
| 5 | `epoch` | uint, 0 to 2^32 - 1 | |
| 6 | `epochId` | bytes(32) | section 11.4 |
| 7 | `entries` | array of 1 to 16 wraps | ascending by recipient, recipients unique |

A **wrap** is 182 bytes, the BRC-78 serialization: the version
`42 42 10 33`, the sender (33), the recipient (33), the key id (32), and
the BRC-2 ciphertext of `k` (80). The sender is the record's `issuer`; the
recipient is a key other than the anyone key; the key id is
`SHA-256(epoch id || epoch)`, the epoch as four bytes big endian (`entry`).

The ciphertext is the issuer's wallet's, under protocol
`[2, "keyed content release"]`, key id the standard padded base64 of the key
id above, counterparty the member. A member decrypts with the issuer as
counterparty.

A wrap is **current** when a current group record of the same group and
epoch, with the same `issuer`, names its carrier in `wraps`.

**A host does not check a wrap's contents.** The ciphertext is to a member
and only the member can open it, so a host admits a well-formed wrap
carrier and the member's checks below decide. A host can be made to hold
wraps that open to nothing; its retention bounds are what limit that.

A member's checks: the group record of its epoch gives the wrap's
`epochId`; the wrap is current; the wrap decrypts to 32 bytes that are a
scalar in `[1, n-1]`; and the commitment of that scalar equals the group
record's `commitment`. The last check catches a wrong key whoever wrapped
it.

## 13. Policy records

### 13.1 The record

Magic `bop` `0x02`. In the clear.

| Key | Field | Type and bounds | Rule |
| --- | --- | --- | --- |
| 0 to 3 | the head | | section 9.1 |
| 4 | `kind` | uint, 0 to 2 | below |
| 5 | `role` | text | 1 to 64 of lowercase ASCII letters, digits, `-`, `_`, `.`; `role` |
| 6 | `permissions` | array of 0 to 24 texts | ascending, unique, each a permission; a definition's permissions, or a binding's attenuation |
| 7 | `to` | by kind | below |
| 8 | `expiry` | text or `null` | a binding's expiry, in the grant's spelling |
| 9 | `created` | uint | a claim |

| `kind` | Is | `to` |
| --- | --- | --- |
| 0 | a role definition | `null`; and `expiry` is `null` |
| 1 | a binding to a key or a group of this organization | bytes(33), a key other than the anyone key, or bytes(16), a group identifier |
| 2 | a binding to another organization's members | `[hall, origin, group]`: text, bytes(36), and bytes(16) for one of its groups or `null` for all its members |

A `to` that is not its kind's is refused `binding`.

### 13.2 The permission grammar

A permission is ASCII text of at most 256 bytes:

```abnf
permission = service "/" action "/" resource
service    = 1*16( lower / DIGIT / "-" )
action     = 1*32( lower / DIGIT / "-" )
resource   = "*" / ( 1*192( lower / DIGIT / "-" / "_" / "." / "/" / ":" ) [ "*" ] )
lower      = %x61-7A
```

`service` and `action` are never `*`. A `resource` of `*`, or one ending in
`*`, is a prefix.

The service `borg` is this specification's own: its permissions are the
signers' (section 6.1) and are read only from the organization record. **A
permission under `borg` in a policy record means nothing.**

### 13.3 Matching

A permission `h` that is held grants an asked permission `a`, written in
full with no `*`, when `h` equals `a`; or `h` is `s/v/*` and `a` is `s/v/`
followed by anything; or `h` is `s/v/p*` and `a` is `s/v/` followed by text
that begins with `p`. Nothing else matches. An evaluator MUST refuse to
answer an asked permission that holds a `*`.

### 13.4 Effective permissions

A subject `K` holds, in organization `A`, the union of:

1. **bindings to `K`** (kind 1, a key), when `K` is a current member of `A`;
2. **bindings to a group of `A`** that holds `K` (kind 1, a group), when `K`
   is a current member of `A`;
3. **bindings to another organization `B`** (kind 2), when `K` is a current
   member of `B`, and of the named group of `B` if one is named. `K` need
   not be a member of `A`. This rule is not followed onward: `B`'s own kind
   2 bindings give nothing in `A`. A role with more than **8** current kind
   2 entries, counted from the entries' qualifiers, gets nothing from any of
   them.

Each binding contributes its role's permissions, intersected with its own
`permissions` when it has any, until its `expiry` (with the grant's 300
seconds of skew). Nothing subtracts. Permissions under `borg` are dropped.

The cap is a denial within the role: a holder of `borg/bind/r` can add
nine kind 2 bindings of `r`, junk or not, and so turn every kind 2 binding
of `r` off. It harms only `r`, and only a holder of the power to give `r`
to anyone can do it.

**A role is read whole or not at all.** The entries of the policy set show
every current definition of role `r` (kind 0, qualifier `r`). The role
carries the intersection of them all. A definition whose carrier a reader
has not got, or whose fields do not give its entry's qualifier or name
another organization, counts as empty: the role then carries nothing for
that reader. A binding whose carrier is missing or ineffective gives
nothing. So a missing carrier can only narrow a verdict.

A kind 2 binding hands the choice of who holds the role to `B`; and a signer
of `A` that holds `borg/bind/r` can bind `r` to an organization it controls.
`borg/bind/r` is the power to give `r` to anyone. `policy-v2.json` pins the
records and the effective sets.

## 14. The sealed index

### 14.1 The page record

Magic `boi` `0x02`. Pages are sealed to the **index group**: an ordinary
group whose epoch key is the sealing key.

| Key | Field | Type and bounds |
| --- | --- | --- |
| 0 to 3 | the head | |
| 4 | `group` | bytes(16), the index group |
| 5 | `epoch` | uint, 0 to 2^32 - 1, the sealing epoch |
| 6 | `nonce` | bytes(12), random per page |
| 7 | `sealed` | bytes(3,856) exactly (`page`) |
| 8 | `created` | uint, a claim |

`sealed` is AES-256-GCM of a 3,840-byte plaintext with its 16-byte tag,
under the page's nonce, with additional data `hall || origin` (the hall's
bytes, then the 36-byte origin), so a page opens only as a page of its own
organization. The sealing key is
HKDF-SHA-256 with the group's epoch key `k` (the 32 bytes its wraps
release) as input keying material, no salt, 32 bytes out, and the info

```text
"borg index v2" || group || epoch (4 bytes, big endian)
```

### 14.2 Entries and packing

The plaintext is one canonical CBOR map holding key 0, an array of entry
maps, followed by zero bytes to 3,840:

| Key | Field | Bound |
| --- | --- | --- |
| 0 | `app` | text, 1 to 16 bytes |
| 1 | `unit` | text, 1 to 128 bytes |
| 2 | `key` | bytes(33), the unit's public key |
| 3 | `label` | text, 1 to 128 bytes |
| 4 | `added` | uint, 0 to 2^53 - 1 |

Within a page the entries are strictly ascending by (`app`, `unit`), each
compared as bytes. A reader finds the end of the map by decoding: the map
is the shortest prefix that is one canonical item, and every byte after it
is zero.

An entry is at most 330 bytes, so a page holds at least 11. The canonical
packing sorts all entries by (`app`, `unit`) and fills pages in order, each
page taking entries until the next would not fit in 3,840 bytes. **The
packing is a default, not a rule**: a reader takes the union of the
current pages, whatever their split, and a writer MAY append a page of new
entries without rewriting the others. A page names no position.

The token's `index` set commits the pages. The default commit grid is every
**36 blocks**: a committer seals and commits what is queued only after a
block whose height is a multiple of 36. `page-v2.json` pins the sealing key,
the sealed pages and the packing.

## 15. Halls and names

A hall's topic is `tm_borg_<name>_<suffix>` and its **hall identifier** is
`<name>_<suffix>`:

- `<name>` is 1 to 31 bytes of lowercase ASCII letters and single
  underscores, starting and ending with a letter;
- `<suffix>` is exactly 10 lowercase ASCII letters, either drawn uniformly
  at random once by whoever creates the hall, or derived by a principal's
  wallet (bcommon `principal`, hall `org_<suffix>`). Hosts and readers see
  10 letters either way and treat both alike.

The identifier is 12 to 42 bytes and splits at its last underscore. It is
what every record's `hall` carries.

An **organization is named `[hall, origin]`**: its hall and the outpoint its
first token spent. That is what a kind 2 binding, a carrier and a lookup
name. The name is checked from bytes: the `seq` 0 token's input 0 spends
that outpoint, and nothing else ever can.

A key does not name an organization. Whoever holds a key can mint any number
of chains under it in a hall, and hosts admit them all. They are different
organizations (`origin-v2.json`).

The lookup service is `ls_borg`. Its classes, each by `[hall, origin]`, are
`org`, `path`, `set`, `carrier` and `group`; and `origins`, by `[hall, key]`,
the origins under a key. Their questions and answers are specified with the
host.

## 16. Bounds

| Bound | Value |
| --- | --- |
| organization record | 16,384 bytes |
| carrier record | 8,192 bytes |
| entries per list of a set field | 64 |
| entries of `roll`, `policy`, `groups` | 65,536 each |
| entries of `index` | 4,096 |
| signers | 8, each with 8 permissions of at most 80 bytes |
| group members | 1,024; 64 added and 64 removed per record |
| wraps named by a group record | 64 |
| wraps in a wrap record | 16 |
| permissions in a policy record | 24 |
| current kind 2 entries per role | 8 |
| recovery window | 1,008 blocks |
| freshness of an "unspent" answer | 3 blocks |
| confirmations near the recovery boundary | 6 |
| uncommitted carriers kept per funding outpoint | 8 |

## 17. Vectors

`GOWORK=off go run ./cmd/vectors` writes the files (`authz-v2.json` from `internal/authzvectors`, the rest from `internal/vectors2`); with `-check` it
compares them byte for byte. Every case carries the bytes and what a
conforming implementation reaches from them.

| File | Pins |
| --- | --- |
| `org-v2.json` | the record and the locks for 0, 1 and 8 signers, quorum 1 and 2; near misses: a recovery key that is the custody key, 9 signers, unsorted keys, quorum 0 with signers, quorum on the no-signer form; the tagged scripts and the custody key |
| `step-v2.json` | each row of the permission table admitted and refused; drops; changes only the root makes; a wrong `origin`, `hall` or `opaque`; a sighash byte other than `0x41`; a re-encoded unlock; unlocks with pushes added; an input signed by a signer `by` does not name; a `by` position with no signer; a record key above 17 added, kept, dropped or changed; a group record removed with the next epoch, with none, with the same, with two above and between two removed; a junk entry at epoch 2^32 - 1; quorum 2 |
| `fold-v2.json` | a step that folds, one that does not, sets judged alone; a resolved and an unresolved root token and its mending; `base` on a voided token |
| `spine-v2.json` | a root step, a resume, a halt and the resume past it, a handover; each clause of the root token rules refused from bytes; a spender or a parent the view lacks; a root step on a token that is not a well-formed step |
| `recovery-v2.json` | each clause of the recovery token rules refused from bytes; a recovery token the view lacks; the choice at 1,007, 1,008 and 1,009 blocks, under a one-block reorganization, a token that plainly loses, recovering to self with the dead key's losing token, descent for a reader on a voided root token |
| `origin-v2.json` | two chains under one key; a step across them; an `origin` that is not the first input; the chain funding script; hall identifiers accepted and refused (section 15) |
| `grant-v2.json` | grants by the root and by a signer, an opaque grant, and each refusal |
| `policy-v2.json` | each kind, each refusal, and effective permissions: kind 2, eight and nine kind 2 entries for one role, a role with a missing definition |
| `group-v2.json` | the receiving key and its refusals, an epoch that rises by two and one that falls, the line, a fork, a gap, an entry without its record, a removed rotation, wraps named and not named, wrap records refused from bytes (no entries, 17, out of order, a recipient twice, 181 and 183 bytes, another version, sender, anyone recipient, key id or epoch), the transitions, the epoch id |
| `page-v2.json` | the sealing key, sealed pages, the packing, plaintexts a reader refuses |
| `qualifier-v2.json` | a carrier against the entry that would commit it |
| `authz-v2.json` | whole chains with their carriers and spend answers, and the verdict on each question, with its receipt and signature byte for byte (section 17.1), and receipts checked alone (a changed field, another key, another protocol or key id, a high-S signature, another magic, a time of 0): bindings to a key, to a group and to another organization's group, a missing definition, an expired grant, a grant without a reveal in a transparent and in an opaque organization, a halted chain and an unmined spend with and without strict, a lagging spend source, a withheld tip, a root step; each with the root token and height the verdict rests on |

### 17.1 The verdict receipt

A service that decides on a requester's behalf (`enforce.Enforcer`) signs a
receipt for every verdict and keeps it with what it decided. The receipt
names what the verdict rested on: the chain's status, the latest root token
and its height (a verdict is as final as that token is old, section 7.3),
and the tip. `authz-v2.json` pins receipts byte for byte with their
signatures.

| Key | Field | Type and bounds | Rule |
| --- | --- | --- | --- |
| 0 | `magic` | bytes | `62 6f 76 02` (`bov`, version 2) |
| 1 | `hall` | text | the organization's hall (section 15) |
| 2 | `origin` | bytes(36) | the organization's origin: `[hall, origin]` is the organization decided in |
| 3 | `by` | key | the deciding service's identity key; not the anyone key |
| 4 | `subject` | key | the key the verdict is about |
| 5 | `permission` | text | the permission asked, by the grammar of section 13.2 |
| 6 | `allow` | bool | the verdict |
| 7 | `reason` | text, 1 to 32 of `a`-`z` and `-` | `allowed` exactly when `allow` is true; otherwise the rule that denied (`not-held`, `ask`, `no-org`, `unverified`, `rollback`, `unresolved`, `halted`, `pending`, `no-reader`) |
| 8 | `status` | text | `live`, `halted` or `unverified` |
| 9 | `root` | bytes(32) | the latest root token's txid; 32 zero bytes when `unverified` |
| 10 | `rootHeight` | uint below 2^32 | its block height; 0 when `unverified`, at least 1 otherwise |
| 11 | `tip` | bytes(32) | the canonical tip's txid; 32 zero bytes when `unverified` |
| 12 | `headerHeight` | uint below 2^32 | the service's header tip at the read; not below `rootHeight` |
| 13 | `time` | uint, 1 to 253402300799 (section 2) | Unix seconds at the verdict, the service's clock |

The record is canonical CBOR as every record of this contract (section 2),
at most 1,024 bytes, with exactly keys 0 to 13: a reader refuses any other
key, and any bytes that are not the receipt's own encoding. An
`unverified` receipt never allows.

**Signature.** Strict low-S DER over SHA-256 of the record, by the key
BRC-42 derives from `by` under protocol `[1, "borg verdict receipt"]`, key
id `receipt`, counterparty anyone, which the service's wallet makes with
`createSignature`. A checker derives the key from `by` alone and checks
the signature before it reads any field (`borgrec.VerifyReceipt`). The
receipt and its signature travel as a pair. Version 1's receipts
(`[1, "authz decision"]`, magic `azr`) are not version 2's, and a
signature under one never verifies under the other.
