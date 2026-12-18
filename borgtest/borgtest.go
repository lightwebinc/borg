// Package borgtest is borg's test kit for the applications that read borg
// version 2: a world of mined tokens, published carriers, headers, hosts and
// spends that borg's reader reads, and the builders of organizations,
// grants, groups and wraps in it. It wraps borg's own test builders
// (internal/readertest, internal/vectors2), so an application's tests build
// the same chains borg's do.
//
// Every key here is a public test key. Never for real use.
package borgtest

import (
	"bytes"
	"errors"
	"sort"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/readertest"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

type (
	// World is a chain, its headers, its hosts and a spend source, all in
	// memory: World.Reader is a borg reader over it.
	World = readertest.World
	// Org builds one organization in a World.
	Org = readertest.Org
	// Fixture is borg's reader fixture: two organizations in two halls.
	Fixture = readertest.Fixture
	// Party is a test identity.
	Party = v2.Party
)

// NewWorld is an empty world.
func NewWorld() *World { return readertest.New() }

// NewFixture is borg's reader fixture in a new world.
func NewFixture() *Fixture { return readertest.NewFixture() }

// NewOrg is an organization under root in hall, not yet minted: Mint mints
// it. salt keeps its funding trees apart from another organization's.
func NewOrg(w *World, hall string, root Party, salt string) *Org {
	return readertest.NewOrg(w, hall, root, salt)
}

// NewParty is a test identity named name with private key k.
func NewParty(name string, k *ec.PrivateKey) Party { return Party{Name: name, Priv: k} }

// The test parties.
var (
	Root     = v2.Root
	NewRoot  = v2.NewRoot
	Recovery = v2.Recovery
	Thief    = v2.Thief
	Other    = v2.Other
	Alice    = v2.Alice
	Bob      = v2.Bob
	Carol    = v2.Carol
	// Devices are signer keys.
	Devices = v2.Devices
)

// Hall is the hall of the vectors' organization.
const Hall = v2.Hall

// GroupID is a group id derived from name.
func GroupID(name string) [borgrec.GroupIDLen]byte { return v2.GroupID(name) }

// Wallet is a wallet holding p's key.
func Wallet(p Party) (wallet.Interface, error) { return wallet.NewCompletedProtoWallet(p.Priv) }

// WrapTo is a wrap record of key k for epoch e of group id in o, from
// issuer to each member; commitment is the epoch key commitment the group
// record of the epoch states (borgrec.Group.Commitment), not a carrier's. The IVs are derived from the members' names, so the record is
// the same on every run. Publish it with o.Wrap and name its commitment in
// the Wraps of a group record of the same epoch that issuer writes: a
// reader takes a wrap only from a record by its own issuer.
func WrapTo(o *Org, issuer Party, id [borgrec.GroupIDLen]byte, e uint64, commitment, k [32]byte, members ...Party) (borgrec.WrapRecord, error) {
	if e > borgrec.MaxEpoch {
		return borgrec.WrapRecord{}, errors.New("borgtest: epoch out of range")
	}
	eid := borgrec.EpochID(o.Hall, o.Origin, id, uint32(e), commitment) //nolint:gosec // bounded above
	ms := append([]Party(nil), members...)
	sort.Slice(ms, func(i, j int) bool { return bytes.Compare(ms[i].Pub(), ms[j].Pub()) < 0 })
	w := borgrec.WrapRecord{Group: id, Epoch: e, EpochID: eid}
	for i, m := range ms {
		iv := v2.Label("borgtest/iv/%d/%s", i, m.Name)
		entry, err := borgrec.WrapWithIV(issuer.Priv, m.Priv.PubKey(), eid, uint32(e), k, iv) //nolint:gosec // bounded above
		if err != nil {
			return borgrec.WrapRecord{}, err
		}
		w.Entries = append(w.Entries, entry)
	}
	return w, nil
}

// AllPerms is every borg/ permission a signer can hold.
var AllPerms = v2.AllPerms

// Signers are signer entries for parties, each holding perms.
func Signers(perms []string, ps ...Party) []borgrec.Signer { return v2.Signers(perms, ps...) }

// ServiceWallet is the deciding service's wallet in tests (enforce's
// receipts are signed by it).
func ServiceWallet() wallet.Interface { return readertest.ServiceWallet() }
