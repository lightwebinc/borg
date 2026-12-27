# The borg command

`borg` runs an organization of version 2 ([spec.md](spec.md)), named
`[hall, origin]`, from a home: its chain, its roll of grants, its signers
and its groups. It holds no key. The root key is the identity key of a
BRC-100 wallet (BSV Desktop or a wallet service); every signature, every
epoch key wrap and every fee payment is a call to that wallet. What it
sends it reads back through borg's reader, which checks every host answer
against the home's own headers and spend source.

The version 1 commands are retired; this command reads and writes version
2 only. Every setting is in [configuration.md](configuration.md).

## The home

| File | What it holds |
| --- | --- |
| `borg.json` | the settings below, and the origin of each organization made, by hall |
| `fee-coins.jsonl` | each fee coin the wallet paid, kept before it is spent |
| `fee-returns/TXID.json` | each `fees return`: the payment handed to the wallet |
| `journal.jsonl` | every transaction built, before it is sent (resent after a crash) |
| `lock`, `lease` | one command at a time, one host at a time (`-take-lease` moves it) |

The home is `-home`, else `$BORG_HOME`, else `~/.borg`.

## Commands

| Command | What it does |
| --- | --- |
| `init` | create the home; keeps the global flags given with it |
| `hall new <name>` | a hall `<name>_<suffix>`, its topic and the `BORG_HALLS` line; the home's hall if it has none |
| `confirm` | send what the journal holds unsent, confirm what was sent; exit 3 while any is unconfirmed |
| `fees return [-yes] [-redeliver TXID]` | pay the home's mined, unspent fee coins back to the wallet ([Fees](#fees)); without `-yes` it prints what it would pay |
| `org create <name> [-public] [-recovery KEY]` | the chain tree and the first token; opaque unless `-public` |
| `org show [-name NAME]` | the organization as the reader verifies it. A home with none in the hall (a wallet restored into an empty home) finds it through the hosts: the origins under the wallet's identity key, each read and verified, kept only when the wallet is its root and made it (the root of its first token); one is recorded in the home, several are refused until `-name` picks one, and one another key made is listed, never recorded (`org use -yes` follows it) |
| `org add <key>... -group G [-expiry DUR]` | grant each key not yet a member (default one year), add it to G in a new epoch |
| `org remove <key>... [-group G]` | leave G in a new epoch; without `-group`, every group and the roll |
| `group create <name> [-member KEY]... [-rotate-on-join=false] [-rotate-every BLOCKS]` | a group with a fresh epoch key wrapped to each member; its epoch age limit is 4,320 blocks (about 30 days) unless `-rotate-every` says otherwise, 0 for none. The name `index` is reserved: a principal chain finds its index group by it |
| `group list` | each group: id, name, epoch, members |
| `group rotate <G>` / `group rotate -all` `[-rotate-every BLOCKS]` | a new epoch with the same members; `-all` after a handover or a recovery; `-rotate-every` sets the epoch age limit from this record on (default: kept); with `-all` it leaves the index group's alone (none, by design: only its members seal to it) |
| `group replace <G> [-member KEY]...` | fork the group: its tip record leaves the set, a record of the same gseq takes its place, the epoch above the one removed |
| `device pair (<key> \| -device-wallet URL) [-group G]...` | grant a device, name it a signer with the device permissions, add it to groups; refused without a recovery key |
| `device out <key>` | put a device out: signer, every group, the roll |
| `org due [-within DUR] [-apply]` | list the grants on the roll that have expired, or expire within `-within` (default 30 days); `-apply` takes each member whose grants have all expired out of every group (a new epoch each) and off the roll, and drops an expired grant of a member who holds a later one. An expired device is also no longer a signer, as `device out` does. A grant is due once readers stop counting it: its expiry plus 300 seconds of clock skew. A roll entry whose grant no host answers makes the run incomplete (exit 3) and nothing is removed. An opaque organization's readers cannot see an expiry, so a timer runs `org due -apply`. There, a grant a signer or device issued without a reveal reads as `unknown`: the root cannot read its expiry, and `org due` never removes it, so give such grants short expiries |
| `org resume [-base TXID] [-drop-signer KEY]...` | the root takes back a halted chain (or drops steps after base): a root token on the anchor alone; a dropped signer also leaves every group (a new epoch each) and the roll |
| `org recover -recovery-wallet URL [-from TXID] [-to-wallet URL] [-new-recovery KEY]` | a recovery token: recover-to-self (a new recovery key), or a new root; readers act on it 6 blocks deep |
| `org handover -to-wallet URL` | the root moves to another wallet's key; the home takes that wallet |
| `org use [-yes] <origin>` | on a device's own home (its own wallet, `init` with the same hall): the organization it signs for; on a root's home, the organization to follow when `org show` names several or one this wallet did not make. `-yes` is required for one rooted at this wallet's key that it did not make (a handover or a recovery to it), or whose maker the read does not show |
| `org step -drop-signer KEY...` | on a device's home: a signer's step (quorum 1) dropping signers, itself too, within `borg/drop/signer`; the root then rotates the groups the dropped key was in |
| `org halt -confirm HALT` | on a device's home: spend the tip's token output to no token (quorum 1 only). Every signer stops; the root resumes with `org resume [-drop-signer KEY]` |
| `role define <role> -permission P...` | a role (policy kind 0) |
| `bind <role> (-to KEY\|GROUP \| -to-org HALL:ORIGIN[:GROUP]) [-expiry DUR] [-permission P]...` | bind a role: kind 1 to a key or group, kind 2 to another organization (another hall too) |
| `unbind <commitment>` | take a policy record off the set |
| `policy list` | the policy set as the reader verifies it |
| `signer add <key> -permission P...` | name a signer, quorum 1 |
| `signer drop <key>` | a signer no more; quorum 0 with none left |
| `close -confirm CLOSE` | close the chain: no signers, every set empty |
| `version` | the version |

