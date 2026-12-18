package vectors2

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/util"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
)

// HostTip is the header tip the host vectors admit at, unless a case
// names another.
const HostTip = 200

// HostDevice is the host scenario's signer.
var HostDevice = Devices[3]

// HostStep is one submission of the host scenario, in order.
type HostStep struct {
	Name, Note string
	Txs        []*transaction.Transaction
	BEEF       []byte
	// Tip is the header tip the host admits at and reports the views at.
	Tip uint32
	// Snap names the organizations whose view the step reports.
	Snap []index.Org
}

// Host is the host scenario: one hall, the organization A with a
// recovery key and one signer, walked through steps, a root step, a step
// a resume leaves behind, an unresolved set and a recovery to a new root;
// and a second organization B under the same root key.
type Host struct {
	B         *Blocks
	A, BOrg   index.Org
	Steps     []HostStep
	Team      [borgrec.GroupIDLen]byte
	Txs       map[string]*transaction.Transaction
	Carriers  map[string]*borgrec.Carrier
	Refusals  []HostRefusal
	Questions []HostQuestion
}

// HostRefusal is one admission case of refusal-v2.
type HostRefusal struct {
	Name, Note string
	BEEF       []byte
	Hall       string
	Held       []uint32
	Tip        uint32
	Want       string
}

// HostQuestion is one question of query-v2, asked of the host after
// every step.
type HostQuestion struct {
	Name, Note string
	Query      string
	Want       string // "ok" or the refusal "question"
}

func grantOf(issuer Party, origin [borgrec.OriginLen]byte, tree *transaction.Transaction, vout uint32, subject Party) *borgrec.Grant {
	iv := func(what, n string) [32]byte { return Label("host/grant/%s/%s/%s/%d", what, subject.Name, n, vout) }
	s := borgrec.GrantSpec{
		Hall: Hall, Origin: origin, Subject: subject.Priv.PubKey(), Serial: Label("host/serial/%s/%d", subject.Name, vout),
		Revocation: borgrec.Outpoint(borgrec.Txid(tree), vout),
		Values:     map[string]string{"expiry": "2031-01-01T00:00:00Z", "scope": "member"},
		FieldKeys:  map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{}, Reveal: true,
	}
	for _, n := range borgrec.GrantFieldNames {
		s.FieldKeys[n], s.FieldIVs[n], s.KeyringIVs[n] = iv("key", n), iv("iv", n), iv("ring", n)
	}
	return must(borgrec.BuildGrant(context.Background(), issuer.Priv, s))
}

func sortedKeys(ks ...[]byte) [][]byte {
	out := append([][]byte(nil), ks...)
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i], out[j]) < 0 })
	return out
}

func stateAfter(st borgrec.State, add, remove []borgrec.Entry) (borgrec.SetField, borgrec.State) {
	return Apply(st, add, remove)
}

