# Go packages

borg is a command and a host module. Two of its Go packages are also public,
so that another application can read borg's chains by borg's own code instead
of a copy of it, and a third decides on a requester's behalf. Two more give a
reader its hosts and its spend source over the network. Another,
`module`, is the host module in Go, for a Go overlay host to mount
([host.md](host.md));
[overlay-engine](https://github.com/lightwebinc/overlay-engine) mounts it
as `borg`. Everything else stays under
`internal/` and cannot be imported.

| Package | What it is |
| --- | --- |
| `github.com/lightwebinc/borg/borgrec` | The byte-level contract, version 2 ([spec.md](spec.md)): records, scripts, the step rules, the fold, the walk, the registry values and the bounds. No network. |
| `github.com/lightwebinc/borg/reader` | Reads an organization of version 2 to its canonical tip ([spec.md](spec.md) sections 7 and 8) and its state, trusting no host: every transaction is held to the caller's headers, every move of the walk is a spend the caller's spend source answers. |
| `github.com/lightwebinc/borg/enforce` | Effective permissions ([spec.md](spec.md) section 13.4) behind one call: `Enforcer` for one organization, with a receipt naming the root token the verdict rested on; `Decider` for any organization, with no receipt. Both fail closed. |
| `github.com/lightwebinc/borg/hostclient` | The `ls_borg` questions of version 2 over HTTP, and submission (BRC-22): a `Client` per host, bound to a hall it fills `reader.Host`; host lists built from several independent bases, never one by default; `origins` as the union over hosts. It parses and bounds answers and verifies nothing: that is the reader's. |
| `github.com/lightwebinc/borg/principalchain` | bcommon `principal.Chain` on version 2: an organization of one minted, admitted to, closed and read through the engine, with its sealed index (the index group and `Commit`) |
| `github.com/lightwebinc/borg/nodespend` | A `reader.Spends` over a node's chain views (bcommon `nodeapi`): the spender with its proof, or "unspent" as of the block the node named before it was asked; several sources as one. |
| `github.com/lightwebinc/borg/netadapter` | The engine's `Net` over real backends: broadcast to nodes (bcommon `publish.RPCSettler`), submission to a hall's hosts (`hostclient`), and the chain's views from several sources each, every proof checked against the caller's own headers |
| `github.com/lightwebinc/borg/module` | The host module in Go, on bcommon's engine-neutral module contract: `tm_borg_` managers, `ls_borg` (also an ordered replayer), the terms route. A host calls `New` with its environment and runs `Mounted.Start`. |

## Supported surface

These are what an importer may rely on. The packages export more than this,
because borg's own command uses them; anything not listed here may change at
any tag.

**`borgrec`**

`borgrec` is version 2 of the contract, and `reader`, `enforce`, `module`
and the `borg` command build on it. The version 1 code left in the module
(`internal/borgrec1`, `internal/reader1`, `internal/enforce1`) is internal
and builds nothing a user runs: the `-v1` vectors and their tests.

- The organization record: `Org`, `Signer`, `DecodeOrg`, `Org.Encode`,
  `Org.IsRoot`, `Org.IsRecovery`.
- Sets: `SetKind`, `SetField`, `Entry`, `State`, `SetRoot`, `EmptyRoot`,
  `Fold`, `Resolve`, the qualifier builders (`RollQualifier`,
  `PolicyQualifier`, `GroupQualifier`) and `CheckQualifier`.
- Scripts: `TokenScript`, `AnchorScript`, `RecoveryScript`, `FundingScript`,
  `ChainFundingScript`, `CarrierScript`, `Classify`, `ReadTokenScript`.
- Tokens from bytes: `ReadToken`, `CheckFirstTx`, `CheckChainFunding`,
  `CheckStepTx`, `CheckRootTx`, `CheckRecoveryTx`, `VerifyInput`, and the
  record rules beneath them (`CheckStep`, `CheckRoot`, `CheckAnchor`,
  `CheckRecoveryToken`, `Changes`).
- The walk, over a `View` the caller supplies: `Walk`, `Walked`, `Descends`,
  `Folder`, `Sets`, and the recovery rules `Choose`, `Settled`, `Final` and
  `Fresh`. They ask no host and verify no proof.
- Carriers: `CheckCarrierTx`, `ReadCarrierRecord`, `Carrier`,
  `Carrier.Entry`, `Carrier.Counts`, `Head`.
- Grants: `Grant`, `DecodeGrant`, `BuildGrant`, `Grant.OpenFields`,
  `Grant.CheckReveal`, `ParseScope`, `IsMembership`, `ParseExpiry`.
- Group records: `Group`, `DecodeGroup`, `CheckGroupTransition`,
  `ReadGroup`, `GroupState`, `MembersRoot`, `EpochID`.
- Epoch keys and wraps: `SampleKey`, `Commitment`, `SymmetricKey`, `Wrap`,
  `Unwrap`, `WrapRecord`, `DecodeWrap`, `CheckEntry`, `CheckEpochRecord`,
  `ReleaseKeyID`.
- Policy: `Policy`, `OrgRef`, `DecodePolicy`, `Effective`, `Subject`,
  `PolicyRecord`, `Allows`, and the permission grammar (`Permission`,
  `ParsePermission`, `Asked`, `GrantsAny`, `Intersect`, `CheckRoleName`).
- The sealed index: `Page`, `DecodePage`, `IndexEntry`, `Pack`, `PagePlain`,
  `ParsePlain`, `SealingKey`.
- The custody key: `CustodyKey`, which anyone derives from the root's public
  key, and `CustodyPrivate`, which only the root's identity key derives.
- The registry values (protocol names, key ids, tags, magics, derivations,
  topic prefix and lookup service), `CheckHall`, the bounds, the `Err*`
  values and `Reason`.

**`reader`**

- `Reader`: `Hosts`, `Spends`, `Headers`, `Memory` and `Now`. Make one and
  keep it: its memory is what lets it refuse an older answer.
- What it asks of the outside, as interfaces the caller fills:
  - `Host`: `Transactions` (mined transactions by txid, each with its
    Merkle path), `Chain` (the transactions a host holds of an
    organization, a hint) and `Carrier` (a carrier by commitment, with its
    funding tree). An `ls_borg` client fills it, `Transactions` from the
    host's lookup of a held token by txid (voided tokens included), one
    question per txid; a host is trusted for nothing.
  - `Spends`: an outpoint's `Spend`: spent by a mined transaction (its
    txid, and its bytes when the source has them), or unspent as of a named
    block, with `Pending` when the source has seen an unmined spend.
  - `Headers`: the caller's own chain (`chaintracker.ChainTracker` and
    `HashAt`).
  - `Memory`: the walk last accepted per organization (whose root tokens
    a later walk must keep), the highest gseq and epoch seen per group, and
    the recovery anchors' final answers. `MemMemory` keeps them for the
    life of the process. A service that restarts keeps them on disk: an
    implementation stores what it is handed before it returns, never
    replaces a held walk with one it extends (`Extends`), never lowers a
    gseq or an epoch, and never changes a final answer.