A group is named by its 32 hex digit id or by its name.

Every change is one root token signed by the root. Every group change
begins a new epoch with a fresh key, so the root never needs an older key
back. A command refuses while a token of the organization is unmined: wait
for the block, run `borg confirm`, then run it again.

`org show` gives each group's epoch age limit and how old its current
epoch is. A sender refuses an epoch older than the limit, so:

- a group whose members do not change stops taking senders once its
  epoch passes the limit (4,320 blocks, about 30 days, by default), until
  someone runs `group rotate`;
- a sender reads mined tokens only: a new group is sealed to from the
  block that mines its token, and after a rotation (`group rotate`, or an
  addition under rotate-on-join) senders seal to the epoch before it until
  that block. Rotate before the limit, not at it.

A group made by borg 0.14.3 or earlier has no limit; `org show` says so
and how to set one (`group rotate <G> -rotate-every 4320`).

`org show` raises alerts: a halt (the tip's token output spent by
something that is not a step), a root token that is not this wallet's,
groups whose current epoch an older root began (rotation due after a
handover or a recovery), and groups whose current epoch is within a tenth
of its age limit (rotation due) or past it (rotation overdue: senders
refuse it).

Refusals: a signer when the organization has no recovery key; a grant
without its reveal in a transparent organization (R145); `close` without
`-confirm CLOSE`.

## The index grid

Every b-app keeps an organization of one (bcommon `principal`): its devices
seal the app's units into index pages and commit them on a grid, each device
at the grid point (every 36 blocks) plus its place among the signers. The
`index` commands act on an application home (`-app-home DIR`), as the app
would. The device key stays where `principal` keeps it, in that home. The
spine's journal (`borg-spine.jsonl`) and fee coins (`fee-coins.jsonl`) are
kept there too.

| Command | What it does |
| --- | --- |
| `index show -app-home DIR [-name N]` | one step, then the hall, root, device, code, position, queued and committed counts |
| `index step -app-home DIR [-name N]` | one step: find, mint or join the organization; commit what the grid makes due |
| `index record -app-home DIR -app A -unit U -key KEY -label L` | queue a unit |
| `index pair "<hall> <origin>" -app-home DIR` | a device with its own wallet joins another's index; prints its key |
| `index admit <device key> -app-home DIR` | on a device of the root's wallet: admit a paired device |
| `index confirm -app-home DIR` | send what the spine holds unsent, confirm what was sent |

A second device on the root's wallet joins by itself on its first step. A
device with another wallet pairs with the code `index show` prints, and the
root admits it.

Every index verb first sends what the spine holds unsent (a tree whose fee
coin had not yet reached the node, a token that waited for its block) and
confirms what was sent, as `confirm` does for a home. The hosts take a
token only once it is mined; until then they read the organization as it
was before it. So while the spine holds a token the hosts have not taken,
an index verb that left one waiting, or failed only because the hosts do
not hold it yet, exits 3: run it again after the next block. Any other
error keeps its own exit code. Nothing is built on the organization
meanwhile, and a mint waiting there is not made again. A transaction no
node takes for 6 blocks (an input that never arrives) is given up, with a
notice, and what rests on it with it.

