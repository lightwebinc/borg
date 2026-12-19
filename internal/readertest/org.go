package readertest

import (
	"bytes"
	"context"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

// Org builds one organization in a World: carriers published to the
// hosts, and tokens mined one block apart, each committing what it is told.
type Org struct {
	W      *World
	Hall   string
	Origin [borgrec.OriginLen]byte
	Root   v2.Party
	// Tx and Rec are the canonical tokens so far; the last is the tip.
	Tx  []*transaction.Transaction
	Rec []*borgrec.Org
	// State is the state after the tip.
	State [4]borgrec.State
	// Height is the height the next token is mined at.
	Height uint32

	// Opaque is minted into the seq 0 record.
	Opaque bool

	tree  *transaction.Transaction
	trees map[string]*transaction.Transaction
	vouts map[string]uint32
	salt  string
}

// NewOrg is an organization under root in hall, not yet minted; salt
// keeps its trees apart from another's.
func NewOrg(w *World, hall string, root v2.Party, salt string) *Org {
	tree := v2.ChainTree(root, 1, salt)
	return &Org{
		W: w, Hall: hall, Origin: borgrec.Outpoint(borgrec.Txid(tree), 0), Root: root, Height: 101,
		tree: tree, trees: map[string]*transaction.Transaction{}, vouts: map[string]uint32{}, salt: salt,
		State: [4]borgrec.State{{}, {}, {}, {}},
	}
}

func (o *Org) head(issuer v2.Party) borgrec.Head {
	return borgrec.Head{Hall: o.Hall, Origin: o.Origin, Issuer: issuer.Pub()}
}

// carrier publishes rec by issuer and returns the entry that commits it.
func (o *Org) carrier(issuer v2.Party, rec []byte) borgrec.Entry {
	tree, ok := o.trees[issuer.Name]
	if !ok {
		tree = v2.FundingTree(issuer, 48, o.salt+"/"+issuer.Name)
		o.trees[issuer.Name] = tree
	}
	vout := o.vouts[issuer.Name]
	o.vouts[issuer.Name]++
	tx := v2.CarrierTx(issuer, rec, tree, vout, v2.CarrierOpts{})
	o.W.Publish(tx, tree)
	c, err := borgrec.CheckCarrierTx(tx, tree)
	if err != nil {
		panic(fmt.Sprintf("readertest: %v", err))
	}
	_, e, ok := c.Entry()
	if !ok {
		panic("readertest: a carrier no set holds")
	}
	return e
}

// Grant publishes a grant by issuer to subject with scope and expiry,
// revealed unless opaque.
func (o *Org) Grant(issuer, subject v2.Party, scope, expiry string, opaque bool) borgrec.Entry {
	vout := o.vouts[issuer.Name]
	tree, ok := o.trees[issuer.Name]
	if !ok {
		tree = v2.FundingTree(issuer, 48, o.salt+"/"+issuer.Name)
		o.trees[issuer.Name] = tree
	}
	l := func(what, n string) [32]byte {
		return v2.Label("rt/%s/%s/%s/%s/%d", o.salt, what, subject.Name, n, vout)
	}
	s := borgrec.GrantSpec{
		Hall: o.Hall, Origin: o.Origin, Subject: subject.Priv.PubKey(), Serial: l("serial", ""),
		Revocation: borgrec.Outpoint(borgrec.Txid(tree), vout),
		Values:     map[string]string{"expiry": expiry, "scope": scope},
		FieldKeys:  map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{}, Reveal: !opaque,
	}
	for _, n := range borgrec.GrantFieldNames {
		s.FieldKeys[n], s.FieldIVs[n], s.KeyringIVs[n] = l("key", n), l("iv", n), l("ring", n)
	}
	g, err := borgrec.BuildGrant(context.Background(), issuer.Priv, s)
	if err != nil {
		panic(err)
	}
	return o.carrier(issuer, must(g.Encode()))
}

// Policy publishes a policy record by issuer.
func (o *Org) Policy(issuer v2.Party, p borgrec.Policy) borgrec.Entry {
	p.Head = o.head(issuer)
	if p.Created == 0 {
		p.Created = v2.Created
	}
	return o.carrier(issuer, must(p.Encode()))
}

// Group publishes a group record by issuer; its head is filled in.
func (o *Org) Group(issuer v2.Party, g borgrec.Group) (borgrec.Entry, [32]byte) {
	g.Head = o.head(issuer)
	if g.Created == 0 {
		g.Created = v2.Created
	}
	e := o.carrier(issuer, must(g.Encode()))
	return e, e.Commitment
}

// GroupRecord is a group record at gseq with members, its epoch keyed by
// a label, following prev.
func (o *Org) GroupRecord(id [borgrec.GroupIDLen]byte, gseq, epoch, epochSeq uint64, prev [32]byte, before, add, remove [][]byte) borgrec.Group {
	k := v2.Label("rt/%s/epoch/%x/%d", o.salt, id, epoch)
	recv, err := borgrec.ReceivingKey(k, o.Hall, o.Origin, id, uint32(epoch))
	if err != nil {
		panic(err)
	}
	members := map[string][]byte{}
	for _, m := range before {
		members[string(m)] = m
	}
	for _, m := range remove {
		delete(members, string(m))
	}
	for _, m := range add {
		members[string(m)] = m
	}
	var all [][]byte
	for _, m := range members {
		all = append(all, m)
	}
	return borgrec.Group{
		Group: id, Seq: gseq, Prev: prev, Name: "Team", Epoch: epoch, EpochSeq: epochSeq, Commitment: borgrec.Commitment(k),
		Add: sorted(add), Remove: sorted(remove), Count: uint64(len(all)), Members: borgrec.MembersRoot(sorted(all)), Receive: recv.PubKey().Compressed(),
	}
}

func sorted(a [][]byte) [][]byte {
	out := append([][]byte(nil), a...)
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i], out[j]) < 0 })
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(fmt.Sprintf("readertest: %v", err))
	}
	return v
}

