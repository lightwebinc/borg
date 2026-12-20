# Examples

Task-oriented commands for an organization on a network. Every command and
flag here is the code's own; keys, txids and origins are placeholders, and
output lines are abbreviated with `…`. The concepts are in
[user-guide.md](user-guide.md), every setting in
[configuration.md](configuration.md), every command in
[usage.md](usage.md). [QUICKSTART.md](../QUICKSTART.md) runs the same
steps on one machine with no coin.

## 1. What you need

| For | You need |
| --- | --- |
| running an organization | a BRC-100 wallet holding a little BSV, on the same machine (it answers on loopback only); its identity key becomes the root |
| reading and broadcasting | a header source (`-header-url`), a chain view (`-chain`) and one or more nodes to broadcast to (`-settle rpc:URL`) |
| hosts | two or more overlay hosts on the `overlay-engine` image with the borg module, carrying your hall ([host.md](host.md)) |
| members | each member's key: the identity key of the member's own BRC-100 wallet. Members need no coin |

## 2. Make a home

`init` keeps the global flags given with it in the home's `borg.json`:

```console
$ borg -wallet json+http://127.0.0.1:3321 \
    -hosts https://host-a.example.com,https://host-b.example.com \
    -chain woc:main -header-url woc:main -settle rpc:https://node.example.com/ init
home     /home/you/.borg
root     02c6…09ee5 (the wallet's identity key)
```

`json+http://` is a desktop wallet's JSON interface (BSV Desktop);
`http://` is the wallet wire of a wallet service. The home holds no key:
it can be lost and made again (section 11).

## 3. Make a hall and give it to your hosts

```console
$ borg hall new example
hall     example_qzxkvbmwtr
topic    tm_borg_example_qzxkvbmwtr
BORG_HALLS=example_qzxkvbmwtr
```

The home takes the hall when it has none. Each host adds it to
`BORG_HALLS` and the topic to `OVERLAY_TOPICS` ([host.md](host.md)).

## 4. Create the organization

```console
$ borg org create 'Example' -recovery 03a1…77c2
hall     example_qzxkvbmwtr
origin   9a3e…00000000
token    7c1d… (seq 0)
$ borg org show
hall     example_qzxkvbmwtr
origin   9a3e…00000000
name     Example
root     02c6…09ee5
recovery 03a1…77c2
opaque   true
status   live
…
```

The organization is `[hall, origin]`: the origin is the outpoint its first
token spent. The recovery key is a second wallet's identity key, kept
apart; without one no signer can be named. `-public` makes a transparent
organization, whose grants carry their reveal.

## 5. Groups and members

```console
$ borg group create engineering -member $ALICE
grant    03…
group    5be0… engineering epoch 0, 2 members
token    … (seq 1)
$ borg org add $BOB $CAROL -group engineering
grant    02…
grant    03…
group    5be0… engineering epoch 1, 4 members
token    … (seq 2)
$ borg org remove $BOB -group engineering     # leave this group: a new epoch
$ borg org remove $CAROL                      # every group and the roll
$ borg group rotate engineering               # a new epoch, the same members
$ borg org due -apply                         # members whose grants expired: from a timer
$ borg group list
5be0… engineering epoch 4
  02… custody
  03…
```

Each change is one root token signed by the root's wallet, and every group
change begins a new epoch with a fresh key wrapped to the members who
remain. The root's custody key, marked in `group list`, is a member of
every group: the tooling adds it, refuses to remove it, and after a
handover or a recovery `group rotate -all` replaces the old root's with the
new one's. A key not yet on the roll is granted first (for one year unless
`-expiry` says). A group is named by its name or its 32 hex digit id.

## 6. Roles and bindings

```console
$ borg role define releaser -permission bsecret/release/payroll -permission 'bstore/get/*'
$ borg bind releaser -to engineering                     # every current member of the group
$ borg bind releaser -to $DEV -permission 'bstore/get/*'  # one key, narrowed
$ borg bind releaser -to-org example_qzxkvbmwtr:<origin>:<group id> -expiry 720h
$ borg policy list
<commitment> kind 0 role releaser to  permissions bsecret/release/payroll,bstore/get/* expiry …
…
$ borg unbind <commitment>                                # take a record off the set
```

