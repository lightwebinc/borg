# Limits

What an organization publishes, how fast, and what a host answers are bounded
twice. The record bounds every reader accepts ([spec.md](spec.md) section 16)
are protocol and sit above everything here; the policy limits below sit
under them.

## Record bounds of version 2

These are the contract's, repeated here so that the policy rows below can be
read against them. They are frozen with the contract
([frozen.md](frozen.md)).

| Bound | Value | Why |
| --- | --- | --- |
| Organization record | 16,384 bytes | a token carries its signers and four sets' changes; a change that does not fit takes a second token |
| Carrier record | 8,192 bytes | holds a full index page (3,856 bytes sealed) and a wrap record of 16 wraps |
| Entries per list of a set | 64 | bounds what one token adds or removes, and so what one signer token can do |
| Entries of a set | 65,536; the index 4,096 | a set is listed by a host and hashed by a reader |
| Signers | 8, each with 8 permissions of at most 80 bytes | the lock holds every signer key; `OP_CHECKMULTISIG` and the record size bound it |
| Members of a group | 1,024; 64 added and 64 removed per record | every removal wraps the new key to every remaining member |
| Wraps a group record names | 64 | 64 wrap records of 16 wraps reach 1,024 members |
| Kind 2 bindings per role | 8 | each is a second organization a reader must walk |
| Recovery window | 1,008 blocks | about a week to notice a stolen root key |
| Freshness of "unspent" | 3 blocks | a lagging source cannot keep a revoked member current longer |
| Uncommitted carriers kept per funding outpoint | 8 | publishing carriers nobody committed fills nothing a reader reads |

The byte bound and the list bounds are separate rules: one list of 64
entries of the widest qualifier fits beside the largest signer list, and
every list of every set at 64 does not.

## Measured sizes