- `Reader.Read(ctx, hall, origin)`: the `Org`. Its `Walk`
  (`borgrec.Walked`), `Status` (live or halted; a nil error is never
  anything else), `Pending`, `Sets` (the state after the tip),
  `TipHeight`, `Root()` (the latest root token and its height),
  `Creator()` (the root key of the seq 0 token: the key that made the
  organization) and `Faults` (answers that did not verify, each naming
  what it was).
- On an `Org`: `Member`, `Policy`, `GroupIDs`, `Group`, `GroupsOf`,
  `Effective`, `Carrier`.
- A group's keys ([spec.md](spec.md) sections 11.6 and 12):
  - `Open(ctx, wallet, me, group, epoch)` is the member's side: a current
    wrap of the epoch to `me`, decrypted through the member's wallet with
    the issuer as counterparty, the key checked against the epoch's
    commitment, and the receiving key the epoch's records carry checked to
    derive from it. `OpenCurrent` opens the current epoch: what a
    principal calls to seal its index pages (`Opened.Key` is the epoch key
    for `borgrec.Page.Seal`). The `Opened` carries the key, the receiving
    key, the epoch id and commitment, the issuer and the wrap's carrier.
  - `Wraps(ctx, group, epoch)`: the current wraps of an epoch, each named
    by a current record of the epoch under its own issuer and giving the
    epoch's id. `Missing(ctx, group)`: the members no current wrap of the
    current epoch names.
  - `Receiving(ctx, group)` is the sender's side: the current epoch's
    public receiving key, refused (`ErrEpochAge`) when the epoch began more
    than `rotateEvery` blocks before the header tip, or when its beginning
    is not on the path the read walked.
  - `Began(group, epoch)`: the height of the token on the walked path that
    first committed the epoch's beginning record; false when that token is
    before a root step the read does not walk. An auditor dates epochs by
    it.