func (o *Org) lists(rec *borgrec.Org, add, remove []borgrec.Entry) {
	for k := borgrec.SetRoll; k <= borgrec.SetIndex; k++ {
		var a, r []borgrec.Entry
		for _, e := range add {
			if setOf(e) == k {
				a = append(a, e)
			}
		}
		for _, e := range remove {
			if setOf(e) == k {
				r = append(r, e)
			}
		}
		rec.Sets[k], o.State[k] = v2.Apply(o.State[k], a, r)
	}
}

// setOf tells an entry's set by its qualifier's length: 33 roll, 16+4
// groups, 1+role policy.
func setOf(e borgrec.Entry) borgrec.SetKind {
	switch {
	case len(e.Qualifier) == 33:
		return borgrec.SetRoll
	case len(e.Qualifier) == borgrec.GroupQualifierLen:
		if _, _, ok := borgrec.GroupEntry(e.Qualifier); ok {
			return borgrec.SetGroups
		}
	}
	return borgrec.SetPolicy
}

func (o *Org) mine(tx *transaction.Transaction, rec *borgrec.Org) *transaction.Transaction {
	o.W.Mine(tx, o.Height)
	o.Height++
	o.Tx, o.Rec = append(o.Tx, tx), append(o.Rec, rec)
	return tx
}

// Mint mines the seq 0 token with signers, committing add.
func (o *Org) Mint(signers []borgrec.Signer, add ...borgrec.Entry) *transaction.Transaction {
	rec := v2.First(o.Root, o.tree, 0, signers, min(uint64(len(signers)), 1))
	rec.Hall, rec.Opaque = o.Hall, o.Opaque
	o.lists(rec, add, nil)
	return o.mine(v2.FirstTx(o.Root, o.tree, 0, rec), rec)
}

// Step mines a step on the tip by the signer by.
func (o *Org) Step(by v2.Party, add, remove []borgrec.Entry) *transaction.Transaction {
	p, pTx := o.Rec[len(o.Rec)-1], o.Tx[len(o.Tx)-1]
	rec := v2.Next(pTx, p, by)
	o.lists(rec, add, remove)
	return o.mine(v2.StepTx(pTx, p, rec, by), rec)
}

// RootStep mines a root step on the tip.
func (o *Org) RootStep(add, remove []borgrec.Entry) *transaction.Transaction {
	p, pTx := o.Rec[len(o.Rec)-1], o.Tx[len(o.Tx)-1]
	anchor := o.anchorTx()
	rec := v2.RootNext(pTx, p, pTx, borgrec.ByRoot)
	o.lists(rec, add, remove)
	return o.mine(v2.RootStep(o.Root, o.Root.Child(borgrec.KeyOrg), pTx, p, anchor, rec), rec)
}

// anchorTx is the latest root token's transaction.
func (o *Org) anchorTx() *transaction.Transaction {
	for i := len(o.Rec) - 1; i >= 0; i-- {
		if o.Rec[i].IsRoot() {
			return o.Tx[i]
		}
	}
	panic("readertest: no root token")
}

// Halt spends the tip's token output to something that is no token, by
// the signer by.
func (o *Org) Halt(by v2.Party) *transaction.Transaction {
	tx := v2.Junk(o.Tx[len(o.Tx)-1], borgrec.VoutToken, by.Child(borgrec.KeyOrg), v2.UnlockSigners)
	o.W.Mine(tx, o.Height)
	o.Height++
	return tx
}

// Tip is the tip's txid.
func (o *Org) Tip() [32]byte { return borgrec.Txid(o.Tx[len(o.Tx)-1]) }

// EpochKey is the epoch key GroupRecord keys epoch of group id with.
func (o *Org) EpochKey(id [borgrec.GroupIDLen]byte, epoch uint64) [32]byte {
	return v2.Label("rt/%s/epoch/%x/%d", o.salt, id, epoch)
}

// Wrap publishes a wrap record by issuer, its head filled in, and returns
// its carrier's commitment. No set holds a wrap: a group record names it.
func (o *Org) Wrap(issuer v2.Party, w borgrec.WrapRecord) [32]byte {
	w.Head = o.head(issuer)
	tree, ok := o.trees[issuer.Name]
	if !ok {
		tree = v2.FundingTree(issuer, 48, o.salt+"/"+issuer.Name)
		o.trees[issuer.Name] = tree
	}
	vout := o.vouts[issuer.Name]
	o.vouts[issuer.Name]++
	tx := v2.CarrierTx(issuer, must(w.Encode()), tree, vout, v2.CarrierOpts{})
	o.W.Publish(tx, tree)
	c, err := borgrec.CheckCarrierTx(tx, tree)
	if err != nil {
		panic(fmt.Sprintf("readertest: %v", err))
	}
	return c.Commitment
}

// RootStepWith is RootStep with the record changed by mutate before it
// is signed: a root token whose declared sets its lists do not reach, say,
// which leaves them unresolved.
func (o *Org) RootStepWith(add, remove []borgrec.Entry, mutate func(*borgrec.Org)) *transaction.Transaction {
	p, pTx := o.Rec[len(o.Rec)-1], o.Tx[len(o.Tx)-1]
	anchor := o.anchorTx()
	rec := v2.RootNext(pTx, p, pTx, borgrec.ByRoot)
	o.lists(rec, add, remove)
	mutate(rec)
	return o.mine(v2.RootStep(o.Root, o.Root.Child(borgrec.KeyOrg), pTx, p, anchor, rec), rec)
}
