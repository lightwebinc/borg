// Package authzvectors generates testdata/vectors/authz-v2.json: verdicts
// and what each rests on, decided by enforce over a reader of worlds the
// file carries whole.
package authzvectors

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/enforce"
	"github.com/lightwebinc/borg/internal/readertest"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

// Note is the file's note.
const Note = "Verdicts. A world case carries a chain whole: hex keys are mined transactions as <txid>@<height> " +
	"(txids and commitments in hash byte order; withheld: when every host withholds it), carriers as carrier:<commitment> (hidden-carrier: when every host withholds it) " +
	"the funding trees they spend as tree:<txid>, and unmined spends as pending:<outpoint>. input.tip is the reader's header tip " +
	"and the chain's; input.lag is how many blocks behind it the spend source answers \"unspent\" as of. " +
	"A verdict case names its world, the organization [hall, origin], the subject, the permission asked and strict, with the clock at input.now; " +
	"expect is the verdict, its reason, and the receipt's status, latest root token, its height, and tip. " +
	"expect.receipt is the receipt's bytes (spec 17.1) and expect.signature the service's signature over them; the service's identity key is 32 bytes of 0x66 as a private key. " +
	"A receipt case is a receipt and a signature checked alone: expect.verify is ok or the refusal."

type kase struct {
	Name   string            `json:"name"`
	Note   string            `json:"note,omitempty"`
	Hex    map[string]string `json:"hex,omitempty"`
	Input  map[string]any    `json:"input,omitempty"`
	Expect map[string]any    `json:"expect"`
}

type file struct {
	Vectors string `json:"vectors"`
	Note    string `json:"note"`
	Cases   []kase `json:"cases"`
}

// Now is the vectors' clock.
var Now = time.Unix(v2.Created, 0).UTC()

func hx(b []byte) string { return hex.EncodeToString(b) }

type ask struct {
	who        v2.Party
	permission string
	strict     bool
	allow      bool
	reason     string
	note       string
}

