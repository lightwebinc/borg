# Changelog

All notable changes. Versions follow [semantic versioning](https://semver.org);
until 1.0, a minor release may change the configuration.

## Unreleased

### Changed
- Pins bcommon v0.69.0 (was v0.60.0), the latest release, in the module,
  the engine integration module and the host's TypeScript package.

## 0.17.0 - 2026-12-21

### Added
- `borg fees return [-yes]` pays every mined, unspent fee coin back to
  the wallet as one BRC-29 payment to its identity key and hands it over
  (internalizeAction). It is journaled (kind `return`) before it is sent;
  `-redeliver TXID` hands it over again. Before, no command gave fee
  coins back.
  `-redeliver` hands over only a return the journal holds taken or mined,
  to the wallet it pays; a return under the dust floor is refused.

### Changed
- The funder spends change the network took and has not mined yet as a
  fee input when no mined change is left, while the chain of unmined
  journaled transactions it ends is at most 10 long. Before, borg asked
  the wallet for a new fee coin whenever its change was not mined.

## 0.16.0 - 2026-12-20

### Changed
- Discovery (`org show` on a home with no organization) records an
  organization on its own only when this wallet made it: its root is the
  wallet's key and so is the root of its seq 0 token. The hosts' origins
  class lists every organization whose spine has had the key as a root,
  and a recovery token names any root without that key's signature
  (spec 8), so anyone holding a recovery key could put an organization
  under the wallet's key, and discovery recorded it. One made by another
  key is now listed and never recorded (exit 1 when it is the only one; a
  warning when the wallet's own is recorded beside it). New
  `reader.Org.Creator`: the seq 0 token's root key.
- With `-name`, an origin proven past the node's retention no longer lets
  discovery record the one readable organization of that name. A node keeps
  a transaction only until all its outputs are spent, so a live
  organization's origin is pruned like any other: the skipped one may be
  the wallet's own. Discovery records nothing and lists each readable
  origin with its maker and the pruned ones (exit 1); `borg org use ORIGIN`
  follows the operator's choice.
- An organization whose read does not show its maker (the seq 0 token) is
  treated as one another key made: listed, never recorded on its own.
- `org use -yes` (new flag): `org use` refuses an organization rooted at
  this wallet's key that the wallet did not make, or whose maker the read
  does not show, unless `-yes` is given, since whoever holds its recovery
  key can recover it away from the home. A device's home following the
  organization it signs for, and an organization the wallet made, need no
  `-yes`.
- `org use` on the root's own home says `using … as its root`, and notes
  the key that made the organization when it is not this wallet's.

## 0.15.2 - 2026-12-20

### Changed
- bcommon v0.60.0 (Go and the host's TypeScript package), at or above the
  version overlay-engine pins. 0.15.1 was tagged with bcommon v0.56.1, which
  the release's pin check refused, so 0.15.1 has no release; 0.15.2 carries
  its fixes, listed under 0.15.1 below.

## 0.15.1 - 2026-12-20

### Fixed
- `borg confirm` on the home that lost a race now ends 0. Two homes of one
  wallet that change the organization at once build on the same tip; one
  token is mined and the other is refused and made void. That void stayed
  counted as unconfirmed for ever, so `confirm` on the losing home exited 3
  after its change, run again, had landed (lab run R20). A void now stops
  counting once the chain proves it dead: an input spent by another mined
  transaction, or a replacement mined in its place, at least 6 blocks deep;
  or a parent proven dead the same way, which covers the entries that rode
  it. Such a void is final and no longer asked about. While the proof is
  not yet that deep, `confirm` says it is waiting for the winning
  transaction to be 6 blocks deep. A void with no such
  proof counts until it is 144 blocks old (`VoidAge`), the point after
  which the confirmation pass already stopped asking the chain about it.
  Before, `confirm` counted it for ever.
- `confirm` also counts what is still to be sent: a transaction built and
  not yet taken, or a mined token its hosts have not yet taken, exits 3
  until it is sent. Before, such an entry could end `confirm` with 0 while
  the hosts still read the organization as it was before it.
- A fee coin that only a void transaction spent goes back to the home's
  fees only once every chain view shows it unspent as of the header tip,
  with no unmined spend pending, and no live entry spends it. Before, it
  went back at once, whatever the chain said.
- `org show -name NAME` on a new home skips, with a warning that names the
  origin chosen and says how to follow another (a new home and
  `org use ORIGIN`), an origin past the node's retention when exactly one
  other origin can be read and has that name. Past retention means proven
  on every configured node: its spend answer for the origin is a 404 and
  it does not serve the origin's transaction (404), while a host gives
  the origin's spender with a proof at least 2016 blocks deep, and the
  same node serves the chosen organization's tip token (an unspent
  output, which a node keeps), which a host proves mined no lower than
  the old origin's spender. The transaction fetch needs no spend index,
  and serving a tip mined after the old origin rules out a route miss, or
  a node that is down or behind. The node may serve the rest of the old chain or none of it: it
  prunes a transaction once its outputs are all spent. It stopped with exit 3 before. Any other failed
  read, or no `-name`, still stops with exit 3 and records nothing: a read
  that may pass must never leave the home on the other origin. Two
  readable origins of the name are refused as before.

## 0.15.0 - 2026-12-19

### Added
- `borg org due [-within DUR] [-apply]`: the grants on the roll that have
  expired, read from their reveal or, in an opaque organization, through
  the root's wallet as their issuer; `-apply` takes each member whose
  grants have all expired out of every group and off the roll, and puts an
  expired device out as `device out` does. A grant is due at its expiry
  plus readers' 300-second skew; a roll entry no host answers stops the
  run (exit 3), so a member is never removed on a partial roll. An opaque
  organization's readers cannot see an expiry, so an expired grant counted
  until someone removed it by hand; the version 1 command had this and
  version 2 did not.

### Fixed
- The command keeps the root's custody key a member of every group, as
  spec 11.5 says: `group create`, every new epoch and `group replace` add
  it, removing it is refused, and after a handover or a recovery
  `group rotate -all` takes the old root's custody key out and puts the new
  one's in. It was a member of the index group only, so hosts reported
  `custody-missing` for every group the command made. Groups made before
  take it at their next epoch. `group list` marks it. `reader.Org.Roots`
  gives the root keys the spine has had.
- `group replace` after a handover, when the replaced record began an
  epoch, failed (exit 2): its second record started from members that
  still held the old root's custody key.
- A change that would make a group of more than 1,024 members, the custody
  key included, is refused before any carrier is published.
- A group of more than 16 members is wrapped in as many wrap records as it
  takes (16 wraps each). It was one record, so `group create` or a new
  epoch of a group that large failed.
- `borg -h` names `-take-lease`; a test holds the help to every global flag
  the command line binds.
- `make docker-smoke` runs version 2 commands: `version`, `-h` naming every
  global flag, `init` in a fresh named volume (exit 2 before any request
  with no header source), `hall new`, and a second `init` refused because
  the home persisted. It ran version 1 commands (`-version`, `doctor`,
  `roll`) and failed.

### Documentation
- Spec 11.5 says what a BRC-100 wallet can open: the custody wraps the
  root issued itself; one another key issued needs the root's private key.
- `docs/frozen.md`: version 2 is frozen as of v0.14.0, its first release;
  applications publish against it (beefcat v0.8.0's group wraps). It said
  the format was not yet published. The principal labels and hall
  derivation are frozen in bcommon `principal`, which borg uses as they
  are.
- `docs/limits.md` gives measured sizes of version 2: the largest record
  of each kind and its transaction, from `internal/limits2`, which builds
  them with borg's encoders and holds each to its bound.
- The Dockerfile's comments describe the version 2 command: settings are
  global flags kept by `init` in `borg.json`, the root key is in the
  BRC-100 wallet (loopback only, so `--network host`), and the home holds
  settings, journal, fee coins and lease.

## 0.14.4 - 2026-12-19

### Fixed
- `group create` writes an epoch age limit (`rotateEvery`) of 4,320 blocks,
  about 30 days, as the spec says tooling does; it wrote 0, so every group
  had no limit and a sender (beefcat, borg's reader) would seal to an old
  epoch's key forever. `-rotate-every BLOCKS` sets another (0 for none), and
  `group rotate -rotate-every` changes it on a group that exists (`-all`
  leaves the index group's alone). Existing groups keep their value;
  `org show` now gives each group's limit and the epoch's age, says how to
  set one when there is none, and alerts when an epoch is within a tenth of
  its limit or past it. What the default means for operators: a group whose
  members do not change stops taking senders about 30 days after its last
  epoch began, until it is rotated; and senders read mined tokens only, so
  a new group is sealed to from its token's block, and after a rotation
  they seal to the epoch before it until that block.
- `group create` refuses the name `index`: a principal chain finds its
  index group by that name.
- `reader.ErrEpochAge` is wrapped with which case it is: past the limit
  (with the epoch's age), begun before a root step the read does not walk,
  or begun above the header tip. `errors.Is` still matches.
- docs/configuration.md: `-rotate-on-join` is on by default, and
  `-rotate-every` is in blocks.

## 0.14.3 - 2026-12-19

### Changed
- bcommon v0.56.1 (Go and the host's TypeScript package), the version
  overlay-engine pins. 0.14.2 was tagged with bcommon v0.56.0, which the
  release's pin check refused, so 0.14.2 has no release; 0.14.3 carries its
  replay fix.

## 0.14.2 - 2026-12-19

### Fixed
- Replay no longer panics when a peer has no copy of a voided token. The
  walk read the answer before checking it was empty; it now records the
  gap and moves on. `borgrec.ReadToken(nil)` returns `ErrShape`.

## 0.14.1 - 2026-12-19

### Changed
- The quickstart is version 2: a compose project with a stand-in chain
  (devchain, with its journal), two hosts on the `overlay-engine` image
  pinned by digest, and one BRC-100 wallet (bfinger's walletd) per person,
  paid by `devchain fund`. QUICKSTART.md and `scripts/quickstart-check.sh`
  walk the same steps: an organization, a group, a member added and
  removed, and the organization found again from the wallet alone. The
  quickstart no longer needs the TypeScript host image.
- bcommon v0.56.0 and devkit v0.3.0, in Go and in the host's vendored
  TypeScript library: the devchain serves chaintracks v2 and `devchain fund`.
- `index` verbs take the device key from bcommon's principal
  (`Principal.DeviceKey`, bcommon v0.55.0) instead of reading
  `borg-principal-<name>.json` themselves; a paired home that kept a key from
  before pairing now signs with the member key, as principal does (#88).

## 0.14.0 - 2026-12-19

### Added
- `principalchain`: bcommon `principal.Chain` on version 2: mint, admit,
  close and read an organization of one, with the sealed index (the index
  group, sealed pages, `Commit`, `Index`). Needs bcommon v0.54.0, pinned
  in Go and in the host's vendored TypeScript library.
- `borgrec`: `BuildGrantWallet`, a grant built through a BRC-100 wallet
  (Encrypt and CreateSignature), and `UnwrapIssuerSide`, a wrap opened by
  the wallet that issued it.

- `borgtest`: the test kit for applications that read version 2, over
  borg's own test world and builders. `borgtest.HTTPHost` serves the
  World's v2 lookups over HTTP for `hostclient` tests.
- `reader.Org.Began`: the height an epoch of a group began on the walked
  path, for any epoch; `Receiving` uses it.
- `internal/engine2` and `internal/state2`: wallet-signed builders for every
  version 2 token shape and carrier, fees and change through bcommon `mint`,
  and a journaled home spine that resends after a crash.
- `hostclient`: the version 2 `ls_borg` questions over HTTP and BRC-22
  submission; a hall-bound client is a `reader.Host`; host lists refuse
  fewer than two independent bases unless the caller allows one;
  hosts count once by their normalized base; `OriginsOf` is the union over
  the hosts that answered well; answers are bounded.
- `netadapter`: the engine's `Net` over real backends: node broadcast to
  every node at once with refusals mapped, hall submission counted at `Min`
  hosts (a duplicate counts, a 4xx is a refusal), a mined transaction sent
  with its own proof, status and spends from several sources each, every
  proof checked against the caller's headers.
- `nodespend`: a `reader.Spends` over a node's chain views, "unspent" as
  of the block the node named before it was asked; `Spenders` for several,
  where a "spent" counts only with a spender the reader can verify.
- `reader`: a group's keys: `Open` and `OpenCurrent` (the member's side,
  with the receiving key checked to derive from the epoch key), `Wraps`,
  `Missing`, and `Receiving` (the sender's side, with the age limit).
- `enforce`: `Decider.StaleFor` and `ErrStale`, with version 1's meaning;
  a read at an older walk never replaces a newer one.
- `e2e/`: the version 2 host module in the overlay-engine host, asked over
  HTTP through `hostclient` (`make engine-test`, in CI).

### Changed

- **Version 2 of the contract** ([docs/spec.md](docs/spec.md)). One chain
  per organization, carriers committed through four sets, signers with
  `borg/` permissions in the record, an anchor spine, a recovery key, and
  organizations named by `[hall, origin]`. `borgrec` is the version 2
  package, with vectors in the `-v2` files. Version 2 replaces version 1
  whole; no record of version 1 is admitted beside it.
- Each group epoch has a **receiving key** (group record key 19), so anyone
  can seal to a group by `[hall, origin]` and its identifier. Epochs rise
  one at a time: a step that removes a group record adds one of the next
  epoch, so removing a rotation never makes an older receiving key current.
- In an organization whose `opaque` is false, a reader counts a grant only
  if it carries its reveal (spec 10); hosts are unchanged.
- `reader` and `enforce` read version 2 ([docs/packages.md](docs/packages.md)).
  A read walks the spine and the steps by spends its spend source answers,
  holds every transaction to the caller's headers, refuses an answer that
  drops a root token it held (other than by recovery) or does not descend
  from the walk it held, refuses a spender that does not spend the outpoint, and keeps the highest gseq and
  epoch it has seen per group. A verdict's receipt names the latest root
  token and its height, has fixed bytes (spec 17.1) and is signed by the
  service's wallet under `[1, "borg verdict receipt"]`, key id `receipt`;
  `borgrec.VerifyReceipt` checks one alone. Verdicts, receipts and
  signatures are pinned in `authz-v2.json`.
- The version 1 contract moved to `internal/borgrec1`, and its reader and
  enforcement to `internal/reader1` and `internal/enforce1`. The host
  module and the `borg` command still build on them until each is
  replaced.

### Fixed

- A token went to the hosts right after its broadcast, before its block,
  and every host refused it as `beef` ("a transaction ... unproven that
  must be"): the hosts admit a token only with its own proof. The engine
  now holds a token back until it is mined (`engine2.ErrUnmined`), and
  `borg` reports it as sent, waiting for its block (exit 3: run
  `borg confirm` after the next block). `readertest.World.Submit` holds
  token submissions to the host's rule (the token and what its rule reads,
  each mined; `index.TokenNeeds`), so a test catches a token sent early.
  `principalchain` counts such a token as sent: `Mint`, `Admit`, `Close`
  and `Commit` succeed (building it again would conflict with it), and
  `Resend` answers `principalchain.ErrWaiting` until the block. A handover
  or a recovery to a new wallet changes the home's wallet only once its
  token is mined (`borg confirm` takes it then), so a token the network
  drops cannot leave the home on a key that holds nothing.
- `borg index` (the D11 grid) on a live node: nothing drove the spine's
  journal after the verb that wrote it. A token that waited for its block
  never reached the hosts, so a second device on the root's wallet found
  no organization and minted its own; a tree whose fee coin had not yet
  reached the node ("missing inputs") was never sent again, and each step
  minted again on a new coin. Every index verb now resends what the spine
  holds unsent and confirms what was sent first, as `borg confirm` does
  for a home, and `index confirm` does only that. While the spine holds a
  token the hosts have not taken, an index verb exits 3 (a read right
  after a mint was exit 1). `principalchain.Mint` goes on past a tree or
  seq 0 token the node did not take yet (both journaled; `Resend` sends
  them) and returns a mint the journal already holds instead of paying for
  another; `Admit`, `Close` and `Commit` answer `ErrWaiting` and build
  nothing while a token of the organization waits in the journal (the
  hosts read the tip before it, so a token built on it would conflict);
  `Chain.Waiting` lists such tokens.
- A built entry no node takes for a passing reason (an input that never
  arrives, a spend no node names) waited for ever, and every entry behind
  it. Its first refusal now starts a clock at the tip; after
  `RebroadcastAfter` blocks (the clock a dropped broadcast has) with no
  node taking it, it is void with a notice, what spends it is void after
  it, and its fee coin and reservations are free again. This holds for a
  home's journal and an application home's spine alike; a mint voided so
  is minted afresh.
- `principalchain.Chain.Hold` keeps the root and device keys before
  anything is sent: the index verbs hold them before their first resend,
  so a token rebuilt on a twin no longer waits for a key the process never
  saw. `Commit` holds its device key before it answers `ErrWaiting`.
- A journal (`state2.Open`: a home's, an application home's spine) is
  held with an exclusive `flock` until it is closed, and written with
  `O_APPEND`: a second process opening it is refused (`state2.ErrInUse`)
  rather than interleave lines with the first.
- An index verb exits 3 only for a wait; any other error keeps its own
  exit code, with a waiting token noted. `principalchain.Mint` uses a
  chain tree an earlier failed Mint left with no token on it, rather than
  build and pay for a second one.
- A read the reader could not answer yet (`reader: unverified`: a spend
  the node still holds, a token not yet mined, deep or with the hosts, a
  spend source a block behind) made `borg index` exit 2, and `borg org`
  folded every failed read into exit 3, a rollback or a proof that fails
  included. The reader now says which: `reader.ErrNotYet` (only a later
  block or the hosts catching up is missing; nothing failed a check) or
  `reader.ErrNoAnswer` (the headers or the spend source did not answer),
  each with `ErrUnverified`. Both the index and the org verbs exit 3 on
  `ErrNotYet`, 2 on `ErrNoAnswer`, and 1 on a rollback or evidence that
  fails a check (a proof that does not verify against the headers below
  their tip, a spender of another chain or of another outpoint, an
  "unspent" on blocks that are not the reader's). A wait is bounded by
  `reader.NotYetBlocks` (6): a proof further above the header tip is an
  evidence fault (exit 1), and an "unspent" further behind it, like a
  host that does not answer, is `ErrNoAnswer` (exit 2), so a hostile host
  or spend source cannot keep `borg` waiting for ever.
- An image built for arm64 carried amd64 binaries (the published
  image is amd64 only). The builder stage set defaults on `TARGETOS`
  and `TARGETARCH`, which replace the platform BuildKit passes. The
  arguments are now declared without a value, and the build fails if
  a binary's architecture is not its platform's.

## 0.13.0 - 2026-12-15

### Upgrading

- A home used from a container needs `BORG_HOST_ID` (a value that stays
  the same across restarts) before the upgrade, then one command with
  `-take-lease`: a container made again has a new host name and no machine
  identity, so the lease refuses it otherwise.

### Added

- A home is used from one host at a time. Besides the lock, which excludes
  other commands on the same host, the first command that takes a home
  writes a lease naming its host, and a command on another host is refused
  until it is run once with `-take-lease`. A container sets `host_id`
  (`-host-id`, `BORG_HOST_ID`), a value that stays the same across
  restarts. A `host_id` taken from a config file inside the home is
  refused, unless `BORG_HOST_ID` or `-host-id` overrides it: that file
  moves with the home. `init -from` takes the lock before it writes
  the identity. The quickstart and the image smoke test set a host id.

### Changed

- bcommon v0.51.0 (was v0.50.0) in Go and TypeScript, for its `homelock`
  package. Its `resolve.IsPublic` also counts more reserved IPv6 prefixes
  as not public.

## 0.12.1 - 2026-12-09

### Fixed

- An opaque organization's expired grants: a service cannot see a grant's
  expiry there and read the key as a member until the grant was revoked,
  and nothing said so. `borg org due` now lists each expired grant still in
  the roll and `borg org due -apply` revokes them in the roll; issuing a
  grant with `-expiry` in an opaque organization says what a service sees.
- Issuing a grant with `-role` in an opaque organization says that the role
  authorizes nothing at a service there, and to bind it.
- `borg open` acts as the key that is a member now: a home whose member key
  was removed from a group, and whose identity key is still in it, opened
  as the removed key and was refused.
- `borg member <key>` no longer fails when the wallet cannot make this
  home's own member key; it says so and lists as any reader does.
- A revocation in the roll of more grants than one token carries (64) is
  made as several transitions, at `borg org due -apply`, `borg org remove`
  and `borg grant revoke`; it failed whole before. One that fails midway
  leaves the earlier ones made, and the next run takes up the rest.
- `borg org add` says what an opaque organization's services do not see
  only once the grants are issued.

### Changed

- bcommon v0.50.0 (was v0.49.0), in both languages.

## 0.12.0 - 2026-12-08

### Added

- `borg key`: the key a home joins an organization under (`-org`), made
  for that organization alone from the home's identity (bcommon
  `contextkey`, label `borg/member/<organization key>`; spec section 5.7).
  The organization grants that key, so its roll never names the member's
  identity key and two organizations see two unrelated keys of one person.
  `open` and `member` act under it; a home granted under its identity key
  acts under that, as before.

### Changed

- **`org create` makes an opaque organization unless `-public` is given.**
  It was the other way: `-opaque` asked for it. An opaque organization's
  grants carry no public reveal, so a service reads no role from them and
  permissions come from bindings alone. `-opaque` is still accepted.
  Organizations that exist are not changed: the setting is fixed at an
  organization's first token.
- bcommon v0.49.0 (was v0.44.0).

## 0.11.0 - 2026-12-08

### Changed

- A header source may be a BRC-100 wallet: `wallet:URL` asks the wallet's HTTP
  interface for the headers the wallet itself follows, each held to its proof of
  work (bcommon v0.44.0, was v0.43.0).
- The module reads its header source by bcommon's `headers.ModuleSource`
  (bcommon v0.43.0, was v0.42.0): the rule is the one it had, `BORG_HEADERS_URL`,
  else the host's `OVERLAY_CHAIN_TRACKER_URL` when that is a native source.

## 0.10.0 - 2026-12-08

### Changed

- A refusal is bcommon's `module.Refused` (bcommon v0.42.0, was v0.40.0). overlay-engine
  answers a final one `400`, and catch-up does not ask for it again; `unmined` is
  "not yet", which an engine that reads deferrals answers `503` and asks for
  again. Before, every refusal was answered `500`.

## 0.9.1 - 2026-12-06

### Changed

- go-sdk v1.7.11 (was v1.7.8).
- Documentation: `role`, `bind` and `policy` flags are in
  [docs/configuration.md](docs/configuration.md); `policy check` is
  described as it decides, from the hosts' answers checked against this
  machine's own headers, with `-local` for the home's own record; the
  quickstart says which images are published and which are built locally.

## 0.9.0 - 2026-11-27

### Added

- `enforce.Decider`: for a service that decides for itself, with no wallet
  and no receipt, for any organization named. It reuses an allow and a deny
  for set times, fails closed, and never goes back to an earlier seq
  ([docs/packages.md](docs/packages.md)).
- `reader.MemFloor`, `reader.QuietSpends` and `reader.ProofFunc`: helpers a
  service needs to make a `Decider`.

## 0.8.2 - 2026-11-25

### Changed

- The images are rebuilt on newer base images. No change to the command,
  the records or the host module.

## 0.8.1 - 2026-11-24

### Changed

- go-sdk v1.7.8 (was v1.7.5), bcommon v0.40.0 (was v0.37.0), bcommon's
  devkit v0.2.3.

## 0.8.0 - 2026-11-22

### Changed

- The TypeScript host module and codec package move to `@bsv/sdk` 4.1.2
  (was 2.7.1) and `@bsv/overlay` 2.8.0 (was 2.3.1).
- bcommon v0.37.0 (was v0.35.1), in the Go module and as the vendored
  TypeScript package.

Older versions: [Releases](https://github.com/lightwebinc/borg/releases).
