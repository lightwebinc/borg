# The borg command

`borg` runs an organization of version 2 ([spec.md](spec.md)), named
`[hall, origin]`, from a home: its chain, its roll of grants, its signers
and its groups. It holds no key. The root key is the identity key of a
BRC-100 wallet (BSV Desktop or a wallet service); every signature, every
epoch key wrap and every fee payment is a call to that wallet. What it
sends it reads back through borg's reader, which checks every host answer
against the home's own headers and spend source.

The version 1 commands are retired: the lab is disposable and borg is
green field, so nothing runs both.

## The home

| File | What it holds |
| --- | --- |
| `borg.json` | the settings below, and the origin of each organization made, by hall |
| `fee-coins.jsonl` | each fee coin the wallet paid, kept before it is spent |
| `journal.jsonl` | every transaction built, before it is sent (resent after a crash) |
| `.lock`, lease | one command at a time, one host at a time (`-take-lease` moves it) |

The home is `-home`, else `$BORG_HOME`, else `~/.borg`.

## Commands

| Command | What it does |
| --- | --- |
| `init` | create the home; keeps the global flags given with it |
| `hall new <name>` | a hall `<name>_<suffix>`, its topic and the `BORG_HALLS` line; the home's hall if it has none |
| `confirm` | send what the journal holds unsent, confirm what was sent; exit 3 while any is unconfirmed |
| `org create <name> [-public] [-recovery KEY]` | the chain tree and the first token; opaque unless `-public` |
| `org show` | the organization as the reader verifies it |
| `org add <key>... -group G [-expiry DUR]` | grant each key not yet a member (default one year), add it to G in a new epoch |
| `org remove <key>... [-group G]` | leave G in a new epoch; without `-group`, every group and the roll |
| `group create <name> [-member KEY]... [-rotate-on-join=false]` | a group with a fresh epoch key wrapped to each member |
| `group list` | each group: id, name, epoch, members |
| `group rotate <G>` | a new epoch with the same members |
| `signer add <key> -permission P...` | name a signer, quorum 1 |
| `signer drop <key>` | a signer no more; quorum 0 with none left |
| `close -confirm CLOSE` | close the chain: no signers, every set empty |
| `version` | the version |

A group is named by its 32 hex digit id or by its name.

Every change is one root token signed by the root. Every group change
begins a new epoch with a fresh key, so the root never needs an older key
back. A command refuses while a token of the organization is unmined: wait
for the block, run `borg confirm`, then run it again.

Refusals: a signer when the organization has no recovery key; a grant
without its reveal in a transparent organization (R145); `close` without
`-confirm CLOSE`.

## Global flags

| Flag | Meaning |
| --- | --- |
| `-home DIR` | the home |
| `-hall HALL` | the hall (default: the home's) |
| `-wallet URL` | the BRC-100 wallet (default `http://localhost:3321`) |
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

## Fees

Fees come from the wallet. A fee coin is a P2PKH output to a child of the
wallet's identity key (BRC-42, protocol `borg fee`), which only the wallet
signs for. The change of each transaction goes back to that script, and
the next fee spends it once mined. Each coin the wallet pays is written to
`fee-coins.jsonl` in the home before it is used, so a coin whose spender
never reached the journal (a crash) is used again, not paid for twice.
With no coin left, the wallet is asked
to pay `-fee-amount` to the script (createAction; the wallet asks its user
first).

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