The largest record of each kind, encoded by borg's own encoders, and the
transaction that carries it. `internal/limits2` builds them and holds each
to its bound; run `GOWORK=off go test -v -run TestSizes ./internal/limits2/`
to print the table. Every field is at its largest: a 42-byte hall, a
64-byte name, 8 signers of 8 permissions of 80 bytes and a recovery key in
the organization record, and the widest qualifier of each set (the
policy set's is 65 bytes). The token transactions spend the parent's token
output, its anchor and one fee coin.

| Record | Record bytes | Transaction bytes | Bound |
| --- | ---: | ---: | ---: |
| Organization, no set changes | 6,029 | 6,885 | 16,384 |
| Organization, 64 roll entries added | 10,514 | 11,367 | 16,384 |
| Organization, 64 policy entries added | 12,562 | 13,416 | 16,384 |
| Organization, 64 groups entries added | 9,618 | 10,471 | 16,384 |
| Organization, 64 index entries added | 8,336 | 9,190 | 16,384 |
| Organization, 64 policy entries added and 37 removed: the most that fits | 16,337 | 17,191 | 16,384 |
| Grant, a 512-byte scope, revealed | 1,222 | 1,468 | 8,192 |
| Group record, 64 added, 64 removed, 64 wraps named | 7,066 | 7,310 | 8,192 |
| Wrap record, 16 wraps | 3,132 | about 3,380 | 8,192 |
| Policy record, kind 2, 24 permissions of 242 bytes | 6,188 | 6,433 | 8,192 |
| Index page | 4,035 | 4,280 | 8,192 |

An organization with fewer signers or shorter permissions has room for
more: the signers at their largest take 5,544 of the 6,029 bytes (the
test prints this line too). Transaction sizes vary by a byte or two with
the length of each DER signature. A
group of 1,024 members takes 64 wrap records for each new epoch, about
216,000 bytes of carriers.

## Policy limits

The rows below are policy: what the `borg` command, borg's readers and
the host do as built, none of them a wire format or a frozen bound
([frozen.md](frozen.md)). A later version may change any of them without a
new record version. A host limit is the host operator's, set in the
host's environment ([host.md](host.md)); a client cannot change it.

### The command

| Limit | Default | Why |
| --- | --- | --- |
| Hosts named (`-hosts`) | two or more independent ones, counted once by their normalized address | one host alone can withhold and nobody sees it |
| Hosts that must take a submission (`-min`) | 2 | a token or a carrier one host holds is not yet replicated |
| Request timeout (`-timeout`) | 30 s | bounds every request to a host, a node, the wallet or a source |
| Grant lifetime (`-expiry`) | one year | an expired grant is no longer current; the organization removes it from the roll |
| A device's grant in an application's organization of one (`principalchain`) | 10 years | the device signs for the application for as long as it runs |
| Epochs | every change of a group begins one | the root never needs an older epoch key back |
| Wallet payment for fees (`-fee-amount`) | 2000 sat | one payment covers many transactions; the wallet asks its user before each |
| Carrier funding tree | 48 outputs of 1 sat | each grant, group record, policy record or wrap spends one; a new tree is minted when the last one runs out |
| Chain tree | 1 output | it is spent once, by the organization's first token |
| A transaction no node takes | given up after 6 blocks, with a notice, and so is what rests on it | an input that never arrives must not hold the journal for ever |
| A transaction given up | asked about until it is 144 blocks old | the chain can still show it mined |
| One process on a home or an application home | one at a time (a lock), and one host at a time (a lease) | two processes would interleave the journal; two hosts would spend the same fee coins |

### Reading

| Limit | Value | Why |
| --- | --- | --- |
| Freshness of "unspent" | as of a block at most 3 behind the reader's headers (spec) | a lagging source cannot keep a removed member current longer |
| Wait for what the next block brings | 6 blocks (`reader.NotYetBlocks`) | a proof further above the header tip fails a check; a spend source further behind is no answer. A hostile host or source cannot keep a reader waiting for ever |
| Recovery token acted on | 6 blocks deep (spec) | a short reorganization cannot flip the organization under a verdict |
| Recovery window | 1,008 blocks (spec) | about a week to notice a stolen root key |
| Expiry skew | 300 s (spec) | the allowance for the reader's clock on a grant's expiry |
| A page of the path | 256 tokens; 64 pages from one host | bounds one answer and one walk; past it the walk asks by txid |
| One answer | 16 MiB, 1024 outputs, 64 KiB of context an output | a larger answer is an error, not read |
| One BEEF in an answer | 1 MiB | no borg object is near it |
| What one walk reads from one host | 64 MiB of BEEF | bounds a host that answers without end |
| Origins one host names under a key | 4096 | an answer over it is malformed |
| A verdict reused by `enforce.Decider` | an allow 30 s, a deny 5 s; 4096 cached | a decision rests on currency; a service states the staleness it accepts |

### Hosts

| Limit | Default | Why |
| --- | --- | --- |
| BEEF bound (`BORG_MAX_BEEF`) | 262144 bytes, never lower | bounds one submission; the floor is bcommon `chaintoken`'s default bound |
| Retention of a committed carrier (`BORG_RETENTION_DAYS`) | 31 days after it leaves the state, never lower | the retention floor of spec section 9.3 |
| A carrier no token committed | 24 hours | the floor of spec section 9.3: a token may still commit it |
| Uncommitted carriers per funding outpoint | 8, the lowest commitments | publishing carriers nobody commits fills nothing a reader reads |
| Journal group commit (`BORG_JOURNAL_SYNC_MS`) | 100 ms; at most 60000 | lines fsynced together; 0 fsyncs each line before the admission completes |
| BRC-104 sessions the terms route keeps (`BORG_SESSIONS`) | 10000 | a handshake is unauthenticated: the store must not grow without end |
| Signed responses one session is given | 5 a second, 20 at once | each is a signature on the host's own process |
| Prices (`BORG_PRICES`) | refused for every class | version 2 prices nothing |

## What it costs

Only tokens and funding trees are mined. Grants, group records, policy
records, wraps and index pages ride carriers on 1-satoshi funding outputs
and are never mined.

borg pays its miner fees from coins the wallet pays it, at the network's
rate: 100 satoshis per 1000 bytes, with a 100-satoshi floor a transaction,
and change under 100 satoshis added to the fee (bcommon `mint`'s default
fees). In practice:

- `org create` mints the chain tree and the first token: two mined
  transactions.
- The first carrier mints a carrier funding tree of 48 outputs (48 sat in
  its outputs, and its fee); each grant, group record, policy record or
  wrap record then spends one output.
- Each later change is one mined root token, whatever it changes in the
  four sets, and the carriers it commits.

A member needs no coin.

## What each party learns

Stated in [spec.md](spec.md); this table only gathers it.

| Party | What it sees |
| --- | --- |
| An overlay host in the hall, and anyone who follows the hall's topic | every token: the signers and their permissions, the recovery key, each set's changes; who belongs to which group, when they joined and left, how many members a group has and how often it rotates; roles, their permissions and every binding. In a transparent organization a grant's scope and expiry; in an opaque one only that a grant exists for a subject |
| Anyone watching the chain | the mined tokens and funding trees, one token per change. Carriers are never mined |
| Any of the above, about who a member is | the key the member gave the organization: the identity key of the member's wallet, the same in every organization that names it |
| A member | the keys of the epochs it was a member of, through the wraps addressed to it; a removed member never receives the key of the epoch its removal begins |
| A sender sealing to a group | the group's current receiving key, read by `[hall, origin]` and the group's identifier |
