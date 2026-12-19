# borg

[![CI](https://github.com/lightwebinc/borg/actions/workflows/ci.yml/badge.svg)](https://github.com/lightwebinc/borg/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/lightwebinc/borg)](https://github.com/lightwebinc/borg/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/lightwebinc/borg.svg)](https://pkg.go.dev/github.com/lightwebinc/borg)
[![Go version](https://img.shields.io/github/go-mod/go-version/lightwebinc/borg)](go.mod)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

> [!WARNING]
> **Experimental software.** borg is part of [bstack](https://github.com/lightwebinc/bstack),
> the applications and patterns built on [BSV Layered Multicast](https://github.com/lightwebinc/bsv-multicast).
> It is published to be built on and improved. Interfaces, formats and behavior may change
> rapidly between releases; pin an exact version.

Organizations and groups on Bitcoin, replicated by overlay hosts. An
organization is one chain of mined tokens, named by its hall and its
origin (`[hall, origin]`); its root key is the identity key of a BRC-100
wallet. Members hold certificates the organization issues, groups are
records the chain commits, and every removal from a group begins a new
epoch whose key the removed member never receives.

> **The host.** The overlay host to run is [overlay-engine](https://github.com/lightwebinc/overlay-engine), the Go overlay host, from its image `ghcr.io/lightwebinc/overlay-engine:<version>` with `OVERLAY_MODULES=borg`: it mounts this repository's Go module, `module/`, as `borg` ([docs/host.md](docs/host.md)). The TypeScript host module under `host/` and the `borg-host` image carry version 1 only.

## How it works

```mermaid
flowchart LR
  O["borg (the root's wallet)"] -->|"carriers: grants, group records, policy records, wraps"| H["overlay hosts<br/>tm_borg_&lt;name&gt;_&lt;suffix&gt;, ls_borg"]
  O -->|"one token per change"| B[("BSV blockchain")]
  A["applications (reader, enforce)"] -->|"lookups by [hall, origin]"| H
  A -->|"headers, spends"| S["header source<br/>and spend source"]
  B -.-> S
  H -. "tokens + carriers with proofs" .-> A
  %% The last node is an invisible spacer in the rightmost rank: the rendered
  %% viewer places its zoom and pan controls over the bottom-right corner.
  B ~~~ pad
  pad["&nbsp;<br/>&nbsp;<br/>&nbsp;<br/>&nbsp;<br/>&nbsp;"]:::pad
  classDef pad fill:none,stroke:none,color:transparent
```

- **One chain.** An organization is one chain of mined tokens. Each token
  carries the organization record, which commits four sets: the roll of
  grants, the policy records, the group records and the index pages.
  Everything else rides an unmined carrier, and a carrier counts only
  while a token's set commits it. Two changes made at once spend the same
  output and only one is ever mined: no coordinator, no merge.
- **No key of its own.** The `borg` command holds no key. Every signature,
  every epoch key wrap and every fee is a call to the root's wallet.
- **Membership is a certificate.** Each member holds a BRC-52 certificate
  the organization issues, with a scope and an expiry. It is current while
  the roll commits it: a token that removes its entry revokes it.
- **Roles decide.** A role names the permissions it carries, and a binding
  gives it to a group, to one key, or to another organization's members.
  Both ride the organization's chain beside the roll.
- **Signers, a recovery key, a spine.** The root may name signers (a
  device, say) with `borg/` permissions written in the record, and a
  recovery key that can hand the chain to a new root. Root tokens are
  linked by an anchor only the root spends, so the root always gets past a
  signer.
- **Removal is a rekey, checked by every host.** A change that removes
  anyone from a group must begin a new epoch with a new key commitment, or
  no host admits it. The key is wrapped only to the members who remain.
- **Hosts are replicas, not authorities.** A host can withhold; it cannot
  forge. A reader checks every answer against its own headers and spend
  source, and refuses an answer that rolls back what it held.

## Install

```console
$ go install github.com/lightwebinc/borg/cmd/borg@latest
```

Or download a static binary for Linux or macOS (amd64, arm64) from
[Releases](https://github.com/lightwebinc/borg/releases), or run the image:

```console
$ docker run --rm -v borg-home:/home/nonroot/.borg ghcr.io/lightwebinc/borg version
```

## Example: an organization on a network

You need a BRC-100 wallet holding a little BSV (its identity key becomes
the organization's root), two or more overlay hosts that carry your hall
([docs/host.md](docs/host.md)), a header source, a chain view and a node
to broadcast to ([docs/configuration.md](docs/configuration.md)).

```console
$ borg -wallet json+http://127.0.0.1:3321 \
    -hosts https://host-a.example.com,https://host-b.example.com \
    -chain woc:main -header-url woc:main -settle rpc:https://node.example.com/ init
$ borg hall new example        # give the BORG_HALLS line it prints to your hosts
$ borg org create 'Example' -recovery <recovery key>   # a second wallet's identity key, kept apart
$ borg group create engineering -member <alice's key> -member <bob's key>
```

A member's key is the identity key of the member's own BRC-100 wallet.
Applications read the organization by `[hall, origin]` and open a group's
key through borg's `reader` ([docs/packages.md](docs/packages.md)). The
full walk is [docs/examples.md](docs/examples.md); a local sandbox that
needs no coin is [QUICKSTART.md](QUICKSTART.md).

## Documentation

| If you want to | Read |
| --- | --- |
| Run it on a network, step by step | [docs/examples.md](docs/examples.md) |
| Try it on one machine with no coin (a local stand-in chain) | [QUICKSTART.md](QUICKSTART.md) |
| Run an organization, or use one as a member | [docs/user-guide.md](docs/user-guide.md) |
| Set every key, flag and environment variable | [docs/configuration.md](docs/configuration.md) |
| Look up a command or an exit code | [docs/usage.md](docs/usage.md) |
| See how the pieces fit | [docs/architecture.md](docs/architecture.md) |
| Run a host: the module, its configuration, its index and its terms route | [docs/host.md](docs/host.md) |
| Know the defaults and caps, and what things cost | [docs/limits.md](docs/limits.md) |
| Implement a compatible organization, reader or host | [docs/spec.md](docs/spec.md) |
| Know what cannot change once published | [docs/frozen.md](docs/frozen.md) |
| Read borg's chains from another Go program | [docs/packages.md](docs/packages.md) |
| See what comes next, and what is left open on purpose | [docs/roadmap.md](docs/roadmap.md) |
| See what changed, release by release | [CHANGELOG.md](CHANGELOG.md) |

## Build and test

```console
$ (cd host && npm ci)   # once
$ make verify           # gofmt, vet, dependency set, licenses, typecheck, vectors, tests
$ make borg             # the command, bin/borg
$ make module           # the version 1 TypeScript host module, host/bundle/borg-module.js
$ make docker-build     # the images, locally
```

Go 1.27.2 or later and Node 24 (`NODE=/path/to/node` selects one not on
`PATH`). The golden vectors in `testdata/vectors` are generated by the Go
codec: the `-v2` files by `borgrec` (version 2), the `-v1` files by the
version 1 code still in the module. `testdata/ts` is written by the
TypeScript codec in `host/`, which is version 1, and the Go tests read it
byte for byte. `make engine-test` runs the version 2 module in the
overlay-engine host over HTTP; `make quickstart-check` runs
[QUICKSTART.md](QUICKSTART.md) as written and needs Docker with Compose.
`make e2e` and `make e2e-client` are version 1 and need a reference
overlay host; see the Makefile.

The TypeScript codec ships as a package of its own for other applications'
pages and helpers: `npm pack` in `host/`, from a clean clone at a tag,
writes `lightwebinc-borg-host-<version>.tgz` (the version equals the tag),
holding only the codec files (`admit`, `beef`, `borgrec`, `chain`,
`epoch`, `merkle`, `permission`, `query`, `refusal`, `scope`, `script`,
`util`), imported as `@lightwebinc/borg-host/codec/<file>.js`. It reads
version 1 records only. bcommon's TypeScript package is its peer. A
consumer vendors the tarball and pins it by its hash in its lockfile, as
with bcommon's.

## Security

Report a vulnerability privately: [SECURITY.md](SECURITY.md).

## License

Apache 2.0; see [LICENSE](LICENSE), [NOTICE](NOTICE) and
[LICENSE-THIRD-PARTY](LICENSE-THIRD-PARTY).
