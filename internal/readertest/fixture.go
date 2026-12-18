package readertest

import (
	"bytes"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

// The fixture's parties and groups.
var (
	Dev      = v2.Devices[0]
	Dave     = v2.Devices[5]
	Eve      = v2.Devices[6]
	Team     = v2.GroupID("reader-team")
	Partners = v2.GroupID("reader-partners")
	later    = "2031-01-01T00:00:00Z"
)

// Fixture is organization A, with its policy, roll and one group; and
// organization B in another hall, opaque, whose group A binds a role to. A is
// transparent; its grant to the thief carries no reveal and so counts for
// nothing, though the group team names him beside eve. E names
// every carrier's entry.
type Fixture struct {
	W    *World
	A, B *Org
	E    map[string]borgrec.Entry
}

// NewFixture builds the fixture in a new world.
func NewFixture() *Fixture {
	w := New()
	f := &Fixture{W: w, E: map[string]borgrec.Entry{}}

	b := NewOrg(w, "partner_hall_qmzkvtwrxp", v2.Other, "b")
	b.Opaque = true // B is opaque: carol's grant there carries no reveal
	f.E["b/grant/carol"] = b.Grant(v2.Other, v2.Carol, "member", later, true)
	f.E["b/grant/dave"] = b.Grant(v2.Other, Dave, "member", later, false)
	pg := b.GroupRecord(Partners, 0, 0, 0, [32]byte{}, nil, [][]byte{v2.Carol.Pub()}, nil)
	f.E["b/group/0"], _ = b.Group(v2.Other, pg)
	b.Mint(nil, f.E["b/grant/carol"], f.E["b/grant/dave"], f.E["b/group/0"])
	f.B = b

	a := NewOrg(w, v2.Hall, v2.Root, "a")
	e := f.E
	e["grant/alice"] = a.Grant(v2.Root, v2.Alice, "member", later, false)
	e["grant/bob"] = a.Grant(Dev, v2.Bob, "member", later, false)
	e["grant/carol-expired"] = a.Grant(v2.Root, v2.Carol, "member", "2026-12-01T00:00:00Z", false)
	e["grant/dave-admin"] = a.Grant(v2.Root, Dave, "admin", later, false)
	e["grant/thief-unrevealed"] = a.Grant(v2.Root, v2.Thief, "member", later, true)
	e["grant/eve"] = a.Grant(v2.Root, Eve, "member", later, false)
	e["def/moderator"] = a.Policy(v2.Root, borgrec.Policy{Kind: borgrec.KindDefinition, Role: "moderator", Permissions: []string{"bweb/page/write", "bweb/site/*"}})
	e["bind/alice"] = a.Policy(v2.Root, borgrec.Policy{Kind: borgrec.KindBinding, Role: "moderator", To: v2.Alice.Pub()})
	e["bind/team"] = a.Policy(Dev, borgrec.Policy{Kind: borgrec.KindBinding, Role: "moderator", Permissions: []string{"bweb/page/write"}, To: Team[:]})
	e["def/partner"] = a.Policy(v2.Root, borgrec.Policy{Kind: borgrec.KindDefinition, Role: "partner", Permissions: []string{"bweb/page/read"}})
	ref := borgrec.OrgRef{Hall: b.Hall, Origin: b.Origin, Group: &Partners}
	e["bind/partners"] = a.Policy(v2.Root, borgrec.Policy{Kind: borgrec.KindOrgBinding, Role: "partner", ToOrg: &ref})
	g0 := a.GroupRecord(Team, 0, 0, 0, [32]byte{}, nil, [][]byte{v2.Bob.Pub()}, nil)
	var c0 [32]byte
	e["group/0"], c0 = a.Group(v2.Root, g0)
	g1 := a.GroupRecord(Team, 1, 0, 0, c0, [][]byte{v2.Bob.Pub()}, [][]byte{Eve.Pub(), v2.Thief.Pub()}, nil)
	e["group/1"], _ = a.Group(Dev, g1)
	a.Mint(v2.Signers(v2.AllPerms, Dev),
		e["grant/alice"], e["grant/bob"], e["grant/carol-expired"], e["grant/dave-admin"], e["grant/thief-unrevealed"], e["grant/eve"],
		e["def/moderator"], e["bind/alice"], e["def/partner"], e["bind/partners"], e["group/0"])
	a.Step(Dev, []borgrec.Entry{e["bind/team"], e["group/1"]}, nil)
	f.A = a
	return f
}

// ServiceKey is the deciding service's identity key in tests and vectors:
// 32 bytes of 0x66. Never for real use.
var ServiceKey, _ = ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x66}, 32))

// ServiceWallet is a wallet over ServiceKey.
func ServiceWallet() wallet.Interface {
	w, err := wallet.NewCompletedProtoWallet(ServiceKey)
	if err != nil {
		panic(err)
	}
	return w
}
