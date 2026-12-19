# Architecture

How borg's pieces fit. The byte-level contract is [spec.md](spec.md); what
cannot change once published is [frozen.md](frozen.md).

## The parts

```mermaid
flowchart LR
  subgraph org["organization's machine"]
    W["BRC-100 wallet<br/>(the root key)"] --- OB["borg command"] --- OH[("home<br/>settings, journal, fee coins")]
  end
  subgraph app["an application"]
    R["reader, enforce"]
  end
  subgraph hosts["overlay hosts (replicas)"]
    H1["overlay-engine + borg module<br/>tm_borg_&lt;name&gt;_&lt;suffix&gt;, ls_borg"]
    H2["overlay-engine + borg module<br/>tm_borg_&lt;name&gt;_&lt;suffix&gt;, ls_borg"]
  end
  OB -->|"carriers, then mined tokens"| H1
  OB -->|"carriers, then mined tokens"| H2
  OB -->|"settle: node RPC"| BSV[("BSV blockchain")]
  OB -->|"chain: transactions, proofs, spends"| N["chain view<br/>woc or a node's asset API"]
  OB -->|headers| HS["header source"]
  R -->|lookups| H1
  R -->|lookups| H2
  R -->|"spends, headers"| N
  BSV -.-> N
  BSV -.-> HS
  %% The last node is an invisible spacer in the rightmost rank: the rendered
  %% viewer places its zoom and pan controls over the bottom-right corner.
  BSV ~~~ pad
  pad["&nbsp;<br/>&nbsp;<br/>&nbsp;<br/>&nbsp;<br/>&nbsp;"]:::pad
  classDef pad fill:none,stroke:none,color:transparent
```

