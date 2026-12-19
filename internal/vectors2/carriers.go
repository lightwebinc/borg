package vectors2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"sort"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	sighash "github.com/bsv-blockchain/go-sdk/transaction/sighash"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/record"

	"github.com/lightwebinc/borg/borgrec"
)

// Members of the vectors.
var (
	Alice = party("alice", 0x71)
	Bob   = party("bob", 0x72)
	Carol = party("carol", 0x73)
)

// FundingTree is a stand-in for issuer's mined funding tree: n outputs of
// `<derive(issuer, "carrier")> OP_CHECKSIG <62 6f 02> OP_DROP`.
func FundingTree(issuer Party, n int, salt string) *transaction.Transaction {
	tx := transaction.NewTransaction()
	l := Label("funding-tree/%s", salt)
	id := chainhash.Hash(l)
	u := script.Script{script.Op0}
	tx.AddInput(&transaction.TransactionInput{SourceTXID: &id, SequenceNumber: 0xffffffff, UnlockingScript: &u})
	for i := 0; i < n; i++ {
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.FundingScript(issuer.Pub()))})
	}
	return tx
}

// CarrierOpts bends a carrier away from the contract, for near misses.
type CarrierOpts struct {
	LockTime *uint32 // nLockTime in place of 4102444800
	Lock     *Party  // the party whose key locks and signs the output, in place of the issuer
	Spend    *Party  // the party whose key signs the input, in place of the issuer
}

// CarrierTx is a carrier of rec by issuer on output vout of tree.
func CarrierTx(issuer Party, rec []byte, tree *transaction.Transaction, vout uint32, o CarrierOpts) *transaction.Transaction {
	lock, spend := issuer, issuer
	if o.Lock != nil {
		lock = *o.Lock
	}
	if o.Spend != nil {
		spend = *o.Spend
	}
	d := sha256.Sum256(rec)
	fs, err := lock.Child(borgrec.KeyCarrier).Sign(d[:])
	if err != nil {
		panic(err)
	}
	tx := transaction.NewTransaction()
	tx.LockTime = borgrec.CarrierLockTime
	if o.LockTime != nil {
		tx.LockTime = *o.LockTime
	}
	src := tree.Outputs[vout]
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: src.Satoshis, LockingScript: mustScript(borgrec.CarrierScript(lock.Pub(), rec, fs.Serialize()))})
	id := chainhash.Hash(*tree.TxID())
	tx.AddInput(&transaction.TransactionInput{SourceTXID: &id, SourceTxOutIndex: vout, SequenceNumber: 0})
	tx.Inputs[0].SetSourceTxOutput(src)
	digest, err := tx.CalcInputSignatureHash(0, sighash.Flag(borgrec.SigHashType))
	if err != nil {
		panic(err)
	}
	s, err := spend.Child(borgrec.KeyCarrier).Sign(digest)
	if err != nil {
		panic(err)
	}
	u := script.Script(push(append(s.Serialize(), borgrec.SigHashType)))
	tx.Inputs[0].UnlockingScript = &u
	return tx
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(fmt.Sprintf("vectors2: %v", err))
	}
	return v
}

