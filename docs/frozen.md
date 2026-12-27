# Frozen at first publish

Every item below is hashed into a key, written into a record, or named by a
host. Once one record using it is on a public host, readers verify against
it for as long as anyone reads that record, so changing it afterwards is a
new identifier or a new record version, never an edit.

This is the list for **version 2** of the contract ([spec.md](spec.md)). It
replaces the version 1 list whole: version 1 records are not admitted
beside version 2, and nothing of version 1 is kept for compatibility.

**Status: frozen as of v0.14.0**, the first release of version 2.
Applications publish against it: beefcat v0.8.0 seals its group wraps to a
borg group's receiving key (section 11.6). Every row of sections 1 and 2
is frozen from that release: a change to one is a new identifier or a new
record version, never an edit. Each row is pinned by the vectors under
`testdata/vectors` (the `-v2` files), so that a change is seen. The
registry rows belong in bcommon's registry (`docs/registry.md`), where
they are checked against every registered row.

## 1. Registry entries

| Kind | Value | Use |
| --- | --- | --- |
| Protocol | `[1, "borg organisation"]` | every borg derivation |
| Protocol | `[2, "borg principal hall"]` | a principal's hall derivation; frozen in bcommon `principal` (section 3) |
| Protocol | `[2, "keyed content release"]` | a wrap (BRC-369) |
| Key ids | `org`, `anchor`, `recover`, `carrier`, `chain`, `custody` | under `[1, "borg organisation"]`, counterparty anyone |
| Protocol | `[1, "borg verdict receipt"]`, key id `receipt` | a verdict receipt's signature, counterparty anyone |
| Tag | `62 6f 01` | token output |
| Tag | `62 6f 02` | funding output (carrier funding and chain funding) |
| Tag | `62 6f 04` | anchor |
| Tag | `62 6f 05` | recovery anchor |
| Tag | `62 6f 03`, `62 6f 69` | never assigned |
| Magic | `boo`, `bom`, `bog`, `bop`, `bow`, `boi`, `bov`, each followed by `0x02` | organization record, grant, group record, policy record, wrap, index page, verdict receipt. No host admits another version |
| Topic | `tm_borg_<name>_<suffix>` | one per hall |
| Lookup service | `ls_borg` | |
| Baskets | `borg anchor`, `borg carrier funding`, `borg chain funding` | the current anchor, apart from every other coin; the two funding trees |
| Certificate type | `KzJ/8GuFwAoQxydDzCOm9JCesu0IOOX5OB9fz8EAvkE=` | `base64(SHA-256("borg membership grant v2"))` |
| Permission service | `borg` | the signers' permissions; never read from a policy record |
| Domain string | `borg index v2` | the HKDF info prefix of an index page's sealing key |
| Domain string | `borg group receiving v2` | the HKDF info of a group's receiving key |

## 2. Records, scripts and rules