- Errors: `ErrNoOrg` (the origin is unspent), `ErrUnverified`,
  `ErrRollback`, `ErrUnresolved`, `ErrBehind`, `ErrNoReader`; and of a
  group's keys `ErrNoEpoch`, `ErrNoWrap`, `ErrReceive` (the group is
  `group-line` for this member, who raises it), `ErrEpochAge`.

What a read does, and what it refuses:

- The seq 0 token is whatever the spend source says spends the origin;
  `borgrec.Walk` then follows the spine and the steps, each move a spend
  the source answers and a transaction judged here. A spender the source
  names and no host answers is no answer: unverified, never the older
  state.
- "Unspent" counts only as of a block on the caller's chain at most 3
  blocks behind its tip. Only a mined spend moves anything; an unmined
  spend of the tip's token output is `Org.Pending`.
- A recovery anchor's answer is kept once it is final: unspent as of a
  block 1,008 above its root token's successor, or spent. Every other
  answer is asked again.
- Descent: every root token held stays on the new spine unless a
  recovery token voids it; a spine that stops short of a held root token,
  or parts from it other than through a recovery token, is `ErrRollback`,
  and under the same latest root token so is a walk that ends before the
  held tip. The reader keeps what it held, and reads that finish out of
  order never put back a shorter walk.
- A spending transaction counts only when it spends the outpoint asked
  about; a source that names another is no answer.
- A carrier counts only when it verifies from its bytes and its own fields
  give the entry that commits it; a host that answers another carrier is
  passed over, and the next asked. A carrier no host answers only narrows:
  a role whose definition is missing carries nothing, a binding missing
  gives nothing, a group missing a record fails closed.
- A member's grant is in the roll after the tip, grants `member`, and has
  not expired (300 seconds of skew). A grant without a reveal is current
  until it leaves the roll in an opaque organization, and never in a
  transparent one.
- A group read below the highest gseq or epoch the reader has seen of it
  is `ErrBehind` and keys nothing.
- Kind 2: `Effective` reads the other organization for membership (and the
  group named) only; its own bindings give nothing. Only a role with a
  definition the reader holds and at most 8 kind 2 entries is read for, so
  junk bindings cost no read.

**`enforce`**

- `Enforcer`: `Reader`, `Hall`, `Origin` (the governor), `Strict`,
  `Wallet` and `Originator` (the service's wallet, which signs every
  receipt), `Now`. `Enforcer.Allow(ctx, subject, permission)` is a
  `Verdict` (`Allow`, `Reason`, `Receipt`, `Record`, `Signature`) and, when
  a read could not be completed, the error; the verdict is then a deny. A
  receipt that cannot be signed makes the verdict a deny with reason
  `unsigned` and no record.
