# borg user guide

This guide is for the people who run an organization with borg: what borg
does, how to set it up, and how to use it day to day.
[QUICKSTART.md](../QUICKSTART.md) runs the main steps on one machine in a
few minutes; [examples.md](examples.md) shows each task on a network;
[usage.md](usage.md) is the reference for every command;
[spec.md](spec.md) is the contract the records follow.

## 1. What this is

borg gives an organization a membership roll, roles, and groups whose
shared key changes whenever anyone leaves.

- **One chain.** An organization is one chain of mined tokens, named by
  its hall and its origin (`[hall, origin]`). Each token commits the roll
  of grants, the policy records, the group records and the index pages.
  Two changes made at once spend the same output, and only one is ever
  mined: no server decides which.
- **The root is a wallet.** The organization's root key is the identity
  key of a BRC-100 wallet. The `borg` command holds no key: every
  signature, every epoch key wrap and every fee is a call to that wallet.
- **Membership is a certificate.** The organization issues each member a
  BRC-52 certificate with a scope and an expiry. It counts while the roll
  commits it.
- **Removal is a rekey.** Every overlay host refuses a change that removes
  someone from a group without beginning a new epoch, and each epoch's key
  is sampled fresh and wrapped only to the members who remain.
- **Hosts are replicas.** A host can withhold an answer; it cannot forge
  one. Every reader checks every answer against its own headers and spend
  source.

What borg does not hide: who belongs to which group, when they joined or
left, and every role and binding are public to everyone who reads the
hall. An opaque organization hides what a grant says, and nothing else.

## 2. Install

```console
$ go install github.com/lightwebinc/borg/cmd/borg@latest
```

