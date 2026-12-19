# Quickstart

borg runs an organization: a root, a roll of members, and groups whose
keys change whenever their membership does. The `borg` command holds no
key of its own. The organization's root key is the identity key of a
BRC-100 wallet, and every signature and every fee is a call to that
wallet.

Two ways in. **In the local sandbox** (below) everything runs on one
machine with Docker, and a stand-in chain pays the wallet, so no coin is
needed. **On a network** you use your own wallet and overlay hosts that
carry your hall.

## The local sandbox

In about five minutes, on one machine: start a stand-in chain, two overlay
hosts and one wallet per person; create an organization; make a group,
add a member, remove one; then lose the organization's home and find the
organization again from the wallet alone.

You need [Docker](https://docs.docker.com/get-docker/) with Compose and a
checkout of this repository. Nothing the stand-in chain makes is money: it
is for trying borg, never for a network.

What runs (`deploy/quickstart/compose.yaml`):

| Service | What it is |
| --- | --- |
| `chain` | a stand-in chain: node, broadcaster and header source in one; it mines every transaction at once |
| `host-a`, `host-b` | two overlay hosts (the `overlay-engine` image) that carry the hall `example_qzxkvbmwtr` |
| `org`, `alice`, `bob` | one container per person: a BRC-100 wallet and the `borg` command beside it. `org`'s wallet is the organization's root |

Each wallet answers only inside its own container, so every command runs
there: `docker compose exec org borg ...` is the organization at work,
`docker compose exec alice borg ...` is Alice.

### 1. Start everything

```console
$ cd deploy/quickstart
$ docker compose up -d --build --wait
```

The first run builds the wallet and the chain (a few minutes) and pulls the
host image. `--wait` returns once the hosts and the wallets answer.

### 2. Pay the organization's wallet

The stand-in chain pays a wallet the way any payer would: it mines a block
reward, waits for it to mature, and hands the wallet a payment to its
identity key.

```console
$ docker compose exec org devchain fund -chain http://chain:8080 -wallet http://127.0.0.1:3301 -sats 1000000
paid 1000000 sat to the wallet of 02… in 4f1c…, mined at height 801; the wallet took it
```

Only the organization pays fees. Members need no coin.

### 3. A home for each person

A home keeps the settings below and a journal of what borg sends. The
settings name the hall, the wallet, the two hosts and the chain.

```console
$ FLAGS="-hall example_qzxkvbmwtr -wallet http://127.0.0.1:3301
    -hosts http://host-a:8280,http://host-b:8280
    -chain asset:http://chain:8080 -header-url http://chain:8080
    -settle rpc:http://chain:8080/rpc -devchain"
$ for who in org alice bob; do docker compose exec $who borg $FLAGS init; done
home     /home/nonroot/.borg
root     03… (the wallet's identity key)
...
```

Each `root` line is that person's key. Keep Alice's and Bob's:

```console
$ ALICE=<Alice's root key>
$ BOB=<Bob's root key>
```

### 4. Create the organization

```console
$ docker compose exec org borg org create 'Example Organization'
hall     example_qzxkvbmwtr
origin   9a3e…00000000
token    7c1d… (seq 0)
$ docker compose exec org borg org show
...
name     Example Organization
root     03…
status   live
roll     0 grants
```

The organization is named by its hall and its origin. `org show` reads it
back from both hosts and checks every answer against the chain's headers.

### 5. A group, and a member added

```console
$ docker compose exec org borg group create engineering -member $ALICE
grant    03…
group    5be0… engineering epoch 0, 2 members
$ docker compose exec org borg org add $BOB -group engineering
grant    02…
group    5be0… engineering epoch 1, 3 members
$ docker compose exec org borg group list
5be0… engineering epoch 1
  02…
  02… custody
  03…
```

Each change is one token signed by the root's wallet. Adding Bob begins
epoch 1: a fresh group key, wrapped to Alice, to Bob and to the root's
custody key, which the tooling keeps in every group.

### 6. A member removed

```console
$ docker compose exec org borg org remove $BOB
group    5be0… engineering epoch 2, 2 members
revoke   02…
$ docker compose exec org borg group list
5be0… engineering epoch 2
  02… custody
  03…
```

Without `-group`, `org remove` takes Bob out of every group and off the
roll. The output shows `engineering epoch 2, 2 members`: epoch 2's key is
wrapped to Alice and the custody key only, so what the group keeps from
now on is sealed to a key Bob was never given. (An application such as bsecret shows the refusal
itself: its quickstart serves a secret to a member and refuses a stranger.)

### 7. Lose the home, keep the organization

The home is only a cache: the key is in the wallet, and the organization
is on the hosts. Move the home away, make a new one, and ask:

```console
$ docker compose exec org mv /home/nonroot/.borg /home/nonroot/lost-home
$ docker compose exec org borg $FLAGS init
$ docker compose exec org borg org show
borg: found the organization 9a3e…00000000 in example_qzxkvbmwtr through the hosts; recorded in this home
...
```

### 8. Clean up

```console
$ docker compose down -v
```

`scripts/quickstart-check.sh` runs these steps and checks each outcome; CI
runs it on every change.

## On a network

You need:

- A BRC-100 wallet holding a little BSV: BSV Desktop, or a wallet service.
  Its identity key becomes the organization's root.
- Two or more overlay hosts that carry your hall: the `overlay-engine`
  image with the borg module ([docs/host.md](docs/host.md)).
- A header source, a chain view and a node to broadcast to
  ([docs/usage.md](docs/usage.md), "Global flags").

```console
$ borg -wallet json+http://127.0.0.1:3321 \
    -hosts https://host-a.example.com,https://host-b.example.com \
    -chain <chain view> -header-url <header source> -settle <node> init
$ borg hall new example                 # give the BORG_HALLS line it prints to your hosts
$ borg org create 'Example Organization'
$ borg group create engineering -member <a member's key>
```

A token waits for its block before the hosts take it, so a command can end
with exit 3 ("sent; the hosts take the token once it mines"): run
`borg confirm` after the next block. Every command is in
[docs/usage.md](docs/usage.md).
