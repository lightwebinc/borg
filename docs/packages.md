# Go packages

borg is a command and a host module. Two of its Go packages are also public,
so that another application can read borg's chains by borg's own code instead
of a copy of it, and a third decides on a requester's behalf. A fourth,
`module`, is the host module in Go, for a Go overlay host to mount
([host.md](host.md), "The Go module");
[overlay-engine](https://github.com/lightwebinc/overlay-engine) mounts it
as `borg`. Everything else stays under
`internal/` and cannot be imported.

| Package | What it is |
| --- | --- |
| `github.com/lightwebinc/borg/borgrec` | The byte-level contract, version 2 ([spec.md](spec.md)): records, scripts, the step rules, the fold, the walk, the registry values and the bounds. No network. |
| `github.com/lightwebinc/borg/reader` | A client that asks overlay hosts the `ls_borg` questions and verifies every answer against the caller's own headers. |
| `github.com/lightwebinc/borg/enforce` | The decision procedure of [spec.md](spec.md) section 13 behind one call: `Enforcer` for a service deciding on a requester's behalf, fail-closed, with the signed receipt returned; `Decider` for a service that decides for itself, with no wallet and no receipt, for any organization. |
| `github.com/lightwebinc/borg/module` | The host module in Go, on bcommon's engine-neutral module contract: `tm_borg_` managers, `ls_borg` (also an ordered replayer), the terms route. A host calls `New` with its environment and runs `Mounted.Start`. |

## Supported surface

These are what an importer may rely on. The packages export more than this,
because borg's own command uses them; anything not listed here may change at
any tag.

**`borgrec`**

`borgrec` is version 2 of the contract. The other packages in this table
still build on version 1 (`internal/borgrec1`) until each is replaced, so
today nothing in `reader`, `enforce` or `module` takes a `borgrec` value.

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

- `Client`, with `Client.Chain`, `Client.Group`, `Client.Open`,
  `Client.Wraps`, `Client.Recipients`, `Client.GroupsAll` and `Client.Ask`
  (one question to one host, the answer bounded by `Client.MaxAnswer`).
- `Client.Token`, `Client.Carrier` and `Client.Sweep`: the three checks
  below against the client's headers, with a proof a host stored that no
  longer verifies replaced by the transaction's current proof from
  `Client.Source` (a `ChainSource`; bcommon's `nodeapi.Asset` is one).
- `ChainView` (with `Beyond`: the verified tokens above the chain read),
  `GroupView`, `NewGroupView`.
- `MemFloor`: a `Floor` kept in memory for as long as the process runs.
- `QuietSpends`: a node's or an index's spend answer as a `Spends`, its
  errors through `QuietSpend` and the spender in lower case.
  `ProofFunc`: a function answering a mined transaction's proof as a
  `ChainSource`.
- The policy set: `Client.PolicySet` (every host, all pages, each answer
  held to the root the latest token commits to), `Client.RoleOf`,
  `Client.BoundTo`, `OrgView.PolicyPathHolds`.
- The decision a service makes: `Client.Effective` and `Client.Allows`, the
  procedure of spec section 13 for one subject, and `Decision`, which
  carries the verdict, the permissions held, and the token, grants, policy
  records and groups it rested on. Both fail closed: a read that could not
  be completed is `incomplete` and denies, and a group a host names counts
  only where that group's own chain, folded here from verified tokens,
  holds the subject. `Decision.Faults` are the refusals that are a host's
  fault (a grant or a policy record that does not verify, an answer cut
  short), each naming its host: the decision rests on what verified, and
  a caller names each host and treats the read as incomplete. A record
  left out by rule (retracted) is in `Decision.Refused` only.
- `Latest`, `Fresh`, `Spends`. `Latest` takes unspent only on a spend
  source's `""` with a nil error; with bcommon's `nodeapi.Asset` that is
  the node's status `OK`, and every other answer is an error wrapping
  `nodeapi.ErrSpendUnknown`, which is no evidence.
- `QuietSpend`: a spend source's error with the names the node chose left
  out of its text (a short status word kept), for printing; `errors.Is`
  still holds.
- `VerifyToken`, `VerifyCarrier`, `VerifySweep`.
- `Floor` and `RollbackError`: see below.
- `NoChainError`: a chain whose answered tokens none verified, with each
  refusal naming its host. `errors.Is(err, ErrNoChain)` holds for it, and
  a caller tells it apart from an empty answer with `errors.As`.
- `SubjectID`, `ParseGroup`, `GroupHex`.
- What those return: `Tok`, `Car`, `Opened`, `Refusal`.

`Client.Open` asks every host for the member's wrap and checks every wrap
each answers, after one has opened the key. A wrap a host answered that
does not verify, or that is not of the epoch asked, is in
`Opened.Refused`, naming the host, whether or not the key opened; a host
that could not be asked is in `Opened.HostErr`. A caller names each and
treats the read as incomplete. When the key did not open, `Opened.Label`
says why, as before: `entry` (no wrap to this key that verifies) and
`token` (only wraps of another epoch) are absences when the caller's key
was a member of the epoch by the group's chain (`GroupView.EpochsOf`).

An answer to one unpaged question that holds more outputs than a page
(128), or more than 16 tokens to one seq, is a host fault: only the bound
is read, and a `Refusal` names the host (`ErrOverfull`), in
`Opened.Refused`, the refusals of `GrantsOf` and `ChainView.Refused`. A
paged walk cut at the reader's bound is a `Refusal` of `Wraps` and an
error of `GroupsOf` and `GroupsAll` (`ErrTruncated`). The same BEEF bytes
answered again in one call are not verified again.


### What `reader` does not do

`reader` keeps no state between calls: it reads no file, and remembers
nothing it verified. Every token it returns is verified against the
caller's headers and linked from seq 0, so what it returns is a true
chain; it may not be the whole chain. Hosts that all withhold the latest
tokens answer an older state, every token of which verifies.

- `ChainView.Beyond` reports verified tokens the hosts answered above the
  end of the chain read. That catches a token withheld in the middle. It
  does not catch hosts that withhold everything from some seq on.
- Only the caller's own memory catches that. A caller that has somewhere
  to keep it sets `Client.Floor`: `Chain` then asks it for the seq and
  txid of the latest token the caller verified of the chain, refuses with
  a `*RollbackError` a chain that ends below that seq, sets
  `ChainView.Replaced` when the token at that seq is another one (a
  reorganization, or a fork: the caller decides), and hands it the latest
  token read. The implementation must persist what it is handed before the
  caller acts on the chain, and must not lower a seq on its own.
- A caller with no `Floor` has no rollback memory for a group's chain. It
  should name more than one host, treat `Beyond` as incomplete, and where
  it keys new content on the chain's latest token, hold that token to a
  spend source first (`Latest`).

`Chain` walks seq by seq and stops at the first seq nothing links to, so
its work is bounded by the chain and by `Client.MaxPages`, never by a seq
a host names. An answer is at most `Client.MaxAnswer` bytes (16 MiB by
default), and at most 16 tokens are taken from one answer to a seq.

**`enforce`**

- `Enforcer`, made once per organization a service answers for, with a
  `reader.Client` (its `Headers` are the service's own), a `reader.Spends`,
  the service's `wallet.Interface` and originator, the hall and the
  organization key, and a `Freshness` (zero is `DefaultFreshness`).
- `Enforcer.Allow(ctx, subject, permission)`: the whole of section 13 for
  one subject and one permission asked in full (a wildcard is refused), and
  a `Verdict` with the `reader.Decision` and the signed receipt
  (bcommon `authz.Signed`), which a checker verifies alone under the
  service's identity key. A read that cannot be completed is a deny with a
  reason; the error says why. Without a spend source nothing is current and
  every call denies.
- An allow is reused for the same subject and permission at the same seq
  within `Freshness`; a deny never is. `Enforcer.Forget` drops every reused
  allow and reads the organization afresh. The organization's view is read
  again once it is older than `Freshness`, so the seq a receipt names is at
  most that stale, which is the staleness the service states.
- The cache holds at most `MaxCached` allows and is cleared past that.

- `Decider`, made once and kept, for a service that decides for itself
  and keeps no receipt (a DNS renderer admitting writers by a permission,
  say): a `reader.Client` (give it a `Floor`), a `reader.Spends`, and
  `AllowFor`, `DenyFor`, `StaleFor`. `Decider.Allows(ctx, hall, org,
  subject, permission)` answers for any organization named.
- An allow is reused for `AllowFor` (zero is `DefaultFreshness`) and a deny
  for `DenyFor` (zero is `DefaultDenyFor`, held to `AllowFor`), each only
  at the seq it was read at. The organization's latest token is read again
  at `AllowFor`, and at `DenyFor` while the subject asked about is denied,
  so a subject just granted waits `DenyFor` once the hosts hold the token.
- It fails closed. A read it cannot complete is an error and a deny. A
  failed read of an organization is reused for `DenyFor`, unless the
  caller's own context ended it. A policy set that cannot be read whole
  (`reader.Decision.Reason` `incomplete`) is a failed read, not a deny, and
  so is a subject's grants answered by no host. An allow read before a
  failure stands for `StaleFor` from that read, only while no later token
  of the organization is verified, and is answered true with an error that
  wraps `ErrStale`; zero keeps none. A view never goes back to an earlier
  seq. A
  grant the spend source cannot show unspent is not current: a deny at
  once, as for a revoked one.
- `Decider.Forget` drops everything reused.

A service keeps an interface of its own in front of `Enforcer` or
`Decider`, so that this package, and with it borg, is a dependency of one
file.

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
$ go get github.com/lightwebinc/borg@v0.13.0
```

The module is fetched through the public Go proxy and checked against the
checksum database like any other. Pin an exact tag: the packages above are
supported at a tag, and `go.sum` holds the build to it.