func (g *gen) carrierVectors() {
	tree := ChainTree(Root, 2, "carriers")
	origin := borgrec.Outpoint(borgrec.Txid(tree), 0)
	elsewhere := borgrec.Outpoint(borgrec.Txid(tree), 1)
	dev := Devices[0]
	head := func(p Party) borgrec.Head { return borgrec.Head{Hall: Hall, Origin: origin, Issuer: p.Pub()} }
	emit := func(file, name, note string, tx, ftree *transaction.Transaction, reason string) *borgrec.Carrier {
		c, err := borgrec.CheckCarrierTx(tx, ftree)
		e := map[string]any{"verdict": g.want(file+" "+name, err, reason)}
		if err == nil {
			g.reg(tx)
			e["commitment"] = hx(c.Commitment[:])
			e["kind"] = string(c.Kind)
			e["issuer"] = hx(c.Head.Issuer)
			if k, en, ok := c.Entry(); ok {
				e["set"], e["qualifier"] = k.String(), hx(en.Qualifier)
			}
			if c.Grant != nil {
				vals, _ := c.Grant.CheckReveal()
				e["revealed"] = vals
			}
		}
		g.add(file, Case{Name: name, Note: note, Hex: map[string]string{"tree": TxHex(ftree), "carrier": TxHex(tx)}, Expect: e})
		return c
	}

	// Grants.
	rootTree, devTree := FundingTree(Root, 12, "root"), FundingTree(dev, 12, "device")
	grant := func(issuer Party, ftree *transaction.Transaction, vout uint32, subject Party, reveal bool, mut func(s *borgrec.GrantSpec)) *borgrec.Grant {
		iv := func(what, n string) [32]byte { return Label("grant/%s/%s/%s/%d", what, subject.Name, n, vout) }
		s := borgrec.GrantSpec{
			Hall: Hall, Origin: origin, Subject: subject.Priv.PubKey(), Serial: Label("serial/%s/%d", subject.Name, vout),
			Revocation: borgrec.Outpoint(borgrec.Txid(ftree), vout),
			Values:     map[string]string{"expiry": "2031-01-01T00:00:00Z", "scope": "member"},
			FieldKeys:  map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{}, Reveal: reveal,
		}
		for _, n := range borgrec.GrantFieldNames {
			s.FieldKeys[n], s.FieldIVs[n], s.KeyringIVs[n] = iv("key", n), iv("iv", n), iv("ring", n)
		}
		if mut != nil {
			mut(&s)
		}
		return must(borgrec.BuildGrant(context.Background(), issuer.Priv, s))
	}
	enc := func(r interface{ Encode() ([]byte, error) }) []byte { return must(r.Encode()) }
	gA := grant(Root, rootTree, 0, Alice, true, nil)
	cA := emit("grant-v2", "grant-by-root", "the root certifies; the fields are revealed", CarrierTx(Root, enc(gA), rootTree, 0, CarrierOpts{}), rootTree, "ok")
	gB := grant(dev, devTree, 0, Bob, true, nil)
	cB := emit("grant-v2", "grant-by-signer", "a signer certifies under its own key and funds the carrier from its own tree", CarrierTx(dev, enc(gB), devTree, 0, CarrierOpts{}), devTree, "ok")
	emit("grant-v2", "grant-opaque", "no reveal: the fields are read by the subject and the issuer only", CarrierTx(Root, enc(grant(Root, rootTree, 1, Carol, false, nil)), rootTree, 1, CarrierOpts{}), rootTree, "ok")
	emit("grant-v2", "revocation-not-the-funding-outpoint", "the certificate's revocation outpoint is another output of the tree",
		CarrierTx(Root, enc(grant(Root, rootTree, 3, Alice, true, nil)), rootTree, 2, CarrierOpts{}), rootTree, "grant-revocation")
	forged := grant(dev, rootTree, 4, Alice, true, nil)
	forged.Issuer = Root.Pub()
	emit("grant-v2", "certificate-by-another-key", "the record names the root as issuer; a signer signed the certificate", CarrierTx(Root, enc(forged), rootTree, 4, CarrierOpts{}), rootTree, "grant-signature")
	emit("grant-v2", "funding-of-another-key", "the issuer's carrier on an output of another key's funding tree, spent by that key",
		CarrierTx(Root, enc(grant(Root, devTree, 5, Alice, true, nil)), devTree, 5, CarrierOpts{Spend: &dev}), devTree, "funding")
	emit("grant-v2", "locked-to-another-key", "the output is locked to, and its fields signed by, a key that is not the record's issuer",
		CarrierTx(Root, enc(grant(Root, rootTree, 6, Alice, true, nil)), rootTree, 6, CarrierOpts{Lock: &dev}), rootTree, "lock")
	zero := uint32(0)
	above := uint32(borgrec.CarrierLockTime + 1)
	emit("grant-v2", "lock-time-above", "nLockTime 4102444801: the lock time is exactly 4102444800", CarrierTx(Root, enc(grant(Root, rootTree, 8, Alice, true, nil)), rootTree, 8, CarrierOpts{LockTime: &above}), rootTree, "mineable")
	emit("grant-v2", "mineable", "nLockTime 0", CarrierTx(Root, enc(grant(Root, rootTree, 7, Alice, true, nil)), rootTree, 7, CarrierOpts{LockTime: &zero}), rootTree, "mineable")
	withRole := *gA
	withRole.Fields = map[string][]byte{"expiry": gA.Fields["expiry"], "scope": gA.Fields["scope"], "role": gA.Fields["scope"]}
	_, err := withRole.Encode()
	g.add("grant-v2", Case{Name: "record-with-a-role-field", Note: "a grant carries an expiry and a scope and nothing else", Expect: map[string]any{"encode": g.want("grant with a role", err, "fields")}})
	g.add("grant-v2", Case{Name: "certificate-type", Note: "the BRC-52 type is the base64 of SHA-256 of the type string",
		Input: map[string]any{"typeString": borgrec.GrantTypeString}, Expect: map[string]any{"type": borgrec.GrantTypeBase64(), "preimage": hx(must(gA.Preimage()))}})

	// Policy records.
	team := GroupID("team")
	pol := func(issuer Party, kind uint64, role string, perms []string, mut func(p *borgrec.Policy)) *borgrec.Policy {
		p := &borgrec.Policy{Head: head(issuer), Kind: kind, Role: role, Permissions: perms, Created: Created}
		if mut != nil {
			mut(p)
		}
		return p
	}
	other := borgrec.OrgRef{Hall: "partner_hall_qmzkvtwrxp", Origin: borgrec.Outpoint(Label("partner"), 0)}
	otherTeam := other
	pg := GroupID("partner-team")
	otherTeam.Group = &pg
	defMod := pol(Root, borgrec.KindDefinition, "moderator", []string{"bweb/page/write", "bweb/site/*"}, nil)
	defMod2 := pol(Root, borgrec.KindDefinition, "moderator", []string{"bweb/page/write", "bweb/zone/*"}, nil)
	defChain := pol(Root, borgrec.KindDefinition, "chain", []string{"borg/admit/grant", "bweb/page/read"}, nil)
	bindKey := pol(Root, borgrec.KindBinding, "moderator", nil, func(p *borgrec.Policy) { p.To = Alice.Pub() })
	bindGroup := pol(dev, borgrec.KindBinding, "moderator", []string{"bweb/page/write"}, func(p *borgrec.Policy) { p.To = team[:]; p.Expiry = "2031-01-01T00:00:00Z" })
	bindOrg := pol(Root, borgrec.KindOrgBinding, "moderator", []string{"bweb/page/write"}, func(p *borgrec.Policy) { r := otherTeam; p.ToOrg = &r })
	bindOrgAll := pol(Root, borgrec.KindOrgBinding, "moderator", nil, func(p *borgrec.Policy) { r := other; p.ToOrg = &r })
	bindChain := pol(Root, borgrec.KindBinding, "chain", nil, func(p *borgrec.Policy) { p.To = Alice.Pub() })
	polTree := FundingTree(Root, 24, "policy")
	devPolTree := FundingTree(dev, 4, "device-policy")
	var cPol, cBindGroup *borgrec.Carrier
	for i, c := range []struct {
		name string
		p    *borgrec.Policy
	}{{"definition", defMod}, {"binding-to-a-key", bindKey}, {"binding-to-an-organization-group", bindOrg}, {"binding-to-an-organization", bindOrgAll}} {
		got := emit("policy-v2", c.name, "", CarrierTx(Root, enc(c.p), polTree, uint32(i), CarrierOpts{}), polTree, "ok")
		if i == 0 {
			cPol = got
		}
	}
	cBindGroup = emit("policy-v2", "binding-to-a-group-by-a-signer", "", CarrierTx(dev, enc(bindGroup), devPolTree, 0, CarrierOpts{}), devPolTree, "ok")
	for _, c := range []struct {
		name   string
		p      *borgrec.Policy
		reason string
	}{
		{"kind-3", pol(Root, 3, "moderator", nil, nil), "range"},
		{"definition-with-a-subject", pol(Root, borgrec.KindDefinition, "moderator", nil, func(p *borgrec.Policy) { p.To = Alice.Pub() }), "binding"},
		{"definition-with-an-expiry", pol(Root, borgrec.KindDefinition, "moderator", nil, func(p *borgrec.Policy) { p.Expiry = "2031-01-01T00:00:00Z" }), "binding"},
		{"binding-without-a-subject", pol(Root, borgrec.KindBinding, "moderator", nil, nil), "binding"},
		{"kind-1-to-an-organization", pol(Root, borgrec.KindBinding, "moderator", nil, func(p *borgrec.Policy) { r := other; p.ToOrg = &r }), "binding"},
		{"kind-2-to-a-key", pol(Root, borgrec.KindOrgBinding, "moderator", nil, func(p *borgrec.Policy) { p.To = Alice.Pub() }), "binding"},
		{"binding-to-the-anyone-key", pol(Root, borgrec.KindBinding, "moderator", nil, func(p *borgrec.Policy) { p.To = borgrec.AnyoneKey() }), "identity"},
		{"role-in-upper-case", pol(Root, borgrec.KindDefinition, "Moderator", nil, nil), "role"},
		{"permissions-descending", pol(Root, borgrec.KindDefinition, "moderator", []string{"bweb/site/*", "bweb/page/write"}, nil), "list"},
	} {
		_, err := c.p.Encode()
		g.add("policy-v2", Case{Name: c.name, Expect: map[string]any{"encode": g.want("policy "+c.name, err, c.reason)}})
	}
	// Effective permissions. An entry's commitment is a label: the fold is
	// not what these cases test.
	type ent struct {
		p       *borgrec.Policy
		missing bool
		q       []byte // a qualifier other than the record's
	}
	now := time.Unix(Created, 0).UTC()
	effective := func(name, note string, s borgrec.Subject, subject map[string]any, entries []ent, want []string) {
		var set []borgrec.PolicyRecord
		var in []map[string]any
		for i, e := range entries {
			q := e.p.Qualifier()
			if e.q != nil {
				q = e.q
			}
			r := borgrec.PolicyRecord{Entry: borgrec.Entry{Commitment: Label("policy/%s/%d", name, i), Qualifier: q}}
			row := map[string]any{"commitment": hx(r.Entry.Commitment[:]), "qualifier": hx(q), "record": nil}
			if !e.missing {
				r.Record = e.p
				row["record"] = hx(enc(e.p))
			}
			set = append(set, r)
			in = append(in, row)
		}
		got := borgrec.Effective(Hall, origin, s, set, now)
		g.check("effective "+name, fmt.Sprint(got) == fmt.Sprint(want))
		subject["key"] = hx(s.Key)
		subject["member"] = s.Member
		g.add("policy-v2", Case{Name: name, Note: note,
			Input:  map[string]any{"hall": Hall, "origin": hx(origin[:]), "now": now.Unix(), "subject": subject, "entries": in},
			Expect: map[string]any{"permissions": got}})
	}
	member := borgrec.Subject{Key: Alice.Pub(), Member: true}
	inTeam := borgrec.Subject{Key: Bob.Pub(), Member: true, Groups: [][16]byte{team}}
	partner := borgrec.Subject{Key: Carol.Pub(), MemberOf: func(r borgrec.OrgRef) bool {
		return r.Hall == other.Hall && r.Origin == other.Origin && (r.Group == nil || *r.Group == pg)
	}}
	partnerIn := func() map[string]any {
		return map[string]any{"memberOf": []any{map[string]any{"hall": other.Hall, "origin": hx(other.Origin[:]), "groups": []string{hx(pg[:])}}}}
	}
	effective("effective-binding-to-a-key", "a member bound to a role holds what its one definition carries", member, map[string]any{},
		[]ent{{p: defMod}, {p: bindKey}}, []string{"bweb/page/write", "bweb/site/*"})
	effective("effective-binding-to-a-group", "attenuated to the binding's permissions", inTeam, map[string]any{"groups": []string{hx(team[:])}},
		[]ent{{p: defMod}, {p: bindGroup}}, []string{"bweb/page/write"})
	effective("effective-key-binding-for-a-non-member", "a binding to a key gives nothing to a key that is not a current member",
		borgrec.Subject{Key: Alice.Pub()}, map[string]any{}, []ent{{p: defMod}, {p: bindKey}}, []string{})
	effective("effective-two-definitions", "a role defined twice carries the intersection", member, map[string]any{},
		[]ent{{p: defMod}, {p: defMod2}, {p: bindKey}}, []string{"bweb/page/write"})
	effective("effective-missing-definition", "one of the role's two definitions is an entry whose carrier the reader has not got: the role carries nothing", member, map[string]any{},
		[]ent{{p: defMod}, {p: defMod2, missing: true}, {p: bindKey}}, []string{})
	effective("effective-definition-under-another-qualifier", "the entry says the record defines another role: it counts for neither", member, map[string]any{},
		[]ent{{p: defMod, q: borgrec.PolicyQualifier(borgrec.KindDefinition, "archivist")}, {p: bindKey}}, []string{})
	effective("effective-kind-2", "a member of the partner's group, not a member here, holds the role attenuated", partner, partnerIn(),
		[]ent{{p: defMod}, {p: bindOrg}}, []string{"bweb/page/write"})
	effective("effective-kind-2-all-members", "", partner, partnerIn(), []ent{{p: defMod}, {p: bindOrgAll}}, []string{"bweb/page/write", "bweb/site/*"})
	eight := []ent{{p: defMod}}
	for i := 0; i < 8; i++ {
		eight = append(eight, ent{p: pol(Root, borgrec.KindOrgBinding, "moderator", nil, func(p *borgrec.Policy) {
			r := other
			if i > 0 {
				r = borgrec.OrgRef{Hall: other.Hall, Origin: borgrec.Outpoint(Label("partner/%d", i), 0)}
			}
			p.ToOrg = &r
		})})
	}
	effective("effective-eight-kind-2-entries", "eight kind 2 entries for one role still count", partner, partnerIn(), eight, []string{"bweb/page/write", "bweb/site/*"})
	nine := append(append([]ent(nil), eight...), ent{p: pol(Root, borgrec.KindOrgBinding, "moderator", nil, func(p *borgrec.Policy) {
		r := borgrec.OrgRef{Hall: other.Hall, Origin: borgrec.Outpoint(Label("partner/9"), 0)}
		p.ToOrg = &r
	}), missing: true})
	effective("effective-nine-kind-2-entries", "nine kind 2 entries for one role, counted from the entries whether or not their carriers are held: none of them gives anything", partner, partnerIn(), nine, []string{})
	both := borgrec.Subject{Key: Alice.Pub(), Member: true, MemberOf: partner.MemberOf}
	effective("effective-nine-kind-2-entries-and-a-key-binding", "the cap takes away the kind 2 bindings only", both, partnerIn(), append(append([]ent(nil), nine...), ent{p: bindKey}), []string{"bweb/page/write", "bweb/site/*"})
	effective("effective-borg-permission", "a permission of the service borg in a policy record means nothing", member, map[string]any{},
		[]ent{{p: defChain}, {p: bindChain}}, []string{"bweb/page/read"})
	expired := pol(Root, borgrec.KindBinding, "moderator", nil, func(p *borgrec.Policy) { p.To = Alice.Pub(); p.Expiry = "2026-01-01T00:00:00Z" })
	effective("effective-expired-binding", "", member, map[string]any{}, []ent{{p: defMod}, {p: expired}}, []string{})

	// Groups: the line g0, g1, g2 of the group "team".
	custody := must(borgrec.CustodyKey(Root.Pub()))
	k0, k1 := Label("epoch-key/0"), Label("epoch-key/1")
	c0, c1 := borgrec.Commitment(k0), borgrec.Commitment(k1)
	e0 := borgrec.EpochID(Hall, origin, team, 0, c0)
	e1 := borgrec.EpochID(Hall, origin, team, 1, c1)
	r0 := must(borgrec.ReceivingKey(k0, Hall, origin, team, 0)).PubKey().Compressed()
	r1 := must(borgrec.ReceivingKey(k1, Hall, origin, team, 1)).PubKey().Compressed()
	r2 := must(borgrec.ReceivingKey(Label("epoch-key/2"), Hall, origin, team, 2)).PubKey().Compressed()
	keysOf := func(ks ...[]byte) [][]byte {
		out := append([][]byte(nil), ks...)
		sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i], out[j]) < 0 })
		return out
	}
	wrapRec := func(issuer Party, epoch uint64, eid, k [32]byte, to ...[]byte) *borgrec.WrapRecord {
		w := &borgrec.WrapRecord{Head: head(issuer), Group: team, Epoch: epoch, EpochID: eid}
		for _, m := range keysOf(to...) {
			pk := must(ec.PublicKeyFromBytes(m))
			w.Entries = append(w.Entries, must(borgrec.WrapWithIV(issuer.Priv, pk, eid, uint32(epoch), k, Label("wrap-iv/%d/%x", epoch, m))))
		}
		return w
	}
	gTree, dTree := FundingTree(Root, 16, "group"), FundingTree(dev, 16, "device-group")
	w0 := wrapRec(Root, 0, e0, k0, custody, Alice.Pub())
	w0c := emit("group-v2", "wrap-epoch-0", "the epoch 0 key to both first members", CarrierTx(Root, enc(w0), gTree, 0, CarrierOpts{}), gTree, "ok")
	g0 := &borgrec.Group{Head: head(Root), Group: team, Name: "Team", Commitment: c0, Add: keysOf(custody, Alice.Pub()), Count: 2,
		Members: borgrec.MembersRoot(keysOf(custody, Alice.Pub())), Wraps: [][32]byte{w0c.Commitment}, Created: Created, Receive: r0}
	g0c := emit("group-v2", "record-gseq-0", "the group's first record: epoch 0, the custody key and one member", CarrierTx(Root, enc(g0), gTree, 1, CarrierOpts{}), gTree, "ok")
	w1 := wrapRec(dev, 0, e0, k0, Bob.Pub())
	w1c := emit("group-v2", "wrap-to-an-added-member", "a signer that holds the group's permission releases the epoch 0 key to the member it adds", CarrierTx(dev, enc(w1), dTree, 0, CarrierOpts{}), dTree, "ok")
	g1 := &borgrec.Group{Head: head(dev), Group: team, Seq: 1, Prev: g0c.Commitment, Name: "Team", Commitment: c0, Add: keysOf(Bob.Pub()), Count: 3,
		Members: borgrec.MembersRoot(keysOf(custody, Alice.Pub(), Bob.Pub())), Wraps: [][32]byte{w1c.Commitment}, Created: Created + 60, Receive: r0}
	g1c := emit("group-v2", "record-gseq-1-adds", "a member joins in the same epoch", CarrierTx(dev, enc(g1), dTree, 1, CarrierOpts{}), dTree, "ok")
	w2 := wrapRec(Root, 1, e1, k1, custody, Alice.Pub())
	w2c := emit("group-v2", "wrap-epoch-1", "", CarrierTx(Root, enc(w2), gTree, 2, CarrierOpts{}), gTree, "ok")
	g2 := &borgrec.Group{Head: head(Root), Group: team, Seq: 2, Prev: g1c.Commitment, Name: "Team", Epoch: 1, EpochSeq: 2, Commitment: c1, Remove: keysOf(Bob.Pub()), Count: 2,
		Members: borgrec.MembersRoot(keysOf(custody, Alice.Pub())), Wraps: [][32]byte{w2c.Commitment}, Created: Created + 120, Receive: r1}
	g2c := emit("group-v2", "record-gseq-2-removes", "a removal begins epoch 1 with a new commitment", CarrierTx(Root, enc(g2), gTree, 3, CarrierOpts{}), gTree, "ok")
	// A second record at gseq 1, and a wrap of epoch 1 nobody names.
	g1x := *g1
	g1x.Head, g1x.Add, g1x.Created = head(Root), keysOf(Carol.Pub()), Created+61
	g1x.Members, g1x.Wraps = borgrec.MembersRoot(keysOf(custody, Alice.Pub(), Carol.Pub())), nil
	g1xc := emit("group-v2", "record-gseq-1-again", "another record at gseq 1: admitted, because each is a successor of gseq 0", CarrierTx(Root, enc(&g1x), gTree, 4, CarrierOpts{}), gTree, "ok")
	wx := wrapRec(Root, 1, e1, k1, Bob.Pub())
	wxc := emit("group-v2", "wrap-not-named", "a wrap of epoch 1 to the removed member, which no group record names", CarrierTx(Root, enc(wx), gTree, 5, CarrierOpts{}), gTree, "ok")

	// Wrap records a host refuses from bytes (section 12.2): each is w0 with
	// one thing changed, written without the encoder's checks.
	wrapBytes := func(w *borgrec.WrapRecord) []byte {
		es := make([]cbor.Value, len(w.Entries))
		for i, e := range w.Entries {
			es[i] = e
		}
		return must(record.Encode(cbor.Map{
			{Key: 0, Val: borgrec.MagicWrap}, {Key: 1, Val: w.Hall}, {Key: 2, Val: w.Origin[:]}, {Key: 3, Val: w.Issuer},
			{Key: 4, Val: w.Group[:]}, {Key: 5, Val: w.Epoch}, {Key: 6, Val: w.EpochID[:]}, {Key: 7, Val: es},
		}, nil, borgrec.MaxCarrierRecord))
	}
	mutEntry := func(i int, f func(e []byte) []byte) func(w *borgrec.WrapRecord) {
		return func(w *borgrec.WrapRecord) { w.Entries[i] = f(append([]byte(nil), w.Entries[i]...)) }
	}
	anyone := borgrec.AnyoneKey()
	for _, c := range []struct {
		name, note, reason string
		mut                func(w *borgrec.WrapRecord)
	}{
		{"wrap-refused-no-entries", "an empty entries list", "list", func(w *borgrec.WrapRecord) { w.Entries = nil }},
		{"wrap-refused-17-entries", "more than 16 entries", "list", func(w *borgrec.WrapRecord) {
			for len(w.Entries) < 17 {
				w.Entries = append(w.Entries, w.Entries[0])
			}
		}},
		{"wrap-refused-unsorted", "recipients descending", "entry", func(w *borgrec.WrapRecord) { w.Entries[0], w.Entries[1] = w.Entries[1], w.Entries[0] }},
		{"wrap-refused-duplicate-recipient", "one recipient twice", "entry", func(w *borgrec.WrapRecord) { w.Entries[1] = w.Entries[0] }},
		{"wrap-refused-181-bytes", "a wrap one byte short", "entry", mutEntry(0, func(e []byte) []byte { return e[:181] })},
		{"wrap-refused-183-bytes", "a wrap one byte long", "entry", mutEntry(0, func(e []byte) []byte { return append(e, 0) })},
		{"wrap-refused-version", "a version other than 42 42 10 33", "entry", mutEntry(0, func(e []byte) []byte { e[3] = 0x34; return e })},
		{"wrap-refused-sender", "a sender other than the issuer", "entry", mutEntry(0, func(e []byte) []byte { copy(e[4:37], Alice.Pub()); return e })},
		{"wrap-refused-anyone-recipient", "the anyone key as recipient", "entry", mutEntry(0, func(e []byte) []byte { copy(e[37:70], anyone); return e })},
		{"wrap-refused-key-id", "a key id that is not SHA-256(epoch id || epoch)", "entry", mutEntry(0, func(e []byte) []byte { e[70] ^= 1; return e })},
		{"wrap-refused-epoch", "the record's epoch is not the one its wraps' key ids name", "entry", func(w *borgrec.WrapRecord) { w.Epoch = 1 }},
	} {
		w := *w0
		w.Entries = append([][]byte(nil), w0.Entries...)
		c.mut(&w)
		b := wrapBytes(&w)
		_, err := borgrec.DecodeWrap(b)
		g.add("group-v2", Case{Name: c.name, Note: c.note, Hex: map[string]string{"record": hx(b)}, Expect: map[string]any{"verdict": g.want("group-v2 "+c.name, err, c.reason)}})
	}

	g.add("group-v2", Case{Name: "epoch-id", Note: "SHA-256(hall || origin || group || epoch as 4 bytes big endian || commitment)",
		Input:  map[string]any{"hall": Hall, "origin": hx(origin[:]), "group": hx(team[:]), "epoch": 1, "commitment": hx(c1[:]), "epochKey": hx(k1[:])},
		Expect: map[string]any{"epochId": hx(e1[:]), "releaseKeyId": hx(func() []byte { id := borgrec.ReleaseKeyID(e1, 1); return id[:] }()), "invoice": borgrec.ReleaseInvoice(e1, 1)}})
	g.add("group-v2", Case{Name: "receiving-key", Note: "HKDF-SHA-256(ikm = epoch key, salt = hall || origin || group || epoch as 4 bytes big endian, info \"borg group receiving v2\"), 32 bytes mod n: the private half; expect.receive is its public key, which the epoch's group records carry",
		Input:  map[string]any{"hall": Hall, "origin": hx(origin[:]), "group": hx(team[:]), "epoch": 1, "epochKey": hx(k1[:])},
		Expect: map[string]any{"receive": hx(r1)}})
	anyoneRecv := *g0
	anyoneRecv.Receive = borgrec.AnyoneKey()
	_, err = anyoneRecv.Encode()
	g.want("anyone receive", err, "identity")
	// The bytes of g0 with its receiving key swapped for the anyone key, as
	// a writer that skips the check would send them.
	g0b := enc(g0)
	anyBytes := bytes.Replace(g0b, r0, borgrec.AnyoneKey(), 1)
	g.check("anyone receive bytes", !bytes.Equal(anyBytes, g0b))
	_, err = borgrec.DecodeGroup(anyBytes)
	g.add("group-v2", Case{Name: "record-receive-is-the-anyone-key", Hex: map[string]string{"record": hx(anyBytes)}, Expect: map[string]any{"decode": g.want("anyone receive decode", err, "identity")}})
	g.check("epoch id of the record", g2.EpochID() == e1 && g0.EpochID() == e0 && e0 != e1 &&
		borgrec.EpochID(Hall, elsewhere, team, 1, c1) != e1)

	withheld := map[*borgrec.Carrier]bool{}
	requalified := map[*borgrec.Carrier][]byte{}
	line := func(name, note string, reason string, wantMembers [][]byte, wantEpoch uint64, cs ...*borgrec.Carrier) *borgrec.GroupState {
		var rs []borgrec.GroupRecord
		var es []borgrec.Entry
		var in []map[string]any
		for _, c := range cs {
			_, e, _ := c.Entry()
			if q, ok := requalified[c]; ok {
				e.Qualifier = q
			}
			es = append(es, e)
			row := map[string]any{"commitment": hx(c.Commitment[:]), "qualifier": hx(e.Qualifier), "record": nil}
			if !withheld[c] {
				rs = append(rs, borgrec.GroupRecord{Commitment: c.Commitment, Record: c.Group})
				row["record"] = hx(c.Record)
			}
			in = append(in, row)
		}
		st, err := borgrec.ReadGroup(Hall, origin, team, es, rs)
		e := map[string]any{"verdict": g.want("group "+name, err, reason)}
		if err == nil {
			ms := make([]string, len(st.Members))
			for i, m := range st.Members {
				ms[i] = hx(m)
			}
			id := st.Tip.EpochID()
			e["members"], e["epoch"], e["gseq"], e["epochId"], e["commitment"] = ms, st.Tip.Epoch, st.Tip.Seq, hx(id[:]), hx(st.Tip.Commitment[:])
			g.check("group "+name+" members", fmt.Sprint(st.Members) == fmt.Sprint(keysOf(wantMembers...)) && st.Tip.Epoch == wantEpoch)
		}
		g.add("group-v2", Case{Name: name, Note: note, Input: map[string]any{"hall": Hall, "origin": hx(origin[:]), "group": hx(team[:]), "entries": in}, Expect: e})
		return st
	}
	full := line("line", "three records form one line: the removed member is out and epoch 1 is current", "ok", [][]byte{custody, Alice.Pub()}, 1, g2c, g0c, g1c)
	short := line("line-with-the-rotation-removed", "the groups set without the entry of the record that rotated. Only a root token can leave this state, since a step that removes a group record adds one of a higher epoch; read from the entries, the earlier epoch is current and the member it removed is back. Members and senders who saw epoch 1 refuse it", "ok",
		[][]byte{custody, Alice.Pub(), Bob.Pub()}, 0, g0c, g1c)
	line("fork", "two records at gseq 1: the whole group fails closed", "group-line", nil, 0, g0c, g1c, g1xc)
	line("gap", "gseq 0 and gseq 2 with nothing between", "group-line", nil, 0, g0c, g2c)
	line("prev-is-not-the-record-before", "the record at gseq 2 follows the other gseq 1", "group-line", nil, 0, g0c, g1xc, g2c)
	line("no-first-record", "", "group-line", nil, 0, g1c, g2c)
	withheld[g2c] = true
	line("entry-without-its-record", "the groups set holds three entries of the group and the reader has the records of two: a host that withholds the record that rotated would otherwise leave a shorter line that reads well", "group-line", nil, 0, g0c, g1c, g2c)
	withheld[g2c] = false
	requalified[g2c] = borgrec.GroupQualifier(team, 7)
	line("entry-epoch-not-its-records", "the entry that commits the gseq 2 record says epoch 7 and the record says 1: a step judged by the entry's epoch would not be the step the record makes", "group-line", nil, 0, g0c, g1c, g2c)
	delete(requalified, g2c)
	if full != nil && short != nil {
		named := func(st *borgrec.GroupState, c *borgrec.Carrier) bool {
			return borgrec.CheckEpochRecord(st.Line[c.Wrap.Epoch*2].Record, c.Wrap) == nil && st.Names(c.Commitment, c.Wrap.Epoch, c.Head.Issuer)
		}
		g.check("wraps named", named(full, w0c) && named(full, w1c) && named(full, w2c) && !full.Names(wxc.Commitment, 1, Root.Pub()) &&
			!full.Names(w2c.Commitment, 1, dev.Pub()) && !short.Names(w2c.Commitment, 1, Root.Pub()) && short.Names(w1c.Commitment, 0, dev.Pub()))
		g.add("group-v2", Case{Name: "wraps-named-and-not", Note: "a wrap is current when a current record of its group and epoch, with its issuer, names it. Against the line, and against the line with the rotation removed",
			Input: map[string]any{"wraps": map[string]string{"epoch0": hx(w0c.Commitment[:]), "added": hx(w1c.Commitment[:]), "epoch1": hx(w2c.Commitment[:]), "notNamed": hx(wxc.Commitment[:])},
				"issuers": map[string]string{"epoch0": hx(Root.Pub()), "added": hx(dev.Pub()), "epoch1": hx(Root.Pub()), "notNamed": hx(Root.Pub())}},
			Expect: map[string]any{"line": map[string]bool{"epoch0": true, "added": true, "epoch1": true, "notNamed": false},
				"lineWithTheRotationRemoved": map[string]bool{"epoch0": true, "added": true, "epoch1": false, "notNamed": false}}})
	}
	// Transitions a host refuses from bytes.
	for _, c := range []struct {
		name, note, reason string
		mut                func(n *borgrec.Group)
	}{
		{"transition-removal-without-a-new-epoch", "", "rotation", func(n *borgrec.Group) { n.Epoch, n.EpochSeq, n.Commitment = 0, 0, c0 }},
		{"transition-new-epoch-with-the-old-commitment", "", "rotation", func(n *borgrec.Group) { n.Commitment = c0 }},
		{"transition-same-epoch-another-commitment", "", "rotation", func(n *borgrec.Group) {
			n.Remove, n.Add, n.Count, n.Epoch, n.EpochSeq = nil, keysOf(Carol.Pub()), 4, 0, 0
		}},
		{"transition-wrong-prev", "", "step", func(n *borgrec.Group) { n.Prev = g0c.Commitment }},
		{"transition-epoch-rises-by-two", "an epoch rises by one at a time. This case was admitted before the cap: a holder could then jump the epoch to any height", "step", func(n *borgrec.Group) { n.Epoch = 2; n.Receive = r2 }},
		{"transition-new-epoch-with-the-old-receiving-key", "", "rotation", func(n *borgrec.Group) { n.Receive = r0 }},
		{"transition-same-epoch-another-receiving-key", "", "rotation", func(n *borgrec.Group) {
			n.Remove, n.Add, n.Count, n.Epoch, n.EpochSeq, n.Commitment = nil, keysOf(Carol.Pub()), 4, 0, 0, c0
			n.Members = borgrec.MembersRoot(keysOf(custody, Alice.Pub(), Bob.Pub(), Carol.Pub()))
		}},
		{"transition-count", "", "count", func(n *borgrec.Group) { n.Count = 3 }},
		{"transition-another-organization", "", "step", func(n *borgrec.Group) { n.Origin = elsewhere }},
	} {
		n := *g2
		c.mut(&n)
		err := borgrec.CheckGroupTransition(g1, g1c.Commitment, &n)
		g.add("group-v2", Case{Name: c.name, Note: c.note, Hex: map[string]string{"prev": hx(g1c.Record), "prevCommitment": hx(g1c.Commitment[:]), "next": hx(enc(&n))},
			Expect: map[string]any{"verdict": g.want(c.name, err, c.reason)}})
	}
	fall := *g2
	fall.Seq, fall.Prev, fall.Epoch, fall.EpochSeq, fall.Commitment, fall.Receive, fall.Remove, fall.Add = 3, g2c.Commitment, 0, 3, c0, r0, nil, nil
	g.add("group-v2", Case{Name: "transition-epoch-falls", Hex: map[string]string{"prev": hx(g2c.Record), "prevCommitment": hx(g2c.Commitment[:]), "next": hx(enc(&fall))},
		Expect: map[string]any{"verdict": g.want("epoch falls", borgrec.CheckGroupTransition(g2, g2c.Commitment, &fall), "step")}})
	g.add("group-v2", Case{Name: "transition-ok", Hex: map[string]string{"prev": hx(g1c.Record), "prevCommitment": hx(g1c.Commitment[:]), "next": hx(g2c.Record)},
		Expect: map[string]any{"verdict": g.want("transition", borgrec.CheckGroupTransition(g1, g1c.Commitment, g2), "ok")}})

	// Pages.
	idx := GroupID("index")
	ik := Label("index-epoch-key")
	var entries []borgrec.IndexEntry
	for i := 0; i < 40; i++ {
		app := []string{"bweb", "bdns", "bsecret"}[i%3]
		entries = append(entries, borgrec.IndexEntry{App: app, Unit: fmt.Sprintf("unit-%02d.example", i), Key: Devices[i%9].Child(fmt.Sprintf("unit %d", i)).PubKey().Compressed(),
			Label: fmt.Sprintf("%s/unit/%s", app, bytes.Repeat([]byte{byte('a' + i%26)}, 60+i)), Added: uint64(Created + i)})
	}
	pages := must(borgrec.Pack(entries))
	g.check("packing", len(pages) > 1)
	sk := must(borgrec.SealingKey(ik, idx, 3))
	pTree := FundingTree(dev, len(pages)+2, "pages")
	var packed []map[string]any
	total := 0
	for i, pe := range pages {
		p := &borgrec.Page{Head: head(dev), Group: idx, Epoch: 3, Created: Created}
		n := Label("page-nonce/%d", i)
		copy(p.Nonce[:], n[:])
		if err := p.Seal(ik, pe); err != nil {
			panic(err)
		}
		c := emit("page-v2", fmt.Sprintf("page-%d", i), "a sealed page on its carrier", CarrierTx(dev, enc(p), pTree, uint32(i), CarrierOpts{}), pTree, "ok")
		back, err := c.Page.Open(ik)
		g.check("page opens", err == nil && len(back) == len(pe))
		_, err = c.Page.Open(k0)
		g.want("page under another key", err, "page")
		units := make([]string, len(pe))
		for j, e := range pe {
			units[j] = e.App + "/" + e.Unit
		}
		plain := must(borgrec.PagePlain(pe))
		packed = append(packed, map[string]any{"entries": units, "plaintext": hx(plain), "nonce": hx(p.Nonce[:]), "sealed": hx(p.Sealed)})
		total += len(pe)
	}
	g.check("every entry is packed once", total == len(entries))
	var all []map[string]any
	for _, e := range entries {
		all = append(all, map[string]any{"app": e.App, "unit": e.Unit, "key": hx(e.Key), "label": e.Label, "added": e.Added})
	}
	g.add("page-v2", Case{Name: "sealing-and-packing", Note: "the sealing key is HKDF-SHA-256 of the epoch key, no salt, info \"borg index v2\" || group || epoch (4 bytes big endian). Entries sorted by (app, unit) as bytes fill pages in order, each taking entries until the next would not fit in 3,840 bytes; each plaintext is the CBOR map {0: entries} padded with zero bytes, sealed by AES-256-GCM with no additional data Each page is sealed with AES-256-GCM, additional data hall || origin",
		Input:  map[string]any{"epochKey": hx(ik[:]), "hall": Hall, "origin": hx(origin[:]), "group": hx(idx[:]), "epoch": 3, "entries": all},
		Expect: map[string]any{"sealingKey": hx(sk[:]), "pages": packed}})
	// The largest entry is at most 330 bytes, and 11 of them fit a page.
	big := borgrec.IndexEntry{App: string(bytes.Repeat([]byte("a"), 16)), Key: Root.Pub(), Label: string(bytes.Repeat([]byte("l"), 128)), Added: borgrec.MaxSafe}
	var bigs []borgrec.IndexEntry
	for i := 0; i < 12; i++ {
		e := big
		e.Unit = string(bytes.Repeat([]byte{byte('a' + i)}, 128))
		bigs = append(bigs, e)
	}
	bp := must(borgrec.Pack(bigs))
	g.check("a page holds at least 11 of the largest entry", len(bp) == 2 && len(bp[0]) >= 11)
	g.add("page-v2", Case{Name: "largest-entries", Note: "twelve entries of the greatest size: the first page takes at least 11",
		Expect: map[string]any{"pages": []int{len(bp[0]), len(bp[1])}}})
	// Plaintexts a reader refuses.
	good := must(borgrec.PagePlain(pages[len(pages)-1]))
	trailing := append([]byte(nil), good...)
	trailing[len(trailing)-1] = 1
	for _, c := range []struct {
		name string
		b    []byte
	}{{"plaintext-short", good[:len(good)-1]}, {"plaintext-padding-not-zero", trailing}, {"plaintext-not-a-map", make([]byte, borgrec.PagePlainLen)}} {
		_, err := borgrec.ParsePlain(c.b)
		g.add("page-v2", Case{Name: c.name, Hex: map[string]string{"plaintext": hx(c.b)}, Expect: map[string]any{"verdict": g.want(c.name, err, "page")}})
	}
	_, err = borgrec.PagePlain([]borgrec.IndexEntry{pages[0][1], pages[0][0]})
	g.add("page-v2", Case{Name: "entries-out-of-order", Expect: map[string]any{"verdict": g.want("entries out of order", err, "page")}})
	short3855 := &borgrec.Page{Head: head(dev), Group: idx, Epoch: 3, Created: Created, Sealed: make([]byte, borgrec.PageSealedLen-1)}
	_, err = short3855.Encode()
	g.add("page-v2", Case{Name: "sealed-3855-bytes", Expect: map[string]any{"encode": g.want("short page", err, "page")}})

	// Qualifiers: a carrier against the entry that would commit it.
	pageC := must(borgrec.CheckCarrierTx(CarrierTx(dev, enc(func() *borgrec.Page {
		p := &borgrec.Page{Head: head(dev), Group: idx, Epoch: 3, Created: Created}
		_ = p.Seal(ik, pages[0])
		return p
	}()), pTree, uint32(len(pages)), CarrierOpts{}), pTree))
	otherGroup := GroupID("other")
	for _, c := range []struct {
		name, note string
		c          *borgrec.Carrier
		set        borgrec.SetKind
		q          []byte
		origin     [borgrec.OriginLen]byte
		want       bool
	}{
		{"grant-under-its-issuer", "", cA, borgrec.SetRoll, borgrec.RollQualifier(Root.Pub()), origin, true},
		{"grant-under-another-issuer", "the entry says a signer issued a grant the root certified", cA, borgrec.SetRoll, borgrec.RollQualifier(dev.Pub()), origin, false},
		{"signer-grant-under-the-root", "the entry says the root issued a grant a signer certified", cB, borgrec.SetRoll, borgrec.RollQualifier(Root.Pub()), origin, false},
		{"definition-under-its-role", "", cPol, borgrec.SetPolicy, borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator"), origin, true},
		{"definition-under-another-role", "", cPol, borgrec.SetPolicy, borgrec.PolicyQualifier(borgrec.KindDefinition, "archivist"), origin, false},
		{"definition-entered-as-a-binding", "", cPol, borgrec.SetPolicy, borgrec.PolicyQualifier(borgrec.KindBinding, "moderator"), origin, false},
		{"binding-entered-as-a-definition", "", cBindGroup, borgrec.SetPolicy, borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator"), origin, false},
		{"group-record-under-its-group", "", g0c, borgrec.SetGroups, borgrec.GroupQualifier(team, 0), origin, true},
		{"group-record-under-another-group", "", g0c, borgrec.SetGroups, borgrec.GroupQualifier(otherGroup, 0), origin, false},
		{"page-in-the-index", "", pageC, borgrec.SetIndex, nil, origin, true},
		{"page-in-the-groups-set", "", pageC, borgrec.SetGroups, borgrec.GroupQualifier(idx, 0), origin, false},
		{"policy-record-in-the-roll", "", cPol, borgrec.SetRoll, borgrec.RollQualifier(Root.Pub()), origin, false},
		{"carrier-of-another-organization", "the same key's other chain commits the carrier: it names the first chain's origin and counts for neither", cA, borgrec.SetRoll, borgrec.RollQualifier(Root.Pub()), elsewhere, false},
		{"wrap-in-any-set", "a wrap is committed by no entry: a group record names it", w0c, borgrec.SetGroups, borgrec.GroupQualifier(team, 0), origin, false},
	} {
		got := c.c.Counts(c.set, borgrec.Entry{Commitment: c.c.Commitment, Qualifier: c.q}, Hall, c.origin)
		g.check("qualifier "+c.name, got == c.want)
		g.add("qualifier-v2", Case{Name: c.name, Note: c.note,
			Hex:    map[string]string{"record": hx(c.c.Record), "commitment": hx(c.c.Commitment[:]), "qualifier": hx(c.q), "origin": hx(c.origin[:])},
			Input:  map[string]any{"hall": Hall, "set": c.set.String()},
			Expect: map[string]any{"counts": got}})
	}
}