| Item | Value | Spec | Vectors |
| --- | --- | --- | --- |
| Organization record | keys 0 to 17, their types, bounds and refusal order; the rules across fields | 3 | `org-v2` |
| Set field | `[count, root, add, remove]`; the entry `[commitment, qualifier]`; the four qualifiers, the groups qualifier `group \|\| epoch`; the leaf datum `commitment \|\| qualifier`; the empty root | 4.1 | `fold-v2`, `qualifier-v2` |
| State after a token | the fold; a first token's roots are those of its add lists; a step's lists reproduce its root, each set alone, and an index marks one that does not as inconsistent; a root token's sets are what it says; unresolved and its mending | 4.2 | `fold-v2`, `org-v2` |
| Locks | the two token forms, the anchor and the recovery anchor, byte for byte; signer keys in the record's order; output positions 0, 1, 2 | 5.1 | `org-v2` |
| Funding scripts | carrier funding under `carrier`, chain funding under `chain` | 5.1 | `org-v2` |
| Field signature | over SHA-256 of the tag and the record, by the first key `by` names | 5.1 | `spine-v2`, `recovery-v2` |
| Token unlock | not held to one form; one signature with sighash byte `0x41` under each key `by` names; every other push ignored | 5.2 | `step-v2`, `spine-v2` |
| Input positions | per kind of token | 5.3 | `spine-v2` |
| Step rules and the `borg/` permission table | the six rules, unknown keys kept and a removal adding the next epoch among them; the seven rows | 6 | `step-v2` |
| Spine, root step, resume, handover | the anchor check from bytes; a resume spends its parent's anchor | 7.1, 7.2 | `spine-v2` |
| Canonical tip, statuses, descent | live, halted, unverified; a spend the reader cannot judge is unverified | 7.3 | `spine-v2`, `recovery-v2` |
| Recovery | the token, the choice rule and its 1,008 blocks | 8 | `recovery-v2` |
| Spend answers | at most 3 blocks behind the reader's header tip; 6 confirmations for a recovery token that wins or loses within 6 blocks of the boundary | 7.3, 8 | `recovery-v2` |
| Carrier | the head (keys 0 to 3), the shape, the lock time exactly 4102444800, the lock, the one form of its unlock, the eight admission rules in order | 9 | `grant-v2` |
| What makes a carrier count | current by the tip's sets; no spend revokes | 9.3 | `qualifier-v2` |
| Verdict receipt | keys 0 to 13, their types and bounds (`time` from 1), the rules across fields, the bytes its own encoding; the signature over SHA-256 of the record | 17.1 | `authz-v2` |
| Retention floors | 31 days after a carrier stops being current; 24 hours for one never committed; 8 uncommitted per funding outpoint | 9.3 | |
| Grant | keys 4 to 10; the type string; the two fields; the content rules | 10 | `grant-v2` |
| Group record | keys 4 to 19, `rotateEvery` in blocks; the transitions, epochs rising one at a time; the line, read from the set's entries with every record held; the members root | 11 | `group-v2` |
| Epoch id | `SHA-256(hall \|\| origin \|\| group \|\| epoch \|\| commitment)` | 11.4 | `group-v2` |
| Custody key | `derive(org, "custody")`; neither a signer nor the recovery key | 11.5 | `org-v2` |
| Receiving key | the HKDF derivation and its preimage; who checks what | 11.6 | `group-v2` |
| Epoch key, wrap, wrap record | BRC-369's sampling, symmetric key and commitment; the 182-byte wrap; keys 4 to 7; when a wrap is current | 12 | `group-v2` |
| Policy record | keys 4 to 9; kinds 0, 1 and 2 and their `to` | 13.1 | `policy-v2` |
| Permission grammar and matching | | 13.2, 13.3 | `policy-v2`, `step-v2` |
| Effective permissions | a role read whole or not at all; at most 8 kind 2 entries per role; `borg` permissions dropped | 13.4 | `policy-v2` |
| Index page | keys 4 to 8; sizes 3,840 and 3,856; the HKDF; the additional data `hall \|\| origin`; entry keys and bounds; the canonical packing and the 36-block grid as defaults | 14 | `page-v2` |
| Hall identifier | the grammar | 15 | `origin-v2` |
| Organization name | `[hall, origin]` | 15 | `origin-v2` |
| Lookup classes | `org`, `path`, `set`, `carrier`, `group`, each by `[hall, origin]`; `origins` by `[hall, key]`; one spelling per question (host.md, "Questions and answers") | 15 | `query-v2` |
| Bounds | every row of the bounds table | 16 | |
| Admission | depends only on the submission's bytes: a token with its parent (and, for a root token, the spent anchor's transaction); a carrier with its funding tree (and, for a group record, its predecessor). The canonical tip, the fold and the recovery choice are index and reader rules | 6.2, 7.1, 8, 9.2 | |

## 3. Not frozen

- The envelope that seals to a group's receiving key is not borg's. borg
  freezes the key (`receive`, section 11.6) and its derivation; the
  envelope is specified, vectored and frozen in bcommon (`groupseal`,
  domain string `bcommon group seal v1` in its registry), shared by every
  application.

- The principal labels (`borg/principal/<name>`, `borg/recovery/<name>`,
  `borg/member/<org hex>`), the hall suffix mapping and the protocol
  `[2, "borg principal hall"]` are frozen by bcommon, not by this list:
  bcommon `docs/principal.md` states them, and its
  `principal/testdata/principal-v2.json` pins them. borg's
  `principalchain` uses them as they are.
- Which split of entries into pages a writer uses: the canonical packing is
  the default, and a writer may append.
- Refusal reason labels are a host's own counters, not a wire format.
- The tooling's unlock forms, fee inputs and change outputs.
- Policy limits and defaults ([limits.md](limits.md)).