// BuildHost builds the host scenario.
func BuildHost() *Host {
	dev := HostDevice
	b := NewBlocks(HostTip)
	h := &Host{B: b, Txs: map[string]*transaction.Transaction{}, Carriers: map[string]*borgrec.Carrier{}}
	treeA := ChainTree(Root, 2, "host")
	treeW := ChainTree(Root, 1, "host-other-hall")
	fund := FundingTree(Root, 16, "host-root")
	devFund := FundingTree(dev, 8, "host-device")
	b.Mine(100, treeA, treeW, fund, devFund)
	origin := borgrec.Outpoint(borgrec.Txid(treeA), 0)
	h.A = index.Org{Hall: Hall, Origin: origin}
	h.BOrg = index.Org{Hall: Hall, Origin: borgrec.Outpoint(borgrec.Txid(treeA), 1)}
	head := func(p Party) borgrec.Head { return borgrec.Head{Hall: Hall, Origin: origin, Issuer: p.Pub()} }
	enc := func(r interface{ Encode() ([]byte, error) }) []byte { return must(r.Encode()) }
	keep := func(name string, tx *transaction.Transaction) *transaction.Transaction { h.Txs[name] = tx; return tx }
	carrierOf := func(name string, issuer Party, rec []byte, tree *transaction.Transaction, vout uint32) *transaction.Transaction {
		tx := keep(name, CarrierTx(issuer, rec, tree, vout, CarrierOpts{}))
		h.Carriers[name] = must(borgrec.CheckCarrierTx(tx, tree))
		return tx
	}
	step := func(name, note string, tip uint32, snap []index.Org, txs ...*transaction.Transaction) {
		h.Steps = append(h.Steps, HostStep{Name: name, Note: note, Txs: txs, BEEF: b.BEEF(txs...), Tip: tip, Snap: snap})
	}
	onlyA := []index.Org{h.A}

	// Carriers: two grants, the group "team" at gseq 0 and 1, and their wraps.
	g1 := carrierOf("grant-1", Root, enc(grantOf(Root, origin, fund, 0, Alice)), fund, 0)
	g2 := carrierOf("grant-2", Root, enc(grantOf(Root, origin, fund, 1, Bob)), fund, 1)
	team := GroupID("host-team")
	h.Team = team
	custody := must(borgrec.CustodyKey(Root.Pub()))
	k0 := Label("host/epoch-key/0")
	c0 := borgrec.Commitment(k0)
	e0 := borgrec.EpochID(Hall, origin, team, 0, c0)
	r0 := must(borgrec.ReceivingKey(k0, Hall, origin, team, 0)).PubKey().Compressed()
	wrap := func(issuer Party, to ...[]byte) *borgrec.WrapRecord {
		w := &borgrec.WrapRecord{Head: head(issuer), Group: team, Epoch: 0, EpochID: e0}
		for _, m := range sortedKeys(to...) {
			w.Entries = append(w.Entries, must(borgrec.WrapWithIV(issuer.Priv, must(ecPub(m)), e0, 0, k0, Label("host/wrap-iv/%x", m))))
		}
		return w
	}
	w0 := carrierOf("wrap-0", Root, enc(wrap(Root, custody, Alice.Pub())), fund, 2)
	gr0 := &borgrec.Group{Head: head(Root), Group: team, Name: "Team", Commitment: c0, Add: sortedKeys(custody, Alice.Pub()), Count: 2,
		Members: borgrec.MembersRoot(sortedKeys(custody, Alice.Pub())), Wraps: [][32]byte{borgrec.Txid(w0)}, Created: Created, Receive: r0}
	G0 := carrierOf("group-0", Root, enc(gr0), fund, 3)
	w1 := carrierOf("wrap-1", dev, enc(wrap(dev, Bob.Pub())), devFund, 0)
	gr1 := &borgrec.Group{Head: head(dev), Group: team, Seq: 1, Prev: borgrec.Txid(G0), Name: "Team", Commitment: c0, Add: sortedKeys(Bob.Pub()), Count: 3,
		Members: borgrec.MembersRoot(sortedKeys(custody, Alice.Pub(), Bob.Pub())), Wraps: [][32]byte{borgrec.Txid(w1)}, Created: Created + 60, Receive: r0}
	G1 := carrierOf("group-1", dev, enc(gr1), devFund, 1)
	u1 := carrierOf("grant-uncommitted", Root, enc(grantOf(Root, origin, fund, 4, Carol)), fund, 4)

	rollE := func(tx *transaction.Transaction, issuer Party) borgrec.Entry {
		return borgrec.Entry{Commitment: borgrec.Txid(tx), Qualifier: borgrec.RollQualifier(issuer.Pub())}
	}
	grpE := func(tx *transaction.Transaction) borgrec.Entry {
		return borgrec.Entry{Commitment: borgrec.Txid(tx), Qualifier: borgrec.GroupQualifier(team, 0)}
	}
	var st [4]borgrec.State
	for k := range st {
		st[k] = borgrec.State{}
	}
	sets := func(o *borgrec.Org, adds, removes [4][]borgrec.Entry) {
		for k := range st {
			o.Sets[k], st[k] = stateAfter(st[k], adds[k], removes[k])
		}
	}

	step("grant-1", "a grant carrier no token commits yet", HostTip, onlyA, fund, g1)
	step("wrap-0", "", HostTip, onlyA, fund, w0)
	step("group-0", "", HostTip, onlyA, fund, G0)

	o0 := First(Root, treeA, 0, Signers(AllPerms, dev), 1)
	sets(o0, [4][]borgrec.Entry{{rollE(g1, Root)}, nil, {grpE(G0)}, nil}, [4][]borgrec.Entry{})
	t0 := keep("token-0", FirstTx(Root, treeA, 0, o0))
	b.Mine(101, t0)
	step("token-0", "the first token commits grant-1 and group-0", HostTip, onlyA, treeA, t0)

	step("grant-2", "", HostTip, onlyA, fund, g2)
	step("wrap-1", "", HostTip, onlyA, devFund, w1)
	step("group-1", "a group record past gseq 0, with its predecessor", HostTip, onlyA, fund, G0, devFund, G1)

	o1 := Next(t0, o0, dev)
	before := st
	sets(o1, [4][]borgrec.Entry{{rollE(g2, dev)}, {{Commitment: Label("host/policy"), Qualifier: borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator")}}, {grpE(G1)}, nil}, [4][]borgrec.Entry{})
	o1.Sets[borgrec.SetPolicy].Root = Label("host/not-the-root")
	st[borgrec.SetPolicy] = before[borgrec.SetPolicy]
	t1 := keep("token-1", StepTx(t0, o0, o1, dev))
	b.Mine(102, t1)
	step("token-1", "a step: grant-2 under the signer's key (its carrier is the root's, so mismatch), group-1, and a policy list that does not fold (inconsistent)", HostTip, onlyA, t0, t1)

	o2 := Next(t1, o1, dev)
	sets(o2, [4][]borgrec.Entry{{{Commitment: Label("host/missing"), Qualifier: borgrec.RollQualifier(dev.Pub())}}, nil, nil, nil}, [4][]borgrec.Entry{})
	t2 := keep("token-2", StepTx(t1, o1, o2, dev))
	b.Mine(103, t2)
	step("token-2", "a step adding an entry whose carrier the host never gets (missing)", HostTip, onlyA, t1, t2)

	o3 := RootNext(t2, o2, t2, borgrec.ByRoot)
	sets(o3, [4][]borgrec.Entry{}, [4][]borgrec.Entry{})
	r3 := keep("root-3", RootStep(Root, Root.Child(borgrec.KeyOrg), t2, o2, t0, o3))
	b.Mine(104, r3)
	step("root-3", "a root step on a step: the submission carries its parent and the first token, whose anchor it spends", HostTip, onlyA, t0, t2, r3)
	afterR3 := st

	o4 := Next(r3, o3, dev)
	sets(o4, [4][]borgrec.Entry{}, [4][]borgrec.Entry{{rollE(g1, Root)}, nil, nil, nil})
	t4 := keep("token-4", StepTx(r3, o3, o4, dev))
	b.Mine(105, t4)
	step("token-4", "a step revoking grant-1", HostTip, onlyA, r3, t4)
	afterT4 := st

	st = afterR3
	o5 := RootNext(r3, o3, r3, borgrec.ByRoot)
	sets(o5, [4][]borgrec.Entry{}, [4][]borgrec.Entry{})
	o5.Sets[borgrec.SetRoll].Root = Label("host/declared-root")
	r5 := keep("resume-5", Resume(Root, Root.Child(borgrec.KeyOrg), r3, o5))
	b.Mine(106, r5)
	step("resume-5", "a resume from root-3: token-4 is voided; its roll declares a root no fold gives (unresolved)", HostTip, onlyA, r3, r5)

	st = afterT4
	o6 := RootNext(r5, o5, t4, borgrec.ByRecovery)
	o6.Org = NewRoot.Pub()
	sets(o6, [4][]borgrec.Entry{}, [4][]borgrec.Entry{})
	x6 := keep("recovery-6", RecoveryTx(Recovery, r5, o6))
	b.Mine(107, x6)
	step("recovery-6", "a recovery to a new root with base token-4, which resume-5 voided: its fold reads a voided token; 2 blocks deep, so the walk is unverified", 108, onlyA, r5, x6)
	h.Steps = append(h.Steps, HostStep{Name: "recovery-6-deep", Note: "nothing submitted: the recovery token is 6 blocks deep; the groups still hold the old root's custody key and not the new root's", Tip: 112, Snap: onlyA})

	oB := First(Root, treeA, 1, nil, 0)
	tB := keep("token-b", FirstTx(Root, treeA, 1, oB))
	b.Mine(108, tB)
	step("token-b", "a second organization under the same root key", HostTip, []index.Org{h.A, h.BOrg}, treeA, tB)
	step("grant-uncommitted", "a carrier no token commits: answered by commitment only", HostTip, nil, fund, u1)

	h.refusals(treeW, fund, devFund, t0, t1, t2, r3, r5, G0, G1, o0, o2, o3, o6)
	h.shapeRefusals(fund, devFund, t0, t1, g1, G0, G1)

	// Group records whose predecessor breaks the line, and one whose
	// predecessor's tree is mined past the host's headers.
	addR := func(name, note string, beef []byte, tip uint32, want string) {
		h.Refusals = append(h.Refusals, HostRefusal{Name: name, Note: note, BEEF: beef, Hall: Hall, Tip: tip, Want: want})
	}
	gNotGroup := *gr1
	gNotGroup.Prev = borgrec.Txid(g1)
	GN := CarrierTx(dev, enc(&gNotGroup), devFund, 2, CarrierOpts{})
	addR("group-record-predecessor-not-a-group", "the record names a grant as its predecessor", b.BEEF(fund, g1, devFund, GN), HostTip, "step")
	gSkip := *gr1
	gSkip.Seq = 2
	GS := CarrierTx(dev, enc(&gSkip), devFund, 3, CarrierOpts{})
	addR("group-record-skips-a-gseq", "gseq 2 on the record at gseq 0", b.BEEF(fund, G0, devFund, GS), HostTip, "step")
	late := FundingTree(Root, 2, "host-late")
	b.Mine(120, late)
	G0L := CarrierTx(Root, enc(gr0), late, 0, CarrierOpts{})
	gLate := *gr1
	gLate.Prev = borgrec.Txid(G0L)
	G1L := CarrierTx(dev, enc(&gLate), devFund, 4, CarrierOpts{})
	addR("group-record-predecessor-tree-past-the-header-tip", "its own tree is mined, its predecessor's is not yet within the host's headers", b.BEEF(late, G0L, devFund, G1L), 110, "unmined")
	addR("group-record-predecessor-tree-mined", "the same, once the headers reach it", b.BEEF(late, G0L, devFund, G1L), HostTip, "ok")
	pOther := &borgrec.Policy{Head: borgrec.Head{Hall: "partner_hall_qmzkvtwrxp", Origin: origin, Issuer: Root.Pub()},
		Kind: borgrec.KindDefinition, Role: "elsewhere", Permissions: []string{"bweb/page/read"}, Created: Created}
	addR("carrier-of-another-hall", "", b.BEEF(fund, CarrierTx(Root, enc(pOther), fund, 8, CarrierOpts{})), HostTip, "wrong-hall")
	wrongFunding := First(Root, fund, 5, nil, 0)
	tf := FirstTx(Root, fund, 5, wrongFunding)
	b.Mine(121, tf)
	addR("first-token-on-a-funding-output", "the first token spends an output that is not its chain's", b.BEEF(fund, tf), HostTip, "lock")
	h.questions(origin)
	return h
}

func (h *Host) refusals(treeW, fund, devFund, t0, t1, t2, r3, r5, G0, G1 *transaction.Transaction, o0, o2, o3, o6 *borgrec.Org) {
	b := h.B
	add := func(name, note string, beef []byte, tip uint32, want string) {
		h.Refusals = append(h.Refusals, HostRefusal{Name: name, Note: note, BEEF: beef, Hall: Hall, Tip: tip, Want: want})
	}
	for _, s := range h.Steps {
		if s.BEEF != nil {
			add("admits-"+s.Name, s.Note, s.BEEF, s.Tip, "ok")
		}
	}
	add("token-without-its-parent", "", b.BEEF(t1), HostTip, "beef")
	add("token-with-an-extra-transaction", "", b.BEEF(t0, fund, t1), HostTip, "beef")
	add("token-parent-unproven", "", b.BEEFUnproven([]*transaction.Transaction{t0}, t0, t1), HostTip, "beef")
	add("root-step-without-its-anchor-transaction", "the parent alone: a root step on a step needs the transaction of the anchor it spends", b.BEEF(t2, r3), HostTip, "beef")
	add("carrier-tree-unproven", "", b.BEEFUnproven([]*transaction.Transaction{fund}, fund, h.Txs["grant-1"]), HostTip, "beef")
	add("group-record-without-its-predecessor", "", b.BEEF(devFund, G1), HostTip, "beef")
	add("group-record-predecessor-tree-missing", "", b.BEEF(G0, devFund, G1), HostTip, "beef")
	add("token-past-the-header-tip", "the host's headers do not reach the token's block yet: not final", b.BEEF(t0, t1), 101, "unmined")
	add("carrier-tree-past-the-header-tip", "", b.BEEF(fund, h.Txs["grant-1"]), 99, "unmined")
	add("not-borg", "a funding tree alone", b.BEEF(fund), HostTip, "not-borg")

	wrongHall := First(Root, treeW, 0, nil, 0)
	wrongHall.Hall = "partner_hall_qmzkvtwrxp"
	tw := FirstTx(Root, treeW, 0, wrongHall)
	b.Mine(150, tw)
	add("token-of-another-hall", "", b.BEEF(treeW, tw), HostTip, "wrong-hall")

	renamed := Next(t0, o0, HostDevice)
	renamed.Name = "Renamed"
	tr := StepTx(t0, o0, renamed, HostDevice)
	b.Mine(151, tr)
	add("step-a-signer-cannot-make", "a signer changes the name, which only the root changes", b.BEEF(t0, tr), HostTip, "step")
	add("step-a-signer-cannot-make-and-unmined", "the bytes rule is reported before the proof", b.BEEF(t0, tr), 101, "step")

	thief := RootStep(Thief, Thief.Child(borgrec.KeyOrg), t2, o2, t0, o3)
	b.Mine(152, thief)
	add("root-step-by-another-key", "", b.BEEF(t0, t2, thief), HostTip, "signature")
	xthief := RecoveryTx(Thief, r5, o6)
	b.Mine(153, xthief)
	add("recovery-by-another-key", "", b.BEEF(r5, xthief), HostTip, "signature")
	zero := uint32(0)
	mineable := CarrierTx(Root, must(h.Carriers["grant-1"].Grant.Encode()), fund, 0, CarrierOpts{LockTime: &zero})
	add("carrier-mineable", "", b.BEEF(fund, mineable), HostTip, "mineable")
}

func (h *Host) questions(origin [borgrec.OriginLen]byte) {
	o := hex.EncodeToString(origin[:])
	ob := hex.EncodeToString(h.BOrg.Origin[:])
	id := func(name string) string { return hex.EncodeToString(must(txidOf(h.Txs[name]))) }
	q := func(name, note string, v map[string]any, want string) {
		b, _ := json.Marshal(v)
		h.Questions = append(h.Questions, HostQuestion{Name: name, Note: note, Query: string(b), Want: want})
	}
	base := func(class string, more map[string]any) map[string]any {
		m := map[string]any{"class": class, "hall": Hall, "origin": o}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	q("org", "the latest root token and the tip", base("org", nil), "ok")
	q("org-b", "", map[string]any{"class": "org", "hall": Hall, "origin": ob}, "ok")
	q("org-unknown", "an origin the host holds nothing of: no outputs", map[string]any{"class": "org", "hall": Hall, "origin": hex.EncodeToString(make([]byte, 36))}, "ok")
	q("path", "from the first token", base("path", nil), "ok")
	q("path-from-the-latest-root-token", "", base("path", map[string]any{"token": id("recovery-6")}), "ok")
	q("path-from-a-step", "", base("path", map[string]any{"token": id("token-2")}), "ok")
	q("path-page", "", base("path", map[string]any{"limit": 2}), "ok")
	q("path-from-voided", "a voided token is on no path: no outputs", base("path", map[string]any{"token": id("token-4")}), "ok")
	q("set-roll", "", base("set", map[string]any{"set": "roll"}), "ok")
	q("set-roll-page", "", base("set", map[string]any{"set": "roll", "limit": 1}), "ok")
	q("set-roll-at-voided", "the state after a voided token", base("set", map[string]any{"set": "roll", "token": id("token-4")}), "ok")
	q("set-roll-at-resume", "the unresolved roll of the resume", base("set", map[string]any{"set": "roll", "token": id("resume-5")}), "ok")
	q("set-groups", "", base("set", map[string]any{"set": "groups"}), "ok")
	q("carrier-committed", "", base("carrier", map[string]any{"commitment": id("grant-1")}), "ok")
	q("carrier-uncommitted", "", base("carrier", map[string]any{"commitment": id("grant-uncommitted")}), "ok")
	q("carrier-of-another-organization", "", map[string]any{"class": "carrier", "hall": Hall, "origin": ob, "commitment": id("grant-1")}, "ok")
	q("group", "", base("group", map[string]any{"group": hex.EncodeToString(h.Team[:])}), "ok")
	q("origins-root", "", map[string]any{"class": "origins", "hall": Hall, "key": hex.EncodeToString(Root.Pub())}, "ok")
	q("origins-new-root", "", map[string]any{"class": "origins", "hall": Hall, "key": hex.EncodeToString(NewRoot.Pub())}, "ok")
	tq := func(tx string) map[string]any { return map[string]any{"class": "token", "hall": Hall, "token": tx} }
	q("token-voided", "a token by txid, voided included: the base recovery-6 folds on", tq(id("token-4")), "ok")
	q("token-on-the-path", "", tq(id("recovery-6")), "ok")
	q("token-of-the-second-organization", "", tq(id("token-b")), "ok")
	q("token-unknown", "a txid the host holds no token of: no outputs", tq(id("grant-1")), "ok")
	q("token-of-another-hall", "no outputs", map[string]any{"class": "token", "hall": "partner_hall_qmzkvtwrxp", "token": id("token-4")}, "ok")
	q("token-missing", "", map[string]any{"class": "token", "hall": Hall}, "question")
	q("token-with-an-origin", "the token class takes no origin", map[string]any{"class": "token", "hall": Hall, "origin": o, "token": id("token-4")}, "question")
	q("set-after-a-voided-token", "the set class's token: the state after any held token of the organization", base("set", map[string]any{"set": "roll", "token": id("token-4")}), "ok")
	q("unknown-class", "", map[string]any{"class": "history", "hall": Hall, "origin": o}, "question")
	q("field-the-class-does-not-take", "", base("org", map[string]any{"set": "roll"}), "question")
	q("upper-case-hex", "", map[string]any{"class": "org", "hall": Hall, "origin": hex.EncodeToString(origin[:])[:70] + "AB"}, "question")
	q("unknown-field", "", base("org", map[string]any{"history": true}), "question")
	q("limit-above-the-bound", "", base("path", map[string]any{"limit": index.MaxPath + 1}), "question")
	q("origin-missing", "", map[string]any{"class": "org", "hall": Hall}, "question")
	q("bad-hall", "", map[string]any{"class": "org", "hall": "Not_A_Hall", "origin": o}, "question")
	// One question has one spelling.
	qr := func(name, note, raw string) {
		h.Questions = append(h.Questions, HostQuestion{Name: name, Note: note, Query: raw, Want: "question"})
	}
	head := `"class":"org","hall":"` + Hall + `"`
	qr("field-name-upper-case", "field names are exact and lowercase", `{"CLASS":"org","hall":"`+Hall+`","origin":"`+o+`"}`)
	qr("field-name-mixed-case", "", `{`+head+`,"Origin":"`+o+`"}`)
	qr("field-twice", "a field given twice, even with one value", `{`+head+`,"origin":"`+o+`","origin":"`+o+`"}`)
	qr("field-not-taken-empty", "a field the class does not take, even empty", `{`+head+`,"origin":"`+o+`","key":""}`)
	qr("field-null", "a field is a string or absent, never null", `{`+head+`,"origin":"`+o+`","token":null}`)
	qr("origin-not-a-string", "", `{`+head+`,"origin":7}`)
	qr("limit-0", "limit is absent or at least 1", `{"class":"path","hall":"`+Hall+`","origin":"`+o+`","limit":0}`)
	qr("limit-not-an-integer", "", `{"class":"path","hall":"`+Hall+`","origin":"`+o+`","limit":1.5}`)
	qr("limit-a-string", "", `{"class":"path","hall":"`+Hall+`","origin":"`+o+`","limit":"2"}`)
	qr("token-empty", "a field taken but empty is not the field absent", `{"class":"path","hall":"`+Hall+`","origin":"`+o+`","token":""}`)
	qr("not-an-object", "", `["org"]`)
}

func txidOf(tx *transaction.Transaction) ([]byte, error) {
	id := borgrec.Txid(tx)
	return id[:], nil
}

// AnswerJSON is an answer as query-v2 pins it.
func AnswerJSON(a *index.Answer) map[string]any {
	if a.Result != nil || a.Outputs == nil {
		return map[string]any{"type": "freeform", "result": a.Result}
	}
	outs := []any{}
	for _, o := range a.Outputs {
		outs = append(outs, map[string]any{"txid": hex.EncodeToString(o.Txid[:]), "vout": o.Vout, "context": o.Context})
	}
	return map[string]any{"type": "output-list", "outputs": outs}
}

// plain is v through JSON, so the vectors compare as the files hold them.
func plain(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func (g *gen) hostVectors() {
	h := BuildHost()
	ctx := context.Background()
	roots := h.B.Roots()
	for _, r := range h.Refusals {
		hd := must(HeadersOf(roots, r.Tip))
		a, err := index.Admit(ctx, r.BEEF, r.Held, index.Host{Hall: r.Hall, Headers: hd})
		got := "ok"
		if err != nil {
			got = index.Reason(err)
		}
		if got != r.Want && g.err == nil {
			g.err = errorf("vectors2: refusal-v2 %s: got %s (%v), want %s", r.Name, got, err, r.Want)
		}
		e := map[string]any{"verdict": got, "notYet": index.NotYet[got]}
		if a != nil {
			e["txid"] = hex.EncodeToString(a.Txid[:])
			e["outputs"] = a.Outputs
			if a.Token != nil {
				e["kind"] = string(a.Kind)
			} else {
				e["kind"] = string(a.Carrier.Kind)
			}
		}
		g.add("refusal-v2", Case{Name: r.Name, Note: r.Note, Hex: map[string]string{"beef": hex.EncodeToString(r.BEEF)},
			Input: map[string]any{"hall": r.Hall, "tip": r.Tip}, Expect: e})
	}

	hd := must(HeadersOf(roots, HostTip))
	ix := index.New(index.Options{Headers: hd, Now: func() time.Time { return time.Unix(Created, 0) }})
	for i, s := range h.Steps {
		hd.TipAt = s.Tip
		in := map[string]any{"tip": s.Tip}
		if i == 0 {
			in["roots"] = roots
		}
		hexes := map[string]string{}
		if s.BEEF != nil {
			if _, _, err := ix.Submit(ctx, s.BEEF, nil, index.Host{Hall: Hall, Headers: hd}); err != nil && g.err == nil {
				g.err = errorf("vectors2: index-v2 %s: %v", s.Name, err)
			}
			hexes["beef"] = hex.EncodeToString(s.BEEF)
		}
		views := map[string]any{}
		for _, o := range s.Snap {
			views[hex.EncodeToString(o.Origin[:])] = plain(ix.View(ctx, o).Report())
		}
		g.add("index-v2", Case{Name: s.Name, Note: s.Note, Hex: hexes, Input: in, Expect: map[string]any{"views": views}})
	}
	hd.TipAt = HostTip
	for _, q := range h.Questions {
		p, err := index.ParseQuestion([]byte(q.Query))
		got := "ok"
		if err != nil {
			got = "question"
		}
		if got != q.Want && g.err == nil {
			g.err = errorf("vectors2: query-v2 %s: got %s (%v), want %s", q.Name, got, err, q.Want)
		}
		e := map[string]any{"verdict": got}
		if err == nil {
			a, err := ix.Answer(ctx, p)
			if err != nil && g.err == nil {
				g.err = errorf("vectors2: query-v2 %s: %v", q.Name, err)
			}
			if a != nil {
				e["answer"] = plain(AnswerJSON(a))
			}
		}
		g.add("query-v2", Case{Name: q.Name, Note: q.Note, Input: map[string]any{"query": json.RawMessage(q.Query)}, Expect: e})
	}
}

// shapeRefusals are submissions whose BEEF breaks its exact shape in ways
// a BEEF writer would not make, written byte by byte.
func (h *Host) shapeRefusals(fund, devFund, t0, t1, g1, G0, G1 *transaction.Transaction) {
	b := h.B
	add := func(name, note string, beef []byte, want string) {
		h.Refusals = append(h.Refusals, HostRefusal{Name: name, Note: note, BEEF: beef, Hall: Hall, Tip: HostTip, Want: want})
	}
	id := func(tx *transaction.Transaction) chainhash.Hash { return chainhash.Hash(*tx.TxID()) }
	st := id(t1)
	atomic := append([]byte{1, 1, 1, 1}, st[:]...)
	add("token-atomic-beef", "Atomic BEEF is not a submission", append(atomic, b.BEEF(t0, t1)...), "beef")
	add("token-twice-without-its-parent", "the subject twice in place of its parent", RawBEEF([]*transaction.MerklePath{b.Path(102, id(t1))}, []*transaction.Transaction{t1, t1}, []int{0, 0}), "beef")
	add("token-with-a-bump-no-transaction-names", "", RawBEEF([]*transaction.MerklePath{b.Path(101, id(t0)), b.Path(102, id(t1)), b.Path(100, id(fund))},
		[]*transaction.Transaction{t0, t1}, []int{0, 1}), "beef")
	add("group-record-two-paths-of-one-block", "the two trees of block 100 each with its own BUMP",
		RawBEEF([]*transaction.MerklePath{b.Path(100, id(fund)), b.Path(100, id(devFund))}, []*transaction.Transaction{fund, G0, devFund, G1}, []int{0, -1, 1, -1}), "beef")
	extra := b.Path(100, id(fund), id(devFund))
	for _, e := range extra.Path[0] {
		if e.Hash != nil && *e.Hash == id(devFund) {
			e.Txid = nil
		}
	}
	add("carrier-path-past-the-union", "the BUMP carries a leaf the carrier's tree does not need",
		RawBEEF([]*transaction.MerklePath{extra}, []*transaction.Transaction{fund, g1}, []int{0, -1}), "beef")
	dup := b.Path(100, id(fund))
	dup.Path[0] = append(dup.Path[0], dup.Path[0][0])
	add("carrier-path-leaf-twice", "", RawBEEF([]*transaction.MerklePath{dup}, []*transaction.Transaction{fund, g1}, []int{0, -1}), "beef")
	moved := b.Path(101, id(t0))
	moved.BlockHeight = 108
	add("token-parent-proof-not-in-the-headers", "the parent's path claims a block whose root it does not give: the subject's own proof is not enough",
		RawBEEF([]*transaction.MerklePath{moved, b.Path(102, id(t1))}, []*transaction.Transaction{t0, t1}, []int{0, 1}), "unmined")
	bare := *t0
	bare.Inputs = nil
	add("first-token-spending-nothing", "the BEEF reader refuses a transaction with no inputs", b.BEEF(&bare), "beef")
	cbare := *g1
	cbare.Inputs = nil
	add("carrier-spending-nothing", "", b.BEEF(&cbare), "beef")
}

// RawBEEF writes a BEEF V1 with the BUMPs and transactions given as they
// are: bumpOf names each transaction's BUMP, or -1 for none.
func RawBEEF(bumps []*transaction.MerklePath, txs []*transaction.Transaction, bumpOf []int) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0xEFBE0001))
	buf.Write(util.VarInt(len(bumps)).Bytes())
	for _, mp := range bumps {
		buf.Write(mp.Bytes())
	}
	buf.Write(util.VarInt(len(txs)).Bytes())
	for i, tx := range txs {
		buf.Write(tx.Bytes())
		if bumpOf[i] < 0 {
			buf.WriteByte(0)
			continue
		}
		buf.WriteByte(1)
		buf.Write(util.VarInt(bumpOf[i]).Bytes())
	}
	return buf.Bytes()
}