Or take a static binary from the
[releases](https://github.com/lightwebinc/borg/releases), or run the image
`ghcr.io/lightwebinc/borg` with a volume at `/home/nonroot/.borg`. A host
is the `overlay-engine` image with the borg module ([host.md](host.md)).

## 3. Concepts

| Word | Meaning |
| --- | --- |
| root | the key that owns the organization's chain: a BRC-100 wallet's identity key |
| home | a directory of settings and a journal of what borg built and sent; it holds no key, and can be made again |
| hall | the topic `tm_borg_<name>_<suffix>` an organization lives in, shared by any number of organizations |
| origin | the outpoint the organization's first token spent; with the hall, it names the organization |
| token | a mined transaction of the organization's chain, one per change |
| root token, step | a token the root signs, and a token signers sign within their permissions |
| spine, anchor | the chain of root tokens, linked by an anchor output only the root spends |
| carrier | an unmined transaction holding one record: a grant, a group record, a policy record, a wrap or an index page. It counts while a token's set commits it |
| grant | a member's BRC-52 certificate, with a scope and an expiry |
| roll | the grants the latest token commits to |
| role, binding | a role names permissions (`service/action/resource`); a binding gives it to a key, a group, or another organization's members |
| group | a line of group records the organization's chain commits |
| epoch | one generation of a group's key; every change the command makes begins one |
| receiving key | a key per epoch that anyone can seal to; only the epoch's members can open what is sealed |
| wrap | an epoch key encrypted to one member, in a record of up to 16 |
| signer | a key the root names in the record, with `borg/` permissions, to sign steps (a device, say) |
| recovery key | a key that can hand the chain to a new root, and undo root tokens under 1,008 blocks old while doing so |

## 4. Configuration

Settings are global flags, and `init` keeps those given with it in the
home's `borg.json` ([configuration.md](configuration.md)). A home needs:

- the wallet (`-wallet`, on loopback: `json+http://` for BSV Desktop's
  JSON interface, `http://` for a wallet service);
- two or more overlay hosts (`-hosts`) and the hall (`-hall`, or
  `borg hall new`);
- a header source (`-header-url`), a chain view (`-chain`) and one or more
  nodes to broadcast to (`-settle rpc:URL`).

The hosts, the header source, the chain view and the nodes have no
default: a default would send an organization's records to a server
nobody chose. The wallet defaults to `http://localhost:3321`, `-min` to
2, `-timeout` to 30 s and `-fee-amount` to 2000. Every proof is checked against the
headers, and every header against its proof of work.

The spend source must keep spent outputs for at least 1,008 blocks (the
recovery window) plus margin. A node with shorter retention makes
organizations older than its retention unreadable, and the reader fails
closed. Teranode's default `global_blockHeightRetention` is 288 blocks,
too short: set it to 2016 or more on a node borg reads.

## 5. Running an organization

```console
$ borg -wallet … -hosts … -chain … -header-url … -settle … init
$ borg hall new example              # give the BORG_HALLS line it prints to your hosts
$ borg org create 'Example' -recovery <recovery key>
$ borg group create engineering -member <alice> -member <bob>
$ borg org show
```

`init` prints the wallet's identity key: the root. `org show` reads the
organization back from the hosts and checks every answer.

**Name a recovery key at create.** It is the identity key of a second
wallet, kept apart. Without one, a lost root key ends root operations for
good, and no signer can be named.

**A token waits for its block.** The hosts take a token only once it is
mined. A change on a network therefore usually ends with exit 3 (`sent;
the hosts take the token once it mines`): run `borg confirm` after the
next block. Until then every other change refuses, so changes to one
organization go at most one a block.

**The journal.** Everything borg builds is written to the home's journal
before it is sent. If a command stops part way, `borg confirm` (and every
later command) sends what is unsent and confirms what was sent. A
transaction no node takes for 6 blocks is given up, with a notice, and so
is what rests on it.

**Two homes, one change at a time.** When two homes of one wallet change
the organization at once, both build on the same tip and only one is
mined. The other home's token is refused and given up (`borg: void …`).
Once the winner is 6 blocks deep, `borg confirm` on that home ends 0;
run the change again there (at once, if you like) and it lands on the new
tip. The fee coin the lost token spent goes back to the home's fees only
once the chain shows it unspent.

**Fees.** When the home has no fee coin, borg asks the wallet to pay
`-fee-amount` satoshis (2000 by default); the wallet asks its user first.
Fees are the network's 100 sat per 1000 bytes with a 100-sat floor
([limits.md](limits.md#what-it-costs)). Members need no coin. What is left
of a fee coin after each change stays with the home and pays the next one, even
before it mines, so several changes between blocks use one coin. To take
what is left back into the wallet, run `borg confirm`, then
`borg fees return` to see the amount and `borg fees return -yes` to pay it.

## 6. Members

A member's key is the identity key of the member's own BRC-100 wallet:
the key `borg init` prints as `root` on the member's machine, or the one
the member's wallet shows.

```console
$ borg org add <carol> -group engineering     # grants her first if she holds no grant
$ borg org remove <carol>                     # every group and the roll
```

A grant carries a scope (`member`) and an expiry (a year unless `-expiry`
says), and no role: roles come from bindings.

An organization is **opaque** unless `org create -public` says otherwise:
its grants are published without their fields in the clear, so hosts and
readers see that a key is a member and not its scope or expiry. A reader
then takes the grant as current until its entry leaves the roll. The
root's wallet still reads the expiry of each grant it issued: `borg org
due` lists the expired grants (and, with `-within`, those about to
expire), and `borg org due -apply` takes every member whose grants have
all expired out of every group and off the roll. Run it from a timer. In a
transparent organization (`-public`) every grant carries its reveal, and a
reader applies the expiry itself; the member still holds its groups' keys
until `org due -apply` removes it.

Members open a group's key through applications that use borg's `reader`
(`reader.Open`, [packages.md](packages.md)), from the wraps addressed to
their key.

## 7. Roles: what a member may do

```console
$ borg role define releaser -permission bsecret/release/payroll
$ borg bind releaser -to engineering                      # every current member
$ borg bind releaser -to <key> -permission 'bstore/get/*'  # one key, narrowed
$ borg bind releaser -to-org <hall>:<origin>[:<group>]    # another organization's members
$ borg policy list
$ borg unbind <commitment>
```

A permission is three parts: the service, the action, and what it acts on.
The service names itself and its own documentation says what its actions
and resources mean. A resource may end in `*`, which matches by prefix;
nothing else is a wildcard.

A subject holds the union of every binding that reaches it. `-permission`
on `bind` keeps part of a role and can never widen it. There are no deny
rules: a permission is taken away by taking the record that carries it
off the set (`unbind`), by removing the subject, or by letting the binding
expire. Each is a mined change, and until it is mined and seen the
permission stands. A service decides with the `enforce` package.

## 8. Groups and epochs

```console
$ borg group create engineering -member <alice> -member <bob>
$ borg group list
$ borg group rotate engineering       # a new epoch, the same members
```

Each group record names who was added and removed, the epoch, a
commitment to the epoch's key, and the epoch's receiving key. The key of
an epoch is sampled at random, committed in the record before anyone
holds it, and wrapped to each member. Every change the command makes to
a group (an addition, a removal, a rotation) begins a new epoch, so a
joiner never reads what the group held before it joined, and the root
never needs an older key back.

Each group has an epoch age limit, in blocks: a sender refuses to seal to
an epoch that began more than that many blocks before its header tip, so
the group must begin a new epoch at least that often. `group create`
writes 4,320 blocks (about 30 days) unless `-rotate-every BLOCKS` says
otherwise (0 means none); `group rotate -rotate-every BLOCKS` changes it
on a group that exists, and a new epoch keeps the value. `org show` gives
each group's limit.

Anyone can seal to a group by `[hall, origin]` and the group's id: the
sender reads the current epoch's receiving key from the chain, and only
the epoch's members can open what it sealed.

`borg group replace <group>` forks a group whose line is broken: the
record at the tip leaves the set and a record of a higher epoch takes its
place.

## 9. Removal

A removal begins a new epoch: hosts refuse a change that removes anyone
without one. The new key is wrapped to the members who remain, and to
nobody else. It takes effect for a reader once the removing token is
mined and seen: about one block, and the reader's freshness bound (an
"unspent" answer at most 3 blocks old).

A removed member **can** still read everything keyed under an epoch whose
key it holds (the one it was removed from and every earlier one it was
in; rotation is not retroactive), anything a sender sealed before it saw
the new epoch, anything a current member shows it, and every public fact.

It **cannot** read anything keyed under the new epoch or a later one: the
new key is independent of the old, and no wrap of it names the removed
key. Rotate promptly, and treat what the removed member could read as
read.

## 10. Signers and devices

The root may name up to 8 signers, each with `borg/` permissions written
in the record. A signer signs steps that change only what its permissions
cover; only the root adds a signer, widens one, or changes the recovery
key. A signer can be named only when the organization has a recovery key.

```console
$ borg device pair -device-wallet <the device's wallet> -group engineering
$ borg signer add <key> -permission 'borg/group/*'
$ borg signer drop <key>
$ borg device out <key>              # also out of every group and off the roll
```

`device pair` grants the device, names it a signer with the device
permissions (`borg/drop/signer`, `borg/index/page`, `borg/revoke/grant`)
and adds it to the groups named. On the device's own home, `borg org use
<origin>` names the organization it signs for, and `borg org step
-drop-signer KEY...` drops signers, itself included.

## 11. Halt, resume, handover, recovery

- **Halt.** With a quorum of 1, a signer can stop every signer: `borg org
  halt -confirm HALT` spends the tip's token output to no token. `org show`
  raises an alert.
- **Resume.** `borg org resume [-base TXID] [-drop-signer KEY]...` is the
  root taking the chain back: a root token on the anchor only the root
  spends. It also drops steps after `-base`, a thief's included.
- **Handover.** `borg org handover -to-wallet URL` moves the root to
  another wallet's key. The home takes that wallet once the token mines.
- **Recovery.** `borg org recover -recovery-wallet URL` spends a recovery
  anchor with the recovery key: to a new root (`-to-wallet URL`), or to
  the same root with a new recovery key (recover-to-self, when the
  recovery key itself is exposed). Readers act on it 6 blocks deep.

After a handover or a recovery, run `borg group rotate -all`: `org show`
names the groups whose current epoch an older root began.

## 12. Losing the home

The home is only a cache: the key is in the wallet, and the organization
is on the hosts. Make a new home with the same settings and run `borg org
show`: it asks the hosts for the organizations whose spine has had the
wallet's key as its root, reads and verifies each, and records the one
this wallet made in the home (`-name NAME` picks one when the wallet made
several). One another key made and handed or recovered to this wallet is
listed, never recorded: `borg org use -yes ORIGIN` follows it (section 15).

A home is used by one process at a time, from one host at a time. A home
moved to another host is refused there until one command runs with
`-take-lease`.

## 13. Applications' indexes and closing

Every b-app keeps an organization of one, with a sealed index of its
units. The `index` commands act on an application's home as the
application would ([usage.md](usage.md#the-index-grid)).

`borg close -confirm CLOSE` closes the chain: a root token with no
signers and every set empty. It cannot be undone.

## 14. Limits

The full table, with reasons, is [limits.md](limits.md).

| Limit | Value |
| --- | --- |
| Members of a group | 1,024; 64 added and 64 removed per record |
| Grants in the roll | 65,536 |
| Signers | 8, each with 8 permissions |
| Changes to one organization | one token at a time, taken by the hosts once mined |
| Hosts | two or more; 2 must take a submission (`-min`) |
| Recovery window | 1,008 blocks |

## 15. Troubleshooting

| Exit | Meaning | What to do |
| --- | --- | --- |
| 0 | done | nothing |
| 1 | refused: the evidence or a rule refuses what was asked | read the message: it names the rule or the evidence |
| 2 | usage, configuration, local or transport error | fix the named setting, or ask again once the source answers |
| 3 | incomplete: sent and not yet seen back, or not yet taken by the network | run `borg confirm` after the next block, then again |

Exit 3 that keeps repeating for more than about 6 blocks is an alarm, not
a wait: a token that never reaches the hosts, or a host or spend source
holding the home back.

Exit 1, by message:

- `the organization's root is …, not this wallet's`: this home's wallet is
  not the root. A signer's home works through `org use`, `org step` and
  `org halt`.
- `ALERT: the organization is halted`: a signer halted the chain. `borg
  org resume`, with `-drop-signer` for the key that halted it.
- `the organization has no recovery key: no signer is named without one`.
- `this wallet roots N organizations in …`: give `org show -name NAME`.
  Any origin that cannot be read now stops the search with exit 3, and
  nothing is recorded: run it again later.
- `… records none on its own: the one readable organization named …`
  (exit 1): with `-name`, an old origin is past the node's retention (the
  node no longer serves it, a host proves it spent 2016 blocks deep or
  more, and the node serves the readable organization's tip, mined after
  that spender). A node keeps a transaction only until all its outputs are
  spent, so a live organization's origin is pruned too: the skipped one
  may be yours. borg records nothing and lists each readable origin with
  its maker (`made by this wallet`, `made by key …`, or `maker not
  shown`); check which one you mean and run `borg org use ORIGIN`.
- `… no organization … that this wallet made` (exit 1), or a warning
  `rooted at this wallet's key that another key made, not followed`: the
  hosts list every organization whose spine has had your key as a root,
  and a recovery token can name any key as the new root without that
  key's consent. borg records on its own only an organization your wallet
  made itself; one whose maker the read does not show counts as made by
  another key. Follow one handed to you on purpose with `borg org use
  -yes ORIGIN`: without `-yes` it is refused, because whoever holds that
  organization's recovery key can recover it away from your home.
  Anyone holding a recovery key can also put organizations under your key
  with your organization's name. They are never followed, but they make
  discovery list them, and with a pruned origin of yours they join the
  list it refuses with, so you choose by origin.
- a rollback, or a proof that does not verify against your headers: a
  host or a source answered something that fails a check. Waiting does
  not mend it; look at the named host or source.

Exit 2, by message:

- `the home needs a header source, a chain view and a node to broadcast
  to`: give `-header-url`, `-chain` and `-settle`.
- `header-url … carries no header fields to check`: give a header service
  (`woc:`, `chaintracks:`, `bhs:`, `arcade:`, `wallet:`); a native source
  is for a local devchain (`-devchain`).
- `no home at …: run borg init`, or `no hall: give -hall or run borg hall
  new`.
- `homelock: the home is in use by another process`, or `the journal is
  open in another process`: wait for the other command to end.
- `homelock: the home … is leased`: the home is used from another host.
  If nothing there uses it any more, run one command with `-take-lease`.

Exit 3, by message:

- `sent; the hosts take the token once it mines`: run `borg confirm`
  after the next block.
- `a token of the organization is not yet mined`: the same; then run the
  command again.
- `sent; a carrier waits for its funding tree to mine`: the same.

## 16. Where to go next

- [usage.md](usage.md): every command and exit code.
- [configuration.md](configuration.md): every setting.
- [limits.md](limits.md): every default and cap, and why.
- [host.md](host.md): run a host.
- [spec.md](spec.md) and [frozen.md](frozen.md): the records, and what
  cannot change once published.