// Generate builds authz-v2.json. The error is the first verdict that is
// not the one the case states.
func Generate() (map[string][]byte, error) {
	f := &file{Vectors: "authz-v2", Note: Note}
	var bad error
	var signed *enforce.Verdict
	world := func(name, note string, fx *readertest.Fixture, asks []ask) {
		f.Cases = append(f.Cases, kase{Name: "world-" + name, Note: note, Hex: fx.W.Dump(),
			Input:  map[string]any{"tip": fx.W.Tip, "lag": fx.W.Lag},
			Expect: map[string]any{}})
		for _, a := range asks {
			r := fx.W.Reader()
			r.Now = func() time.Time { return Now }
			e := &enforce.Enforcer{Reader: r, Hall: fx.A.Hall, Origin: fx.A.Origin, Strict: a.strict, Now: func() time.Time { return Now }, Wallet: readertest.ServiceWallet()}
			v, _ := e.Allow(context.Background(), a.who.Pub(), a.permission)
			if v.Allow != a.allow || v.Reason != a.reason {
				if bad == nil {
					bad = fmt.Errorf("authzvectors: %s %s %s: %v %s, want %v %s", name, a.who.Name, a.permission, v.Allow, v.Reason, a.allow, a.reason)
				}
			}
			rc := v.Receipt
			if signed == nil && v.Allow {
				signed = v
			}
			f.Cases = append(f.Cases, kase{
				Name: fmt.Sprintf("%s-%s-%s%s", name, a.who.Name, a.permission, map[bool]string{true: "-strict"}[a.strict]),
				Note: a.note,
				Input: map[string]any{"world": "world-" + name, "hall": fx.A.Hall, "origin": hx(fx.A.Origin[:]),
					"subject": hx(a.who.Pub()), "permission": a.permission, "strict": a.strict, "now": Now.Unix()},
				Expect: map[string]any{"allow": v.Allow, "reason": v.Reason, "status": rc.Status,
					"root": hx(rc.Root[:]), "rootHeight": rc.RootHeight, "tip": hx(rc.Tip[:]),
					"receipt": hx(v.Record), "signature": hx(v.Signature)},
			})
		}
	}

	base := readertest.NewFixture()
	world("base", "organization A: a definition of moderator and one of partner; moderator bound to alice, and to the group team attenuated; partner bound (kind 2) to the group partners of organization B in another hall. bob, eve and the thief are in team, and the thief's grant carries no reveal in transparent A; B is opaque, and carol's grant there carries none; carol's grant in A has expired, and she is in B's group; dave holds an admin grant in A and is a member of B outside its group", base, []ask{
		{v2.Alice, "bweb/page/write", false, true, enforce.ReasonAllowed, "bound to the role"},
		{v2.Alice, "bweb/site/home", false, true, enforce.ReasonAllowed, "the definition's wildcard covers it"},
		{v2.Alice, "bweb/zone/home", false, false, enforce.ReasonNotHeld, ""},
		{v2.Alice, "bweb/site/*", false, false, enforce.ReasonAsk, "a service asks in full: a wildcard is refused"},
		{v2.Alice, "borg/admit/grant", false, false, enforce.ReasonNotHeld, "policy never gives a borg permission"},
		{v2.Bob, "bweb/page/write", false, true, enforce.ReasonAllowed, "through the group"},
		{v2.Bob, "bweb/site/home", false, false, enforce.ReasonNotHeld, "the group's binding is attenuated"},
		{v2.Thief, "bweb/page/write", false, false, enforce.ReasonNotHeld, "A is transparent: his grant carries no reveal, so he is no member, though the group names him"},
		{readertest.Eve, "bweb/page/write", false, true, enforce.ReasonAllowed, "through the group"},
		{v2.Carol, "bweb/page/read", false, true, enforce.ReasonAllowed, "kind 2: a member of B's group. B is opaque, and her grant there carries no reveal: it counts until it leaves B's roll. Her own grant in A has expired"},
		{v2.Carol, "bweb/page/write", false, false, enforce.ReasonNotHeld, "her grant in A has expired: nothing as a member of A"},
		{readertest.Dave, "bweb/page/read", false, false, enforce.ReasonNotHeld, "a member of B, not of the group named"},
		{readertest.Dave, "bweb/page/write", false, false, enforce.ReasonNotHeld, "an admin grant is no membership"},
	})

	hidden := readertest.NewFixture()
	hidden.W.HideCarrier(hidden.E["def/moderator"].Commitment)
	world("withheld-definition", "the hosts withhold the definition of moderator: the role carries nothing", hidden, []ask{
		{v2.Alice, "bweb/page/write", false, false, enforce.ReasonNotHeld, ""},
		{v2.Carol, "bweb/page/read", false, true, enforce.ReasonAllowed, "another role is untouched"},
	})

	halted := readertest.NewFixture()
	halted.A.Halt(readertest.Dev)
	world("halted", "a signer spent the tip's token output to something that is no token", halted, []ask{
		{v2.Alice, "bweb/page/write", false, true, enforce.ReasonAllowed, "the state after the tip"},
		{v2.Alice, "bweb/page/write", true, false, enforce.ReasonHalted, ""},
	})

	pending := readertest.NewFixture()
	pending.W.Unmined(borgrec.Outpoint(pending.A.Tip(), borgrec.VoutToken))
	world("pending", "the spend source has seen an unmined spend of the tip's token output", pending, []ask{
		{v2.Alice, "bweb/page/write", false, true, enforce.ReasonAllowed, "an unmined spend changes nothing"},
		{v2.Alice, "bweb/page/write", true, false, enforce.ReasonPending, ""},
	})

	lag := readertest.NewFixture()
	lag.W.Lag = 4
	world("lagging-source", "the spend source answers unspent as of 4 blocks behind the reader's tip", lag, []ask{
		{v2.Alice, "bweb/page/write", false, false, enforce.ReasonUnverified, ""},
	})

	withheld := readertest.NewFixture()
	withheld.W.Withhold(withheld.A.Tip())
	world("withheld-tip", "every host withholds the latest step, which the spend source names", withheld, []ask{
		{v2.Alice, "bweb/page/write", false, false, enforce.ReasonUnverified, "never the older state"},
	})

	moved := readertest.NewFixture()
	moved.A.Step(readertest.Dev, nil, []borgrec.Entry{moved.E["bind/alice"]})
	moved.A.Height = 2000
	moved.A.RootStep([]borgrec.Entry{moved.E["bind/alice"]}, nil)
	moved.A.Step(readertest.Dev, nil, []borgrec.Entry{moved.E["bind/team"]})
	world("root-step", "a signer unbinds alice; the root binds her again in a root step at 2000; a signer then unbinds the group. The receipt names the root step", moved, []ask{
		{v2.Alice, "bweb/page/write", false, true, enforce.ReasonAllowed, ""},
		{v2.Bob, "bweb/page/write", false, false, enforce.ReasonNotHeld, ""},
	})

	if err := receiptCases(f, signed); err != nil && bad == nil {
		bad = err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"authz-v2.json": append(b, '\n')}, bad
}