`-to-org` binds a role to another organization's members, or one of its
groups, in this hall or another. `-permission` on `bind` keeps part of the
role and never widens it. A service decides with borg's `enforce` package
([packages.md](packages.md)).

## 7. A device as a signer

A signer signs steps within the `borg/` permissions the record gives it.
On the root's home, with the device's wallet reachable:

```console
$ borg device pair -device-wallet http://127.0.0.1:3322 -group engineering
grant    03…
group    5be0… engineering epoch 5, 3 members
device   03… paired
token    … (seq …)
```

On the device's own home (its own wallet, `init` with the same hall):

```console
$ borg org use <origin>
using <origin> as signer 1, key 03…
$ borg org step -drop-signer <another signer's key>
```

`borg signer add <key> -permission P...` names any signer;
`borg signer drop <key>` and `borg device out <key>` put one out (`device
out` also takes the key out of every group and off the roll).

## 8. Halt and resume

With a quorum of 1, a signer can stop every signer:

```console
$ borg org halt -confirm HALT             # on a device's home
$ borg org resume -drop-signer <its key>  # on the root's home: the root takes the chain back
```

A resume spends the anchor only the root holds. `-base TXID` keeps the
state of an earlier token and drops the steps after it.

## 9. A new root

Hand the root to another wallet:

```console
$ borg org handover -to-wallet http://127.0.0.1:3323
handover to 03…
next     once mined: borg group rotate -all (the home now uses the new wallet)
token    … (seq …)
$ borg confirm                 # after the next block, if the token waited
$ borg group rotate -all
```

With a stolen or lost root key, the recovery key hands the chain on:

```console
$ borg org recover -recovery-wallet http://127.0.0.1:3324 -to-wallet http://127.0.0.1:3323
$ borg group rotate -all
```

Readers act on a recovery token 6 blocks deep. Without `-to-wallet` it is
recover-to-self: the same root and a new recovery key (`-new-recovery`).

## 10. A token that waits for its block

The hosts take a token only once it is mined. On a network a change
usually ends with exit 3:

```console
$ borg org add $DAVE -group engineering
…
borg: sent; the hosts take the token once it mines: run borg confirm after the next block
$ echo $?
3
$ borg confirm        # after the next block
confirmed 2
```

Until it is taken, every other change refuses and asks for `confirm`.

## 11. Lose the home, keep the organization

```console
$ borg -wallet json+http://127.0.0.1:3321 -hall example_qzxkvbmwtr -hosts … \
    -chain woc:main -header-url woc:main -settle rpc:https://node.example.com/ init
$ borg org show
borg: found the organization 9a3e…00000000 in example_qzxkvbmwtr through the hosts; recorded in this home
…
```

The hosts name the organizations whose spine has had the wallet's key as
its root; the home records one only when this wallet made it (its first
token's root). `org show -name NAME` picks one when the wallet roots
several. When an origin of that name is past the node's retention, or the
only match was made by another key and handed or recovered to this one,
nothing is recorded: the command lists the origins with their makers,
and `borg org use ORIGIN` follows the one you choose (`-yes` for one
another key made).

## 12. An application's index

An application keeps an organization of one (bcommon `principal`) in its
own home. The `index` commands act on that home as the application would:

```console
$ borg index step -app-home /var/lib/example-app
$ borg index record -app-home /var/lib/example-app -app example -unit site-1 -key 02… -label site
$ borg index show -app-home /var/lib/example-app
```

## 13. Close the organization

```console
$ borg close -confirm CLOSE      # no signers, every set empty; cannot be undone
```

## 14. In a container

The image is the command alone; the wallet answers on loopback, so run
it where the wallet runs ([configuration.md](configuration.md#the-container-image)):

```console
$ docker run --rm --network host -v borg-home:/home/nonroot/.borg \
    ghcr.io/lightwebinc/borg org show
```

## 15. Exit codes in scripts

| Code | Meaning |
| --- | --- |
| 0 | done |
| 1 | refused: the evidence or a rule refuses what was asked |
| 2 | usage, configuration, local or transport error |
| 3 | incomplete: sent and not yet seen back, or not yet taken by the network; run `borg confirm` after the next block |

```console
$ borg confirm || [ $? -eq 3 ]      # from a timer: exit 3 (a wait) passes, 1 and 2 fail
```