| Part | What it is | Where |
| --- | --- | --- |
| `borg` command | the organization's tooling, one static binary. It holds no key | `cmd/borg` |
| wallet | a BRC-100 wallet whose identity key is the root (or a device's key); every signature, wrap and fee is a call to it | `-wallet` |
| home | `borg.json` (settings and the organizations made), `journal.jsonl` (what was built, before it is sent), `fee-coins.jsonl`; no secret | `~/.borg` |
| host module | the topic manager `tm_borg_<name>_<suffix>` for each hall and the lookup service `ls_borg`, mounted by the Go overlay host [overlay-engine](https://github.com/lightwebinc/overlay-engine) (its image, `OVERLAY_MODULES=borg`) | `module/`, `index/`, [host.md](host.md) |
| header source | the block headers every proof is checked against | `-header-url` |
| chain view | raw transactions, proofs, and which outputs are spent | `-chain` |
| nodes | where tokens and funding trees are broadcast, by RPC | `-settle` |
| readers | applications that read an organization by `[hall, origin]` and decide with it | `reader`, `enforce`, `hostclient`, `nodespend` ([packages.md](packages.md)) |
| `devchain` | a local stand-in chain for the quickstart and tests; nothing it mines is money | `cmd/devchain` |

The TypeScript host under `host/` and the `borg-host` image carry version
1 only.

## What lives on chain and what lives at the hosts

| Object | Mined? | What it is |
| --- | --- | --- |
| organization token | yes | one per change: the organization record, with the signers, the recovery key, and the changes to four sets (roll, policy, groups, index) and their roots |
| anchor, recovery anchor | yes, as outputs of root tokens | the anchor links root tokens into the spine and only the root spends it; the recovery anchor only the recovery key spends |
| funding tree | yes | the chain tree a first token spends, and the trees whose outputs carriers spend |
| grant | no | a BRC-52 certificate on a carrier; current while the roll commits it |
| group record | no | one change of a group (members added and removed, the epoch, the key commitment, the receiving key, the wraps) on a carrier, committed by the groups set |
| policy record | no | a role definition or a binding on a carrier, committed by the policy set |
| wrap | no | an epoch key encrypted to up to 16 members, on a carrier a group record names |
| index page | no | a sealed page of an application's index, committed by the index set |

An organization is one chain: each token spends the one before. Two
changes made at once spend the same output and only one is mined, so the
chain orders changes with no coordinator. Carriers are never mined: a host
admits one when its funding tree is proven, and a carrier counts only
while the state after the canonical tip commits it. To take one away, a
token removes its entry; no spend of a funding output revokes anything.

## The command's layers

| Layer | Package | Role |
| --- | --- | --- |
| records | `borgrec` (public) | encode, decode and check every record and script; the step rules, the fold, the walk, the permission grammar |
| reader | `reader` (public) | walk an organization to its canonical tip and its state, every transaction held to the caller's headers and every move to a spend its spend source answers |
| enforcement | `enforce` (public) | effective permissions behind one call, with a signed receipt |
| hosts | `hostclient` (public) | the `ls_borg` questions over HTTP and BRC-22 submission |
| network | `netadapter`, `nodespend` (public) | broadcast to nodes, submission counted at `-min` hosts, the chain's views from several sources |
| engine | `internal/engine2` | build and sign every token and carrier through the wallet, journal each before it is sent, resend after a crash, confirm, rebroadcast |
| journal | `internal/state2` | the home's append-only journal, held by one process at a time |
| index grid | `principalchain` (public) | bcommon's `principal.Chain` on version 2: an application's organization of one and its sealed index |
| shared | `github.com/lightwebinc/bcommon` | the wallet clients, header sources, chain views, fees (`mint`), the home lock and lease, `principal` |

## A change, end to end

1. The command reads the organization as a reader does, and refuses while
   a token of it waits for its block.
2. It builds each carrier the change needs (a grant, a group record, the
   wraps of a fresh epoch key) and the root token that commits them. Every
   signature is a wallet call. Each is **written to the journal before it
   is sent**.
3. Carriers go to the hosts first; a carrier whose funding tree has not
   mined yet waits for it.
4. The token goes to every node in `-settle` at once. The hosts take a
   token only with its own proof, so it goes to them once it is mined:
   at once on a chain that mines it at once, else the command exits 3 and
   `borg confirm` sends it after the next block.
5. A command that stopped part way leaves its work in the journal;
   `confirm`, and every later command, sends what is unsent and confirms
   what was sent. A transaction no node takes for 6 blocks is given up,
   with a notice, and so is what rests on it.

## A read, end to end

A reader asks the hosts for the organization by `[hall, origin]`, follows
the spine of root tokens to the latest one, then the steps after it to
the tip ([spec.md](spec.md) section 7), with every transaction held to its
own headers and every spend to its own spend source. It folds the sets,
takes the carriers they commit, and refuses an answer that drops a root
token it held (other than by recovery) or does not descend from the walk
it held. A host can withhold; it cannot forge.

## Funding

The wallet pays. When the home has no fee coin left, the command asks the
wallet to pay `-fee-amount` satoshis (2000 by default) to a key only the
wallet signs for (BRC-42, protocol `borg fee`), records the coin in
`fee-coins.jsonl` before it is used, and spends it for fees and funding
trees; change goes back to the same script. Fees are the network's 100 sat
per 1000 bytes with a 100-sat floor ([limits.md](limits.md#what-it-costs)).
Members need no coin.

## Trust

| You trust | For | Not for |
| --- | --- | --- |
| the header source | which blocks exist | anything a host says |
| the spend source (`-chain`) | whether an output is spent, as of a block at most 3 behind your headers | the content of a record, a transaction or a proof: each is checked |
| the nodes (`-settle`) | taking a transaction to the miners | whether it was taken: the command confirms it on the chain |
| the hosts | availability | integrity: every answer is verified against your headers and spends |
| the root's wallet | every signature of the organization | nothing else; hosts enforce the step rules on it too |

What borg does not hide: who belongs to which group, when they joined or
left, and every role and binding are public to everyone who reads the
hall. An opaque organization hides what a grant says, nothing else.