A journal (the home's, or the spine of an application home) is open in one
process at a time: a second `borg` on the same home or application home is
refused until the first exits.

## Global flags

| Flag | Meaning |
| --- | --- |
| `-home DIR` | the home |
| `-hall HALL` | the hall (default: the home's) |
| `-wallet URL` | the BRC-100 wallet, on loopback: `json+http://` for BSV Desktop's JSON interface, `http://` for a wallet service's wire (default `http://localhost:3321`) |
| `-hosts URLS` | overlay hosts, comma separated, two or more |
| `-min N` | hosts that must take a submission (default 2) |
| `-chain SPEC` | the chain view (`asset:URL`, `woc:main`, ...) |
| `-header-url SPEC` | the header source every proof is checked against |
| `-network NET` | the header source's network, `main`, `test` or `regtest`: the proof-of-work floor its headers are held to (default: what the source's kind implies, `main` for `chaintracks:`, `arcade:`, `bhs:` and `wallet:`). A local `bheaderd` on a regtest chain is `-header-url arcade:http://127.0.0.1:8090 -network regtest` |
| `-settle URLS` | nodes to broadcast to: `rpc:URL`, comma separated. RPC basic auth comes from `BORG_RPC_USER` and `BORG_RPC_PASS`, or from the URL (`rpc:http://user:pass@host:port/`, then kept in `borg.json`); it never appears in output |
| `-fee-amount N` | satoshis one wallet payment for fees brings in (default 2000) |
| `-timeout DUR` | per request (default 30s) |
| `-devchain` | a home on a local devchain: trusts its native header source through its asset API |
| `-take-lease` | move the home's lease to this host |
| `-v` | verbose |

**The spend source** must keep spent outputs for at least 1,008 blocks (the
recovery window) plus margin. A node with shorter retention makes
organizations older than its retention unreadable, and the reader fails
closed. Teranode's default `global_blockHeightRetention` is 288 blocks,
too short: set it to 2016 or more on a node borg reads.

## Fees

Fees come from the wallet. A fee coin is a P2PKH output to a child of the
wallet's identity key (BRC-42, protocol `borg fee`), which only the wallet
signs for. The change of each transaction goes back to that script, and
the next fee spends it: mined change first; with none, change the network
took (broadcast or sent) and has not mined yet, while the chain of
unmined journaled transactions it ends is at most 10 long (well inside the
25 unconfirmed ancestors the most cautious node policy relays). Change of a
transaction only built, or void, or below one, or of a carrier (never
mined), is never spent; if an unmined parent is later refused, the
transaction on it is refused too and its fee coin freed, as for any void.
So a home that changes its organization several times between blocks no
longer asks the wallet for a coin each time. The cost: a refused or
replaced unmined parent now voids every tree, token and halt built on its
change after it, where before only what spent its own outputs was void. Each coin the wallet pays is written to
`fee-coins.jsonl` in the home before it is used, so a coin whose spender
never reached the journal (a crash) is used again, not paid for twice.
With no coin left, the wallet is asked
to pay `-fee-amount` to the script (createAction; the wallet asks its user
first).

`borg fees return` pays the home's unspent fee coins back to the wallet:
one BRC-29 payment to the wallet's identity key, handed over with
internalizeAction. Only mined coins that no journaled transaction holds
are paid (run `borg confirm` first); change not mined yet, and a wallet
payment with no block, wait for a later return. Without `-yes` it prints
what it would pay. The payment is journaled (kind `return`) before it is
sent, so `borg confirm` sends it again and confirms it, and the funder
counts its coins spent; its notice is `fee-returns/TXID.json`, and
`fees return -redeliver TXID` hands it to the wallet again. The next
command that needs a fee asks the wallet for a new coin. An index spine's
fee coins (in the application home) are not returned by it.

## On devchain

`cmd/devchain` serves a node RPC at `/rpc`, an asset API and a native
header source at one URL. A home on it:

```sh
borg -home /tmp/borg-dev -hall acme_example -hosts http://host-a.example:8080,http://host-b.example:8080 \
  -chain asset:http://127.0.0.1:18332 -header-url http://127.0.0.1:18332 \
  -settle rpc:http://127.0.0.1:18332/rpc -devchain init
```

A native header source carries no header fields to check, so a home
refuses one unless it is marked `-devchain`; only then is the hash of a
block by height the devchain's asset API's. A header service is never
replaced by the node: a header that does not check is an error.

## Exit codes

0 done; 1 refused; 2 usage, configuration, local or transport error; 3
incomplete (sent, not yet seen back, or a token pending; or journaled and
not yet taken by the network, such as a node that has not seen a fee
coin's parent yet: `borg confirm` sends it again).

A read of the organization follows the same rule. One the reader cannot
answer yet (a token not yet mined, deep or with the hosts, a spend the
node still holds, a spend source a block behind) exits 3: run `borg
confirm` (or `borg index confirm`) after the next block and again. One
whose evidence fails a check (a rollback, a proof that does not verify
against the home's headers, a spender of another chain) exits 1: waiting
does not mend it. Headers, a spend source or hosts that do not answer
exit 2, and so does a spend source more than 6 blocks behind the home's
headers. A proof more than 6 blocks above the home's header tip fails a
check (exit 1).

Exit 3 that keeps repeating for more than about 6 blocks is an alarm, not
a wait: a token that never reaches the hosts, or a host or spend source
holding the home back. Look at `borg confirm` and the hosts before
running again.