- The receipt is `borgrec.Receipt`, with fixed bytes and a signature
  ([spec.md](spec.md) section 17.1): the organization, the service's key,
  subject and permission, the verdict and reason, the chain's status, the
  latest root token and its height (the verdict is as final as that token
  is old), the tip, the service's header height and the time.
  `borgrec.SignReceipt` signs through a wallet; `borgrec.VerifyReceipt`
  checks a record and signature from the bytes alone, and returns the
  receipt only when the signature verifies.
- `Decider`: `Reader`, `Strict`, `AllowFor`, `DenyFor`, `StaleFor`, `Now`.
  `Decider.Allows(ctx, hall, origin, subject, permission)` for any
  organization. An allow is reused for `AllowFor` (zero is
  `DefaultAllowFor`), a deny for `DenyFor` (zero is `DefaultDenyFor`); a
  verdict reached on an error is never reused. `StaleFor` keeps an allow
  through reads that could not be completed (unverified, rollback,
  unresolved), for that long from the read that allowed it and only while
  no later tip of the organization has been verified: `Allows` then
  answers true with an error wrapping `ErrStale`. A completed deny, or a
  read that verifies a later tip, ends it; a read that completes at an
  older walk than one already verified (a lagging host) is not kept, as
  `Reader` keeps the walk it holds. Zero keeps none. `Forget` drops them
  all; past `MaxCached` the caches are cleared, the verified walks with
  the allows, and an organization with no verified walk kept stands on no
  allow.
- Reasons: `allowed`, `not-held`, `ask` (a wildcard or a malformed
  permission), `no-org`, `unverified`, `rollback`, `unresolved` (the
  policy set), `halted` and `pending` (strict only), `no-reader`.
- Strict denies while the chain is halted, and while the spend source
  shows an unmined spend of the tip's token output: for a service that
  moves value or releases a key. Without it a halted chain is read as its
  state after the tip.

`testdata/vectors/authz-v2.json` carries whole chains and the verdicts on
them, for an implementation in another language.

A service keeps an interface of its own in front of `Enforcer` or
`Decider`, so that this package, and with it borg, is a dependency of one
file.

**`hostclient`**

- `Client`: `Base` (one host's base URL), `HTTP` (a `hostset.Client`: its
  policy picks among the replicas behind the base, read once into the
  Client's own request client), `MaxAnswer` (bounds every answer, whatever
  `HTTP` allows). An answer carries at most `MaxOutputs` outputs, each
  context at most `MaxContext` bytes; `Chain` reads at most `MaxPages`
  pages and `MaxChain` bytes. No replica answering is an error.
  `ForHall(hall)` is a `Hall`, a `reader.Host`: `Transactions` asks the
  `token` class once per txid (voided tokens included), `Chain` reads the
  `path` class page by page (a hint), `Carrier` the `carrier` class, its
  funding tree as its input's source.
- `Client` also asks `Token`, `Org`, `Group`, `Origins` and any question
  (`Ask`), and submits a BEEF to topics (`Submit`, the host's answer per
  topic).
- Plurality: `Clients(bases, Options)` and `Hosts(hall, bases, Options)`
  refuse fewer than `Options.Min` independent bases (`MinHosts`, 2, by
  default; one only when the caller sets it). Bases count by their
  `Normalize` spelling (scheme and host lowercased, the host's trailing
  dot and the default port dropped), so one host spelled twice counts
  once. Distinct names can still be one operator: choosing names run by
  independent operators is the caller's part. `OriginsOf` asks every
  client once (by the same spelling) and answers the union of the hosts
  that answered well; a host that fails or answers malformed (more than
  `MaxOrigins` origins included) is unanswered and dropped, and at least
  `Min` must answer. A host that withholds is covered by another that
  answers; a host that names a false origin costs a read that finds
  nothing.
- Errors: `ErrHost` (the host refused, its words kept), `ErrAnswer`,
  `ErrFewHosts`.

**`principalchain`**

