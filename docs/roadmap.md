# Roadmap

What borg is for, what this version does, what comes next and in what
order, and what is deliberately left open. Versions are plain semantic
versions; nothing here carries a date.

## What borg is for

borg is the directory and authorization substrate for services that decide
on someone else's behalf: who a key is, which organization and groups it
belongs to, what it may do there, and a signed record of what a service
decided about it. It is the shape of a cloud identity and access service
with no operator in the middle: every change is a mined transaction on the
organization's own chain, every reader verifies against its own block
headers, and overlay hosts replicate state without deciding anything.

## In this version (contract version 2)

- An organization as one chain of mined tokens, named `[hall, origin]`,
  whose root key is a BRC-100 wallet's identity key; membership as a
  certificate that counts while the roll commits it.
- Groups as records the organization's chain commits, with epochs: a
  shared key that changes whenever anyone leaves, enforced by every host,
  and a receiving key per epoch so anyone can seal to a group.
- Roles and bindings on the organization's chain, with attenuation and
  expiry, bound to a key, a group, or another organization's members;
  effective permissions as a union with no deny rules.
- Delegated administration: signers named in the record with `borg/`
  permissions, devices paired as signers, and an anchor spine only the
  root spends, so the root always gets past a signer (halt and resume).
- Key succession and loss: a handover to a new root, and a recovery key
  that can hand the chain to a new root, undoing root tokens under 1,008
  blocks old.
- The decision procedure ([spec.md](spec.md) section 13), fail-closed, and
  the signed receipt that names the root token it rested on; the `enforce`
  package, with `Enforcer` (receipts) and `Decider` (none).
- The host module in Go (`module`), mounted by
  [overlay-engine](https://github.com/lightwebinc/overlay-engine), with
  ordered replay from a sibling host ([host.md](host.md#ordered-replay)).
- An application's organization of one and its sealed index
  (`principalchain`, the `index` commands).

## Next

Ordered by what unblocks the most.

1. **Consumers.** Five decide with the `enforce` package today:
   [bdns](https://github.com/lightwebinc/bdns)'s renderer admits writers an
   organization grants (`Decider`);
   [bweb](https://github.com/lightwebinc/bweb)'s `site anchor` and
   [bstore](https://github.com/lightwebinc/bstore)'s `anchor` apply a
   delegate's or a writer's entries only while the organization allows
   them (`Enforcer`);
   [bsecret](https://github.com/lightwebinc/bsecret) releases a secret's
   value to a member only on an allow (`Enforcer`, strict); and
   [beefcat](https://github.com/lightwebinc/beefcat) takes a sender that
   holds a permission the receiver names (`Decider`). bstore's gateway is
   next, through an interface of its own with the `enforce` package behind
   it; then any service that admits a writer who is not the owner of what
   it writes to.
2. **Delegation.** A member letting a service act for it, for some of what
   it holds and for a bounded time, as a record of its own on the chain.
   The requester still authenticates at every hop; what travels is the
   fact of delegation, not a bearer token.

## Later, and areas of exploration

- **Conditions beyond expiry.** The permission grammar fixes syntax and
  nothing else, so conditions belong to the service that reads a
  permission. Two are natural on this platform and worth standard shapes:
  a permission that also requires a payment, and one that also requires a
  certificate field the subject discloses.
- **Faster policy changes.** A token is taken by the hosts once it is
  mined, so a change, a revocation included, reaches readers about a block
  after it is made. Anchoring many changes in one mined transaction is the
  known answer.
- **A conventional directory read surface.** The lookup classes already
  answer who is in what; an LDAP-shaped view over them would let existing
  tools read an organization without a client of their own.
- **Tree-based rekeying** for very large groups, where linear rekeying is
  the limit.
- **Hardware-backed keys.** Nothing in the pattern needs a key online except
  to sign a change. Signers, a recovery key and succession make it
  practical to keep the root's key in a hardware wallet and sign rarely.
- **The receipt in TypeScript**, when a TypeScript service decides.

## What will not change

- No deny rules: a permission is held or it is not, and the fold is
  provable because nothing subtracts.
- Nothing decides from what a holder presents, and nothing decides
  freshly offline. SPV verifies offline that a state existed and was mined:
  a record's path into a root, the root in a token, the token in a block.
  It cannot show that the state is current, that no later token exists,
  and a decision rests on currency. A
  service may reuse a decision at a staleness it states, which its receipt
  names; a holder cannot carry its permissions as a token.
- Hosts never decide: they replicate, and a reader holds them to the root.
- Membership and policy are public metadata; what a certificate says can be
  hidden, and nothing else.
