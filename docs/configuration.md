# Configuration

Every setting of the `borg` command, from the code (`cmd/borg`). The
overlay host's environment (`BORG_HALLS`, `BORG_STATE_DIR`,
`BORG_HEADERS_URL` and the rest) is in [host.md](host.md#configuration).

## Where settings come from

Settings are global flags, given before the command. `borg init` writes
the ones given with it to the home's `borg.json`; every later command
reads `borg.json`, and a flag given on its command line wins over the
home's value for that run. There is no other config file, and borg reads
no `BORG_<KEY>` variables.

```console
$ borg -hall example_qzxkvbmwtr -wallet json+http://127.0.0.1:3321 \
    -hosts https://host-a.example.com,https://host-b.example.com \
    -header-url arcade:https://headers.example.com -chain asset:https://node.example.com \
    -settle rpc:https://node.example.com/ init
$ borg org show                         # reads borg.json
$ borg -timeout 1m org show             # this run only
```

The home is `-home DIR`, else `$BORG_HOME`, else `~/.borg`.

| File | What it holds |
| --- | --- |
| `borg.json` | the settings below, the origin of each organization the home made (by hall), and a wallet waiting on a handover or recovery token |
| `journal.jsonl` | every transaction built, before it is sent |
| `fee-coins.jsonl` | each fee coin the wallet paid, kept before it is spent |
| `fee-returns/TXID.json` | each `fees return`: the payment handed to the wallet |
| `lock`, `lease` | one command at a time, and the host that uses the home ([usage.md](usage.md#the-home)) |

The home holds no key: the root key is the identity key of the wallet.

## Global flags

| Flag | `borg.json` key | Default | Meaning |
| --- | --- | --- | --- |
| `-home DIR` | none | `$BORG_HOME`, else `~/.borg` | the home |
| `-hall HALL` | `hall` | none | the hall, `<name>_<suffix>` (`borg hall new` makes one) |
| `-wallet URL` | `wallet` | `http://localhost:3321` | the BRC-100 wallet, on loopback: `json+http://127.0.0.1:3321` for BSV Desktop's JSON interface, `http://` for a wallet service's wire |
| `-hosts URLS` | `hosts` | none | overlay hosts, comma separated, two or more independent ones |
| `-min N` | `min` | 2 | hosts that must take a submission |
| `-header-url SPEC` | `header_url` | none | the header source every proof is checked against ([header sources](#header-sources)) |
| `-network NET` | `network` | what the source's kind implies | the header source's network, `main`, `test` or `regtest`: the proof-of-work floor its headers are held to |
| `-chain SPEC` | `chain` | none | the chain view: transactions, proofs and spends ([chain views](#chain-views)) |
| `-settle URLS` | `settle` | none | nodes to broadcast to, `rpc:URL`, comma separated ([broadcast](#broadcast)) |
| `-fee-amount N` | `fee_amount` | 2000 | satoshis one wallet payment for fees brings in ([usage.md](usage.md#fees)) |
| `-timeout DUR` | `timeout` | 30s | per request |
| `-devchain` | `devchain` | off | a home on a local devchain: its native header source is trusted for block hashes through its asset API |
| `-take-lease` | none | off | move the home's lease to this host, once |
| `-v` | none | off | verbose |

A command that reaches the network needs `-hosts`, `-header-url`,
`-chain` and `-settle`: a home without the last three exits 2 naming
them. They have no default, because a default would send an
organization's records to a server nobody chose.

## Header sources

| `header_url` | Source |
| --- | --- |
| `chaintracks:https://host/v2` | a chaintracks v2 service, public or your own |
| `arcade:https://host` | the chaintracks server an arcade installation embeds; also `bheaderd`'s chaintracks routes (`arcade:http://127.0.0.1:8090`) |
| `bhs:https://host:8080` | a block-headers-service |
| `woc:main`, `woc:test` | the public WhatsOnChain API |
| `wallet:http://127.0.0.1:3321` | the headers a BRC-100 wallet itself follows |
| `http://host:port` | a native source (an overlay bridge's `/v1` routes, a devchain): refused unless `-devchain`, because it carries no header fields to check |

Every header is held to the proof of work its bits claim. `chaintracks:`,
`arcade:`, `bhs:` and `wallet:` imply mainnet: give `-network regtest` or
`-network test` for another chain.

## Chain views

| `chain` | Reads |
| --- | --- |
| `asset:https://node.example.com` | a Teranode node's asset API for everything |
| `woc:main`, `woc:test` | WhatsOnChain for transactions, proofs and spends |
| `asset:URL,woc:main` | a node, and WhatsOnChain for what the node lacks |

A list is comma separated, and an entry may name the one method it
serves (`tx=`, `proof=`, `spend=`, `known=`). An "unspent" answer is read
as of the chain view's own best block, so a node of your own is the better
spend source.

The spend source must keep spent outputs for at least 1,008 blocks (the
recovery window) plus margin. Teranode's default
`global_blockHeightRetention` is 288 blocks, too short: set it to 2016 or
more on a node borg reads.

## Broadcast

`-settle` takes `rpc:URL` entries only: a node's JSON-RPC
`sendrawtransaction`. Basic auth comes from `BORG_RPC_USER` and
`BORG_RPC_PASS`, or from the URL (`rpc:https://user:pass@node.example.com/`,
which is then kept in `borg.json`). It never appears in output.

## Environment variables

| Variable | Effect |
| --- | --- |
| `BORG_HOME` | the home when `-home` is not given |
| `BORG_RPC_USER`, `BORG_RPC_PASS` | basic auth for `-settle rpc:` when the URL carries none |

## Command flags

`borg <command> -h` prints them.

| Command | Flag | Default | Meaning |
| --- | --- | --- | --- |
| `fees return` | `-yes` | off | pay; without it, print what would be paid and spend nothing |
| `fees return` | `-redeliver TXID` | none | hand an earlier return to the wallet again |
| `org create` | `-public` | off | a transparent organization: every grant carries its reveal |
| `org create` | `-recovery KEY` | none | the recovery key (hex); without one no signer can be named |
| `org show` | `-name NAME` | none | a home with no organization in the hall finds the one of this name |
| `org add` | `-group G` | none | the group (id or name) |
| `org add`, `group create`, `device pair` | `-expiry DUR` | `8760h` (one year) | how long each new grant runs |
| `org remove` | `-group G` | none | the group; without it, every group and the roll |
| `org resume` | `-base TXID` | the tip | the last token kept |
| `org resume`, `org step` | `-drop-signer KEY` | none | a signer to put out; repeatable |
| `org recover` | `-recovery-wallet URL` | none | the wallet of the recovery key |
| `org recover` | `-from TXID` | the latest | the root token whose recovery anchor is spent |
| `org recover` | `-to-wallet URL` | this home's wallet | the wallet of the new root |
| `org recover` | `-new-recovery KEY` | the one named now | the new recovery key |
| `org handover` | `-to-wallet URL` | none | the wallet of the new root |
| `org use` | `-yes` | off | follow an organization rooted at this wallet's key that another key made, or whose maker the read does not show |
| `org halt` | `-confirm HALT` | none | must be the literal `HALT` |
| `org due` | `-within DUR` | `720h` | also list grants that expire within this long |
| `org due` | `-apply` | off | remove what is due now |
| `group create` | `-member KEY` | none | a member's key; repeatable |
| `group create` | `-rotate-on-join` | on | every addition begins a new epoch |
| `group create` | `-rotate-every BLOCKS` | `4320` | the epoch age limit, about 30 days; 0 for none. A sender stops sealing to an older epoch |
| `group rotate` | `-all` | off | every group: after a handover or a recovery |
| `group rotate` | `-rotate-every BLOCKS` | kept | set the epoch age limit from the new epoch on; 0 for none |
| `group replace` | `-member KEY` | the current members | a member after the replace; repeatable |
| `device pair` | `-device-wallet URL` | none | the device's own wallet, in place of its key |
| `device pair` | `-group G` | none | a group the device joins; repeatable |
| `signer add`, `role define` | `-permission P` | none | a permission it holds; repeatable |
| `bind` | `-to ID` | none | a key (66 hex digits), or a group of this organization (id or name) |
| `bind` | `-to-org HALL:ORIGIN[:GROUP]` | none | another organization's members, or one of its groups |
| `bind` | `-expiry DUR` | none | how long the binding runs |
| `bind` | `-permission P` | none | keep only these of the role's permissions; repeatable |
| `close` | `-confirm CLOSE` | none | must be the literal `CLOSE` |
| `index ...` | `-app-home DIR` | none | the application home principal keeps its state in; required |
| `index ...` | `-name N` | principal's default | the principal's name |
| `index record` | `-app`, `-unit`, `-key`, `-label` | none | the app (1 to 16 bytes), the unit (1 to 128 bytes), the unit's public key (compressed hex) and its label |

## The container image

`ghcr.io/lightwebinc/borg` (built locally by `make docker-build`) is the
static binary on a distroless nonroot base, entrypoint `borg`. The home is
`/home/nonroot/.borg`: mount a named volume there. Settings are flags, as
anywhere else, kept by `init` in the volume's `borg.json`. The wallet
answers on loopback only, so run the container where the wallet runs, on
the host's network. Licenses are in `/usr/share/doc/borg/`.

```console
$ docker run --rm --network host -v borg-home:/home/nonroot/.borg \
    ghcr.io/lightwebinc/borg org show
```

The home's lease names the host that uses it by its host name. On the
host's network the container takes the host's name, so the lease stays
the same across containers; a container on a network of its own gets a
new name each time unless it is given a fixed `--hostname`. Run one
command with `-take-lease` when the home moves to another host.

A bind mount keeps the host directory's owner: make it writable by uid
65532, or run with `--user`. `ghcr.io/lightwebinc/borg-devchain` (the
`devchain` build target) is the sandbox's local regtest chain. The overlay
host is the `overlay-engine` image with the borg module
([host.md](host.md)).