- `Chain` implements bcommon `principal.Chain` over the engine, its
  journal, the reader and the host client; `New` takes the journal path,
  a fee funder, the engine's `Net`, the hall's hosts and the caller's
  headers and spends.
- `Origins`: every host asked, at least `Min` answering; `Hosts` counts
  those whose origins equal the union. Each origin is read whole and kept
  only when its tip names the root asked; one that does not read, or names
  another root (`ErrOtherRoot`), is left out with an `origin` notice and
  never fails the others.
- `Mint`: the chain tree, a device grant, the index group (epoch 0, the
  root's custody key and the device, the key wrapped to both by the root)
  and the opaque `seq` 0 token; the device holds `DevicePermissions` and
  the index group's permission.
- `Admit`: a grant, the device wrapped into the index group's current
  epoch (the root reads the key from the wrap it issued, as issuer, through
  its wallet), and a root token naming the device a signer. A device
  already a signer is left alone. An epoch the root issued no wrap of is
  `ErrNotRootEpoch`: BRC-100 decrypts only as the wallet's own identity, so
  a wrap to the custody key by another issuer cannot be opened through it.
- Keys: the root signs, encrypts and decrypts through its wallet whenever
  the context key has one (grants by `borgrec.BuildGrantWallet`).
- `Close`: a root token with no signers and every set empty.
- `Commit`: the entries sealed into pages under the current epoch key the
  device opens from its own wrap (canonical packing), published by the
  device and committed in one step it signs. Pages are appended; the index
  is their union. An entry named twice is `ErrDuplicate`. A step another
  step beat to the tip is `ErrLostRace`: its pages stay uncommitted
  carriers, which cost their fees and nothing else. `Index` reads it back
  as a device.
- Rebuilds: a root step by the root key, a step by the device keys, each
  as held by this process; a key it does not hold waits.

**`netadapter`**

- `Net` implements the engine's `Net`; every view takes several
  independent sources.
- `Broadcast`: to every `Broadcasters` node at once, each bounded by
  `Timeout` (default 30 s); one acceptance is enough (already known or in
  the chain counts). `ErrRefused` only when every node refuses the bytes
  (`-22`, or `-26` naming no missing input, orphan, mempool conflict, fee
  below the node's floor, priority or mempool chain; a fee out of range is
  the bytes'); anything else is passing.
- `Submit`: the transaction and its sources as one BEEF, each with its
  checked proof when mined, the transaction's own included (the v2 host
  module admits a token only once it is mined, and wants its parents
  still), to every host at once, under the hall's topic. Proofs are looked
  up once per txid. A host counts as holding it when it admits an output,
  or answers nothing admitted and then holds it by lookup (a duplicate:
  a token by txid, a carrier by commitment). Accepted once `Min` hosts
  (default `hostclient.MinHosts`) hold it (a token held must be our bytes);
  `ErrRefused` once `Min` refuse it by the module's machine reason: a 400
  or 422 whose error is the borg module's final refusal for a reason of
  the transaction's own (not `beef`, `unmined` or `cap`), or an SPV script
  refusal. Any other status, a malformed BEEF, a host fee floor, or an SPV
  structure or merkle refusal is passing.
- `Status`: mined (with its height) on the first proof the `Headers` hold,
  else known when any `Known` source holds it, for `KnownFor` blocks
  (default 6) from when first seen: past them it is not known, so the
  engine broadcasts it again; a broadcast taken restarts the clock. At most `MaxClocks` (4096)
  clocks are held; past it the oldest goes (that one is known again for
  `KnownFor` blocks). An
  error only when no source of either view answered.
- `Transaction`: the first source whose bytes hash to the txid; nil when
  none holds it.
- `SpentBy`: through `nodespend.Spenders`: spent only with a mined spender
  the reader can verify, whose proof the `Headers` hold.
- Not yet: a `Status` answered by a node alone, and a second kind of
  broadcaster (Arcade); both are bcommon follow-ups.

**`nodespend`**

- `Source`: `Spends` (bcommon `nodeapi.SpendSource`) and `Tip`, the same
  backend's best block, both required; `Tx` and `Proofs` give the
  spender's bytes and proof when set. The tip is read before the outpoint
  is asked, so "unspent" is as of a block the answer saw. A spender the
  proof source shows unmined is "unspent", `Pending`. `AssetTip` is a node
  asset API's best header, checked to hash to its hash.
- `Spenders`: several sources as one, every one asked, one honest source
  enough. A "spent" counts only with a spender the reader can check
  (`Verifiable`: a transaction with a Merkle path, the txid named, that
  spends the outpoint), and the first such wins; a "spent" without one is
  no answer (`ErrUnverified`), so a lying source cannot hide an honest
  "unspent". Otherwise the "unspent" as of the highest block wins. Give
  each source `Tx` and `Proofs`: a source without them answers no
  checkable spend.

**`module`**

- `New` (the factory: the configuration read through a `getenv`, checked
  against `OVERLAY_TOPICS`), `Name`, `Build` (the version the host logs).
- `Mounted`: `Module` (bcommon's `module.Module`: the managers and
  `ls_borg`, whose `Service.Replay` is bcommon's `module.Replayer`),
  `Mounted.Start` (the terms route, the payment watch and retention, until
  its context ends) and `Mounted.Close`.
- `ParseConfig`, `Config`, `Mount` (a configuration built in code).

A host mounts it as it mounts any module on bcommon's contract, and hands
the managers the submission's bytes (`module.WithSubmission`).

## Test kit: borgtest

`borgtest` is for the tests of applications that read borg version 2. It
exports borg's own test world (a chain, headers, hosts and a spend source
in memory, read by `World.Reader`) and the builders of organizations,
grants, groups, wraps and steps (`NewOrg`, `Org.Mint`, `Org.Step`,
`Org.GroupRecord`, `Org.Group`, `Org.Wrap`, `WrapTo`), with the test
parties. Every key in it is a public test key. Nothing outside tests
imports it.

`HTTPHost` serves the World's v2 lookups (`POST /lookup`, `ls_borg`) over
HTTP, so an application tests its `hostclient` wiring end to end without
building its own host. `NewHTTPHost(w)` starts it on a loopback port
(`URL`); `Sync` reloads what the World holds after the test mints or steps
(mined tokens through `index.AddToken`, published carriers through the
gate), and `Refused` keeps what the gate refused. Answers are the bcommon
lookup forms a real host gives. A carrier's funding tree goes in the BEEF
with a stand-in proof: the World never mines trees. Two hosts make the
two-host minimum of `hostclient.Hosts`.

## Internal: the version 2 engine

Not part of the supported surface; the tools and the principal client use
them.

| Package | What it does |
| --- | --- |
| `internal/engine2` | Builds and signs every version 2 transaction: the chain tree and carrier funding trees, the first token, a step, a root step, a resume, a recovery token, a close, a signer's halt (the token output spent to no token, journaled as `halt`, broadcast only), and carriers. Every signature is a wallet call (`CreateSignature` on a BRC-42 child under `[1, "borg organisation"]`, counterparty anyone). Token inputs come first and the fee input last; the token's outputs come first and change last, through bcommon `mint` and the caller's `Funder`. A carrier carries no fee: it is never mined. The fee is settled with placeholder signatures, then each chain input is signed once, so a wallet is asked once per key per input. It refuses before signing what a reader would halt on: a step under quorum or outside its signers' permissions, lists that do not fold, a root token not by the parent's root, a carrier or first token on anything but its key's funding output (never a tree's change). `NextOutput` reserves a funding output in the journal and `PublishOn` takes that one, so a grant's revocation outpoint is the output its carrier spends. It journals what it builds, with the transactions a token spends, before it sends it; `Resend` sends the same bytes and sources after a crash, and goes on past an entry refused for good. It trusts the chain over the hosts and over a refusal: `Net` wraps `ErrRefused` only for a refusal that depends on the submitted bytes alone (a parent the receiver has not seen is never one), and a refused broadcast voids an entry only once `Net.SpentBy` shows one of its inputs spent by another transaction. When that spender spends the same outpoints into the same outputs, byte for byte (a twin: the same token with its unlock encoded another way, spec 5.2), it is adopted as the entry instead (fetched with `Net.Transaction`), with an `adopt` notice, and goes to the hosts even when already mined. Every live journaled entry that spends a replaced transaction is rebuilt through the caller's `Rebuild` (spec 5.2), given a map from each replaced parent to what replaced it, so a root step on a step and an anchor is rebuilt once on both. A rebuild must be the same transition (the same chain inputs on the mapped parents, the same record but for prev and base, the same token outputs); the change may be there or not, and the fee is capped by the fee policy, so change cannot become fee. One that is not the same transition, a `Rebuild` error wrapping `ErrRebuild` or `ErrRefused`, or no `Rebuild`, makes the entry an orphan: void, with a notice, and so is all that spends it; any other `Rebuild` error leaves the entry for the next sweep, unsent. A void with no live end to its chain of replacements (followed through void links), an orphan or one a proven conflict voided, is dead: what spends it is an orphan. Carriers and trees on a replaced transaction are orphans, never rebuilt. A refused rebuild's fee input goes back to a `FeeReleaser` funder, and so does one the journal never wrote (`state2.ErrNotWritten`), never one after an fsync failure. Each replacement is journaled with the txid it replaces before the original is voided, and the sweep runs on every `Resend` and `Confirm`, so a cascade a crash cut short converges. A mined token its hosts never took stays to be sent to them (`Hosted`). A host's refusal of a broadcast token leaves it sent, with a note and a notice; a broadcast token whose hosts were down goes to the hosts again, never to the network; a carrier waits (`ErrPending`) while its funding tree is unsent, and is void, its reservation with it, once the tree is. `Confirm` is the confirmation pass: it marks mined with the height from `Net.Status`, undoes a void the chain contradicts, and rebroadcasts what the mempool dropped after `RebroadcastAfter` blocks (6), unless the chain proves it dead first. The clock starts at the tip from `Tip`; with no tip it starts on a later pass. A void is asked about until it is 144 blocks old. `Release` gives a reserved output back. No unlocking template stays on a built transaction. It asks hosts only through `reader.Host`, and sends through `Net` (`Broadcast`, `Status`, `Transaction` and `SpentBy` to the network, `Submit` to a hall's hosts) |
| `internal/state2` | The home's spine: an append-only JSON-lines journal of trees, tokens, carriers and reserved tree outputs and their status (built, broadcast, sent, mined, void, with a note; whether a hall's hosts took it). `Spine` is in record sequence order. A torn last line is cut off when the file opens; any other bad line refuses the file. After a failed fsync it refuses every later write until reopened |

## Versions

The packages are versioned by the repository's tags, as plain semantic
versions (`v0.1.0`). An importer pins a tag in its `go.mod`; there is no
other release channel, and an untagged commit carries no promise. While the
major version is 0, a minor version may change the supported surface. The
bytes the packages read and write are the
contract of [spec.md](spec.md) and [frozen.md](frozen.md), held by the
golden vectors under `testdata/vectors`; a tag never changes those.

borg pins go-sdk at exactly v1.7.11 and bcommon at the version in its
`go.mod`. Go's minimal version selection gives an importer the higher of
its own pin and borg's, so an importer that needs the same bytes pins the
same versions and asserts them, as borg's `make deps-check` does.

## Importing the module

```console
$ go get github.com/lightwebinc/borg@v0.17.0
```

The module is fetched through the public Go proxy and checked against the
checksum database like any other. Pin an exact tag: the packages above are
supported at a tag, and `go.sum` holds the build to it.
