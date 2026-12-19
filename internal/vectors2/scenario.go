package vectors2

import (
	"bytes"
	"encoding/json"
	"fmt"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
)

// Case is one vector: named bytes and what a conforming implementation
// reaches from them.
type Case struct {
	Name   string            `json:"name"`
	Note   string            `json:"note,omitempty"`
	Hex    map[string]string `json:"hex,omitempty"`
	Input  any               `json:"input,omitempty"`
	Expect map[string]any    `json:"expect"`
}

type file struct {
	Vectors string `json:"vectors"`
	Note    string `json:"note"`
	Cases   []Case `json:"cases"`
}

// gen collects the cases and every transaction built, and remembers the
// first expectation that did not hold.
type gen struct {
	files map[string]*file
	// Txs are the transactions whose inputs a script interpreter must
	// accept (the package's tests run one over them).
	Txs []*transaction.Transaction
	err error
}

func (g *gen) add(name string, c Case) {
	g.files[name].Cases = append(g.files[name].Cases, c)
}

func (g *gen) reg(tx *transaction.Transaction) *transaction.Transaction {
	g.Txs = append(g.Txs, tx)
	return tx
}

// want records that err is the refusal `reason` ("ok" for none) and fails
// the run when it is not.
func (g *gen) want(what string, err error, reason string) string {
	got := "ok"
	if err != nil {
		got = borgrec.Reason(err)
	}
	if got != reason && g.err == nil {
		g.err = fmt.Errorf("vectors2: %s: got %s (%v), want %s", what, got, err, reason)
	}
	return got
}

func (g *gen) check(what string, ok bool) {
	if !ok && g.err == nil {
		g.err = fmt.Errorf("vectors2: %s does not hold", what)
	}
}

// AllPerms is every action of the service borg, each over everything.
var AllPerms = []string{
	borgrec.PermAdmitGrant, "borg/bind/*", "borg/define/*", borgrec.PermDropSigner,
	"borg/group/*", borgrec.PermIndexPage, borgrec.PermRevokeGrant,
}

func clone(o *borgrec.Org) *borgrec.Org {
	c := *o
	c.Signers = make([]borgrec.Signer, len(o.Signers))
	for i, s := range o.Signers {
		c.Signers[i] = borgrec.Signer{Key: s.Key, Permissions: append([]string(nil), s.Permissions...)}
	}
	c.By = append([]uint64(nil), o.By...)
	return &c
}

// first is a seq 0 record under root spending output vout of tree.
func first(root Party, tree *transaction.Transaction, vout uint32, signers []borgrec.Signer, quorum uint64) *borgrec.Org {
	return &borgrec.Org{
		Hall: Hall, Org: root.Pub(), Name: "Example", Created: Created,
		Signers: signers, Quorum: quorum, By: []uint64{borgrec.ByRoot}, Recovery: Recovery.Pub(),
		Sets: Empty(), Origin: borgrec.Outpoint(borgrec.Txid(tree), vout),
	}
}

func firstTx(root Party, tree *transaction.Transaction, vout uint32, o *borgrec.Org) *transaction.Transaction {
	return Token(o, root.Child(borgrec.KeyOrg), In{Tx: tree, Vout: vout, Keys: []*ec.PrivateKey{root.Child(borgrec.KeyChain)}, Unlock: UnlockOne})
}

func entry(set borgrec.SetKind, name string, q []byte) borgrec.Entry {
	return borgrec.Entry{Commitment: Label("%s/%s", set, name), Qualifier: q}
}

// next is the record of a step on parentTx by the signers named, changing
// nothing yet.
func next(parentTx *transaction.Transaction, parent *borgrec.Org, by ...Party) *borgrec.Org {
	o := clone(parent)
	o.Seq, o.Prev, o.Base = parent.Seq+1, borgrec.Txid(parentTx), borgrec.Txid(parentTx)
	o.By = nil
	for _, p := range by {
		o.By = append(o.By, Position(parent.Signers, p))
	}
	for i := range o.By {
		for j := i + 1; j < len(o.By); j++ {
			if o.By[j] < o.By[i] {
				o.By[i], o.By[j] = o.By[j], o.By[i]
			}
		}
	}
	for k := range o.Sets {
		o.Sets[k].Add, o.Sets[k].Remove = nil, nil
	}
	return o
}

// byOrder is the parties in the order of their positions among signers,
// which is the order their signatures must take.
func byOrder(signers []borgrec.Signer, by []Party) []Party {
	out := append([]Party(nil), by...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if Position(signers, out[j]) < Position(signers, out[i]) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func stepTx(parentTx *transaction.Transaction, parent, o *borgrec.Org, unlock Unlock, sigHash byte, signedBy ...Party) *transaction.Transaction {
	signedBy = byOrder(parent.Signers, signedBy)
	keys := make([]*ec.PrivateKey, len(signedBy))
	for i, p := range signedBy {
		keys[i] = p.Child(borgrec.KeyOrg)
	}
	var fieldKey *ec.PrivateKey
	for _, p := range signedBy {
		if len(o.By) > 0 && Position(parent.Signers, p) == o.By[0] {
			fieldKey = p.Child(borgrec.KeyOrg)
		}
	}
	if fieldKey == nil {
		fieldKey = signedBy[0].Child(borgrec.KeyOrg)
	}
	return Token(o, fieldKey, In{Tx: parentTx, Vout: borgrec.VoutToken, Keys: keys, Unlock: unlock, SigHash: sigHash})
}

// rootUnlock is the root's unlock of parent's token output.
func rootUnlock(parent *borgrec.Org) Unlock {
	if len(parent.Signers) == 0 {
		return UnlockOne
	}
	return UnlockRoot
}

// rootStep is a root step by signer (the parent's root) to the record o:
// it spends parentTx's token output and anchorTx's anchor.
func rootStep(signer Party, field *ec.PrivateKey, parentTx *transaction.Transaction, parent *borgrec.Org, anchorTx *transaction.Transaction, o *borgrec.Org) *transaction.Transaction {
	return Token(o, field,
		In{Tx: parentTx, Vout: borgrec.VoutToken, Keys: []*ec.PrivateKey{signer.Child(borgrec.KeyOrg)}, Unlock: rootUnlock(parent)},
		In{Tx: anchorTx, Vout: borgrec.VoutAnchor, Keys: []*ec.PrivateKey{signer.Child(borgrec.KeyAnchor)}, Unlock: UnlockOne})
}

// resume is a resume by signer: it spends anchorTx's anchor only.
func resume(signer Party, field *ec.PrivateKey, anchorTx *transaction.Transaction, o *borgrec.Org) *transaction.Transaction {
	return Token(o, field, In{Tx: anchorTx, Vout: borgrec.VoutAnchor, Keys: []*ec.PrivateKey{signer.Child(borgrec.KeyAnchor)}, Unlock: UnlockOne})
}

// rootNext is the record of a root token on parentTx.
func rootNext(parentTx *transaction.Transaction, parent *borgrec.Org, base *transaction.Transaction, by uint64) *borgrec.Org {
	o := clone(parent)
	o.Seq, o.Prev, o.Base = parent.Seq+1, borgrec.Txid(parentTx), borgrec.Txid(base)
	o.By = []uint64{by}
	for k := range o.Sets {
		o.Sets[k].Add, o.Sets[k].Remove = nil, nil
	}
	return o
}

func recoveryTx(key Party, pTx *transaction.Transaction, o *borgrec.Org) *transaction.Transaction {
	k := key.Child(borgrec.KeyRecover)
	return Token(o, k, In{Tx: pTx, Vout: borgrec.VoutRecovery, Keys: []*ec.PrivateKey{k}, Unlock: UnlockOne})
}

func txid(tx *transaction.Transaction) string {
	id := borgrec.Txid(tx)
	return hx(id[:])
}

func walkExpect(w *borgrec.Walked) map[string]any {
	spine := make([]string, len(w.Spine))
	for i, id := range w.Spine {
		spine[i] = hx(id[:])
	}
	steps := make([]string, len(w.Steps))
	for i, id := range w.Steps {
		steps[i] = hx(id[:])
	}
	return map[string]any{"status": w.Status, "spine": spine, "steps": steps, "tip": hx(w.Tip[:]), "rootHeight": w.RootHeight}
}

// Generate builds every version 2 vector file. The error is the first
// expectation that did not hold.
func Generate() (map[string][]byte, error) {
	g, err := build()
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for name, f := range g.files {
		b, err := json.MarshalIndent(f, "", "  ")
		if err != nil {
			return nil, err
		}
		out[name+".json"] = append(b, '\n')
	}
	return out, nil
}

// Transactions are the transactions of the vectors whose every input a
// script interpreter must accept.
func Transactions() ([]*transaction.Transaction, error) {
	g, err := build()
	if err != nil {
		return nil, err
	}
	return g.Txs, nil
}

func build() (*gen, error) {
	g := &gen{files: map[string]*file{}}
	for name, note := range map[string]string{
		"org-v2":       "The organization record and the four locking scripts. expect.read is ReadTokenScript's verdict on hex.script: ok, or the refusal.",
		"step-v2":      "A step against its parent. expect.verdict is the verdict on hex.step given hex.parent: ok, or the refusal. A refused step is not a token: the chain is halted at the parent.",
		"fold-v2":      "The state after each token of one chain, in the order the tokens were mined, void tokens included. A set whose resolved is false is unresolved.",
		"spine-v2":     "The canonical walk. Each hex key is a mined transaction and, after the @, the height of its block; a key that begins withheld: is a mined transaction the view names as a spender and does not have. expect is the walk from the first token expect.first, with the header tip at the greatest height. A case with hex.parent is a root token judged from bytes: expect.verdict from hex.tx, its parent hex.parent and the transaction hex.anchorTx of the anchor it spends.",
		"recovery-v2":  "The recovery choice by mined heights, and the walk it gives. Heights are in expect.heights, or after the @ of a hex key.",
		"origin-v2":    "Two chains under one key are two organizations.",
		"grant-v2":     "Grant carriers. expect.verdict is the verdict on hex.carrier given hex.tree, the funding tree it spends: ok, or the refusal.",
		"policy-v2":    "Policy records and effective permissions. In an effective case, input.entries are the current entries of the policy set, each with its record or null where the reader has not got the carrier; expect.permissions is the subject's effective set.",
		"group-v2":     "Group records. In a line case, input.entries are the current entries of the groups set under the group's identifier, each with its record or null where the reader has not got the carrier; expect is the group read from them, or the refusal group-line.",
		"page-v2":      "Index pages: the sealing key, a sealed page, and the canonical packing.",
		"qualifier-v2": "A carrier against the entry that would commit it. expect.counts is false when the carrier's own fields do not give the entry's set, qualifier or organization.",
		"refusal-v2":   "Admission (docs/host.md). hex.beef is a submission to the topic of input.hall, judged against the headers of index-v2's first case at the header tip input.tip; expect.verdict is ok or the refusal label, expect.notYet whether that refusal is not final, and for an admission the outputs admitted and the kind.",
		"index-v2":     "The index, one host fed the submissions in order. The headers are the roots in the first case's input.roots; input.tip is the header tip when the case's submission (hex.beef, if any) is admitted and the views reported. expect.views are the organizations' views after it, by origin.",
		"query-v2":     "ls_borg's questions, asked of the host after every index-v2 case, at the last case's tip. expect.verdict is ok or the refusal question; expect.answer an output list (each output's txid, index and context) or a freeform result.",
	} {
		g.files[name] = &file{Vectors: name, Note: note + " Token transactions carry no funding input and no change."}
	}
	g.orgVectors()
	g.stepVectors()
	g.foldVectors()
	g.spineVectors()
	g.recoveryVectors()
	g.originVectors()
	g.carrierVectors()
	g.clauseVectors()
	g.hostVectors()
	return g, g.err
}

func (g *gen) orgVectors() {
	tree := ChainTree(Root, 1, "org")
	for _, c := range []struct {
		name    string
		signers int
		quorum  uint64
	}{{"lock-no-signers", 0, 0}, {"lock-1-signer", 1, 1}, {"lock-8-signers-quorum-1", 8, 1}, {"lock-8-signers-quorum-2", 8, 2}} {
		o := first(Root, tree, 0, Signers(AllPerms, Devices[:c.signers]...), c.quorum)
		tx := g.reg(firstTx(Root, tree, 0, o))
		s := []byte(*tx.Outputs[0].LockingScript)
		t, err := borgrec.ReadTokenScript(s)
		verdict := g.want(c.name, err, "ok")
		_, ferr := borgrec.CheckFirstTx(tx)
		g.want(c.name+" first token", ferr, "ok")
		g.check(c.name+" classifies as a token", borgrec.Classify(s) == borgrec.KindToken)
		g.add("org-v2", Case{Name: c.name,
			Hex:    map[string]string{"record": hx(t.Record), "script": hx(s), "tx": TxHex(tx), "anchor": hx(*tx.Outputs[1].LockingScript), "recoveryAnchor": hx(*tx.Outputs[2].LockingScript)},
			Expect: map[string]any{"read": verdict, "kind": string(borgrec.Classify(s)), "recordBytes": len(t.Record)}})
	}
	// Near misses, each a script no record gives.
	o8 := first(Root, tree, 0, Signers(AllPerms, Devices[:8]...), 1)
	rec8, _ := o8.Encode()
	good, _ := borgrec.TokenScript(o8, rec8, FieldSig(Root.Child(borgrec.KeyOrg), rec8))
	keysAt := 1 + 35 + 1 + 1 // OP_IF, the root lock, OP_ELSE, OP_m
	ninth, _ := ec.PublicKeyFromBytes(Devices[8].Pub())
	nine := append([]byte(nil), good[:keysAt+8*34]...)
	nine = append(append(nine, 33), ninth.Compressed()...)
	nine = append(nine, script.Op9)
	nine = append(nine, good[keysAt+8*34+1:]...)
	unsorted := append([]byte(nil), good...)
	copy(unsorted[keysAt:keysAt+34], good[keysAt+34:keysAt+68])
	copy(unsorted[keysAt+34:keysAt+68], good[keysAt:keysAt+34])
	zero := append([]byte(nil), good...)
	zero[keysAt-1] = script.Op0
	o0 := first(Root, tree, 0, nil, 0)
	rec0, _ := o0.Encode()
	plain, _ := borgrec.TokenScript(o0, rec0, FieldSig(Root.Child(borgrec.KeyOrg), rec0))
	o1 := first(Root, tree, 0, Signers(AllPerms, Devices[0]), 1)
	rec1, _ := o1.Encode()
	one, _ := borgrec.TokenScript(o1, rec1, FieldSig(Root.Child(borgrec.KeyOrg), rec1))
	lock1 := bytes.Index(one, []byte{script.OpENDIF}) + 1
	quorumOnPlain := append(append([]byte(nil), one[:lock1]...), plain[35:]...)
	for _, c := range []struct {
		name, note string
		s          []byte
	}{
		{"near-9-signers", "nine keys and OP_9 in the multisignature branch", nine},
		{"near-unsorted-keys", "the first two signer keys exchanged: not the record's order", unsorted},
		{"near-quorum-0-with-signers", "OP_0 where the quorum is", zero},
		{"near-quorum-on-no-signer-form", "a record with no signers under a lock with a multisignature branch", quorumOnPlain},
	} {
		_, err := borgrec.ReadTokenScript(c.s)
		g.add("org-v2", Case{Name: c.name, Note: c.note, Hex: map[string]string{"script": hx(c.s)},
			Expect: map[string]any{"read": g.want(c.name, err, "lock")}})
	}
	fund, _ := borgrec.FundingScript(Devices[0].Pub())
	chain, _ := borgrec.ChainFundingScript(Root.Pub())
	anchor, _ := borgrec.AnchorScript(Root.Pub())
	rec, _ := borgrec.RecoveryScript(Recovery.Pub())
	custody, _ := borgrec.CustodyKey(Root.Pub())
	g.check("classify", borgrec.Classify(fund) == borgrec.KindFunding && borgrec.Classify(chain) == borgrec.KindFunding &&
		borgrec.Classify(anchor) == borgrec.KindAnchor && borgrec.Classify(rec) == borgrec.KindRecovery)
	g.add("org-v2", Case{Name: "scripts-and-keys", Note: "the tagged outputs under the root key, a device key and the recovery key, and the root's custody key",
		Hex: map[string]string{"root": hx(Root.Pub()), "device": hx(Devices[0].Pub()), "recovery": hx(Recovery.Pub()),
			"funding": hx(fund), "chainFunding": hx(chain), "anchor": hx(anchor), "recoveryAnchor": hx(rec), "custody": hx(custody)},
		Expect: map[string]any{"funding": "funding", "chainFunding": "funding", "anchor": "anchor", "recoveryAnchor": "recovery-anchor"}})
	// A signer that is the custody key, a ninth signer, and a quorum
	// without signers are refused by the record itself.
	bad := first(Root, tree, 0, []borgrec.Signer{{Key: custody}}, 1)
	_, err := bad.Encode()
	g.add("org-v2", Case{Name: "record-signer-is-custody-key", Expect: map[string]any{"encode": g.want("custody signer", err, "signers")}})
	bad = first(Root, tree, 0, Signers(nil, Devices...), 1)
	_, err = bad.Encode()
	g.add("org-v2", Case{Name: "record-9-signers", Expect: map[string]any{"encode": g.want("nine signers", err, "signers")}})
	bad = first(Root, tree, 0, nil, 1)
	_, err = bad.Encode()
	g.add("org-v2", Case{Name: "record-quorum-without-signers", Expect: map[string]any{"encode": g.want("quorum without signers", err, "signers")}})
	bad = first(Root, tree, 0, Signers([]string{"bsecret/release/x"}, Devices[0]), 1)
	_, err = bad.Encode()
	g.add("org-v2", Case{Name: "record-signer-permission-outside-borg", Expect: map[string]any{"encode": g.want("foreign permission", err, "permission")}})
}

func (g *gen) stepVectors() {
	tree := ChainTree(Root, 1, "step")
	team := GroupID("team")
	other := GroupID("other")
	all, none, narrow := Devices[0], Devices[1], Devices[2]
	signers := Signers(nil, all, none, narrow)
	for i := range signers {
		switch {
		case bytes.Equal(signers[i].Key, all.Pub()):
			signers[i].Permissions = AllPerms
		case bytes.Equal(signers[i].Key, narrow.Pub()):
			signers[i].Permissions = []string{"borg/define/team-*", borgrec.PermGroup(team[:])}
		}
	}
	parent := first(Root, tree, 0, signers, 1)
	parentTx := g.reg(firstTx(Root, tree, 0, parent))
	emit := func(name, note string, tx *transaction.Transaction, reason string) {
		_, err := borgrec.CheckStepTx(parentTx, tx)
		g.add("step-v2", Case{Name: name, Note: note, Hex: map[string]string{"parent": TxHex(parentTx), "step": TxHex(tx)},
			Expect: map[string]any{"verdict": g.want(name, err, reason), "txid": txid(tx)}})
	}
	change := func(by Party, set borgrec.SetKind, add bool, e borgrec.Entry) *transaction.Transaction {
		o := next(parentTx, parent, by)
		if add {
			o.Sets[set].Add = []borgrec.Entry{e}
		} else {
			o.Sets[set].Remove = []borgrec.Entry{e}
		}
		return g.reg(stepTx(parentTx, parent, o, UnlockSigners, 0, by))
	}
	rows := []struct {
		name string
		set  borgrec.SetKind
		add  bool
		e    borgrec.Entry
	}{
		{"admit-grant", borgrec.SetRoll, true, entry(borgrec.SetRoll, "alice", borgrec.RollQualifier(all.Pub()))},
		{"revoke-grant", borgrec.SetRoll, false, entry(borgrec.SetRoll, "alice", borgrec.RollQualifier(Root.Pub()))},
		{"add-definition", borgrec.SetPolicy, true, entry(borgrec.SetPolicy, "def", borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator"))},
		{"remove-definition", borgrec.SetPolicy, false, entry(borgrec.SetPolicy, "def", borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator"))},
		{"add-binding", borgrec.SetPolicy, true, entry(borgrec.SetPolicy, "bind", borgrec.PolicyQualifier(borgrec.KindBinding, "moderator"))},
		{"add-binding-to-organization", borgrec.SetPolicy, true, entry(borgrec.SetPolicy, "bind2", borgrec.PolicyQualifier(borgrec.KindOrgBinding, "moderator"))},
		{"remove-binding", borgrec.SetPolicy, false, entry(borgrec.SetPolicy, "bind", borgrec.PolicyQualifier(borgrec.KindBinding, "moderator"))},
		{"add-group-record", borgrec.SetGroups, true, entry(borgrec.SetGroups, "g0", borgrec.GroupQualifier(team, 0))},
		{"add-page", borgrec.SetIndex, true, entry(borgrec.SetIndex, "p0", nil)},
		{"remove-page", borgrec.SetIndex, false, entry(borgrec.SetIndex, "p0", nil)},
	}
	for _, r := range rows {
		emit(r.name, "by a signer that holds the permission", change(all, r.set, r.add, r.e), "ok")
		emit(r.name+"-without-permission", "by a signer that holds none", change(none, r.set, r.add, r.e), "authority")
	}
	emit("admit-grant-issued-by-another", "the entry's issuer is not a signing key",
		change(all, borgrec.SetRoll, true, entry(borgrec.SetRoll, "bob", borgrec.RollQualifier(Root.Pub()))), "authority")
	emit("define-under-prefix", "borg/define/team-* covers team-a",
		change(narrow, borgrec.SetPolicy, true, entry(borgrec.SetPolicy, "team-a", borgrec.PolicyQualifier(borgrec.KindDefinition, "team-a"))), "ok")
	emit("define-outside-prefix", "borg/define/team-* does not cover moderator",
		change(narrow, borgrec.SetPolicy, true, entry(borgrec.SetPolicy, "def", borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator"))), "authority")
	emit("bind-with-define-only", "borg/define/team-* is not borg/bind/team-a",
		change(narrow, borgrec.SetPolicy, true, entry(borgrec.SetPolicy, "bind-a", borgrec.PolicyQualifier(borgrec.KindBinding, "team-a"))), "authority")
	emit("group-named", "borg/group/<team> covers the team's records",
		change(narrow, borgrec.SetGroups, true, entry(borgrec.SetGroups, "g0", borgrec.GroupQualifier(team, 0))), "ok")
	emit("group-other", "borg/group/<team> does not cover another group",
		change(narrow, borgrec.SetGroups, true, entry(borgrec.SetGroups, "h0", borgrec.GroupQualifier(other, 0))), "authority")

	// Epochs only rise: removing a group record adds one above it.
	swap := func(by Party, remove, add []borgrec.Entry) *transaction.Transaction {
		o := next(parentTx, parent, by)
		o.Sets[borgrec.SetGroups].Remove, o.Sets[borgrec.SetGroups].Add = remove, add
		return g.reg(stepTx(parentTx, parent, o, UnlockSigners, 0, by))
	}
	g0e := entry(borgrec.SetGroups, "g0", borgrec.GroupQualifier(team, 1))
	g1e := entry(borgrec.SetGroups, "g1", borgrec.GroupQualifier(team, 2))
	g1same := entry(borgrec.SetGroups, "g1", borgrec.GroupQualifier(team, 1))
	g1other := entry(borgrec.SetGroups, "h1", borgrec.GroupQualifier(other, 2))
	emit("remove-group-record", "by a signer that holds the permission: it removes a record of epoch 1 and adds one of epoch 2", swap(all, []borgrec.Entry{g0e}, []borgrec.Entry{g1e}), "ok")
	emit("remove-group-record-without-permission", "by a signer that holds none", swap(none, []borgrec.Entry{g0e}, []borgrec.Entry{g1e}), "authority")
	emit("remove-group-record-without-a-higher-epoch", "a step that removes a group record and adds none: removing a rotation would make an earlier epoch and its receiving key current again", swap(all, []borgrec.Entry{g0e}, nil), "rotation")
	emit("remove-group-record-adding-the-same-epoch", "", swap(all, []borgrec.Entry{g0e}, []borgrec.Entry{g1same}), "rotation")
	g3e := entry(borgrec.SetGroups, "g3", borgrec.GroupQualifier(team, 3))
	g2low := entry(borgrec.SetGroups, "g2", borgrec.GroupQualifier(team, 2))
	emit("remove-group-record-adding-two-above", "removes epoch 1 and adds epoch 3: an added epoch is at most one above the highest removed", swap(all, []borgrec.Entry{g0e}, []borgrec.Entry{g3e}), "rotation")
	emit("remove-two-records-adding-between", "removes epochs 1 and 3 and adds epoch 2: the added epoch is above the lowest removed and not the highest", swap(all, []borgrec.Entry{g0e, g3e}, []borgrec.Entry{g2low}), "rotation")
	junk := entry(borgrec.SetGroups, "junk", borgrec.GroupQualifier(team, borgrec.MaxEpoch))
	emit("junk-entry-at-the-highest-epoch", "a holder of the group's permission adds an entry at epoch 2^32 - 1 with no carrier behind it. It is admitted: an add is not held to the group's line. Readers then have no group (an entry without its record), and no step can remove the entry, since none can add an epoch above it. The group is dead until the root's token removes the entry (see junk-entry-removed-by-the-root)", swap(all, nil, []borgrec.Entry{junk}), "ok")
	emit("junk-entry-removed-by-a-signer", "", swap(all, []borgrec.Entry{junk}, nil), "rotation")
	mend := rootNext(parentTx, parent, parentTx, borgrec.ByRoot)
	mend.Sets[borgrec.SetGroups].Remove = []borgrec.Entry{junk}
	mendTx := g.reg(rootStep(Root, Root.Child(borgrec.KeyOrg), parentTx, parent, parentTx, mend))
	_, _, err := borgrec.CheckRootTx(parentTx, parentTx, mendTx)
	g.add("spine-v2", Case{Name: "junk-entry-removed-by-the-root", Note: "the root's token removes the junk group entry and adds nothing: rule 6 binds steps only, so retiring or mending a group is a root action",
		Hex: map[string]string{"parent": TxHex(parentTx), "anchorTx": TxHex(parentTx), "tx": TxHex(mendTx)}, Expect: map[string]any{"verdict": g.want("root mends junk", err, "ok")}})
	emit("remove-group-record-adding-another-group", "the higher epoch added is of another group", swap(all, []borgrec.Entry{g0e}, []borgrec.Entry{g1other}), "rotation")
	mut := func(by Party, f func(o *borgrec.Org)) *transaction.Transaction {
		o := next(parentTx, parent, by)
		f(o)
		return g.reg(stepTx(parentTx, parent, o, UnlockSigners, 0, by))
	}
	drop := func(o *borgrec.Org) {
		var kept []borgrec.Signer
		for _, s := range o.Signers {
			if !bytes.Equal(s.Key, none.Pub()) {
				kept = append(kept, s)
			}
		}
		o.Signers = kept
	}
	emit("drop-signer", "a signer that holds borg/drop/signer leaves another out", mut(all, drop), "ok")
	emit("drop-signer-without-permission", "", mut(narrow, drop), "authority")
	emit("drop-every-signer", "the lock becomes the no-signer form and the quorum 0", mut(all, func(o *borgrec.Org) { o.Signers, o.Quorum = nil, 0 }), "ok")
	emit("add-signer", "a step adds no signer", mut(all, func(o *borgrec.Org) {
		o.Signers = Signers(AllPerms, all, none, narrow, Devices[3])
	}), "step")
	emit("widen-permission", "a step changes no signer's permissions", mut(all, func(o *borgrec.Org) {
		for i := range o.Signers {
			if bytes.Equal(o.Signers[i].Key, none.Pub()) {
				o.Signers[i].Permissions = []string{borgrec.PermAdmitGrant}
			}
		}
	}), "step")
	emit("raise-quorum", "", mut(all, func(o *borgrec.Org) { o.Quorum = 2 }), "step")
	emit("change-name", "", mut(all, func(o *borgrec.Org) { o.Name = "Renamed" }), "step")
	emit("change-recovery", "", mut(all, func(o *borgrec.Org) { o.Recovery = Thief.Pub() }), "step")
	emit("change-root", "", mut(all, func(o *borgrec.Org) { o.Org = Thief.Pub() }), "step")
	emit("wrong-origin", "another organization's origin", mut(all, func(o *borgrec.Org) { o.Origin = borgrec.Outpoint(Label("elsewhere"), 0) }), "step")
	emit("wrong-seq", "", mut(all, func(o *borgrec.Org) { o.Seq = 5 }), "step")

	plainStep := next(parentTx, parent, all)
	plainStep.Sets[borgrec.SetIndex].Add = []borgrec.Entry{entry(borgrec.SetIndex, "p1", nil)}
	a := g.reg(stepTx(parentTx, parent, plainStep, UnlockSigners, 0, all))
	b := g.reg(stepTx(parentTx, parent, plainStep, UnlockSignersLong, 0, all))
	emit("unlock-canonical", "OP_0 <signature> OP_0", a, "ok")
	emit("unlock-re-encoded", "the same step with its signature pushed by OP_PUSHDATA1: the same outputs and record under another txid, and as well formed", b, "ok")
	g.check("a re-encoded unlock changes the txid and nothing else", txid(a) != txid(b) && bytes.Equal(*a.Outputs[0].LockingScript, *b.Outputs[0].LockingScript))
	emit("sighash-single", "a signature with sighash byte 0x43 does not sign the outputs", g.reg(stepTx(parentTx, parent, plainStep, UnlockSigners, 0x43, all)), "unlock")
	emit("signed-by-another-signer", "by names one signer; another signed", func() *transaction.Transaction {
		o := next(parentTx, parent, all)
		return g.reg(stepTx(parentTx, parent, o, UnlockSigners, 0, narrow))
	}(), "signature")
	anchored := next(parentTx, parent, all)
	withAnchor := stepTx(parentTx, parent, anchored, UnlockSigners, 0, all)
	extra := transaction.NewTransaction()
	extra.AddOutput(withAnchor.Outputs[0])
	extra.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.AnchorScript(Root.Pub()))})
	withAnchor = g.reg(finish(extra, []In{{Tx: parentTx, Vout: 0, Keys: []*ec.PrivateKey{all.Child(borgrec.KeyOrg)}, Unlock: UnlockSigners}}))
	emit("step-creates-anchor", "no step creates an anchor", withAnchor, "shape")

	// A quorum of 2.
	p2 := first(Root, tree, 0, Signers(AllPerms, all, none, narrow), 2)
	p2Tx := g.reg(firstTx(Root, tree, 0, p2))
	emit2 := func(name, note string, tx *transaction.Transaction, reason string) {
		_, err := borgrec.CheckStepTx(p2Tx, tx)
		g.add("step-v2", Case{Name: name, Note: note, Hex: map[string]string{"parent": TxHex(p2Tx), "step": TxHex(tx)},
			Expect: map[string]any{"verdict": g.want(name, err, reason), "txid": txid(tx)}})
	}
	o := next(p2Tx, p2, all, none)
	o.Sets[borgrec.SetIndex].Add = []borgrec.Entry{entry(borgrec.SetIndex, "p0", nil)}
	emit2("quorum-2", "two signers, each holding the permission", g.reg(stepTx(p2Tx, p2, o, UnlockSigners, 0, all, none)), "ok")
	emit2("quorum-2-other-pair-signed", "by names two signers; one of the signatures is a third signer's", g.reg(stepTx(p2Tx, p2, o, UnlockSigners, 0, all, narrow)), "unlock")
	one := next(p2Tx, p2, all)
	emit2("quorum-2-one-named", "by names fewer signers than the quorum", stepTx(p2Tx, p2, one, UnlockSigners, 0, all, none), "step")
}

func rollEntries(st borgrec.State) []string {
	var out []string
	for _, e := range st.Entries() {
		out = append(out, hx(e.Commitment[:]))
	}
	return out
}

func (g *gen) foldVectors() {
	tree := ChainTree(Root, 1, "fold")
	dev := Devices[0]
	m := NewMem()
	h := uint32(100)
	mine := func(tx *transaction.Transaction) *transaction.Transaction { h++; return m.Mine(g.reg(tx), h) }
	m.Mine(tree, h)
	f := borgrec.NewFolder(m)
	report := func(name, note string, tx *transaction.Transaction, wantResolved [4]bool, wantRoll int) *borgrec.Sets {
		st, ok := f.After(borgrec.Txid(tx))
		g.check(name+" folds", ok)
		if !ok {
			return nil
		}
		g.check(name+" resolved flags", st.Resolved == wantResolved)
		g.check(fmt.Sprintf("%s roll holds %d", name, wantRoll), len(st.State[borgrec.SetRoll]) == wantRoll)
		sets := map[string]any{}
		for k := borgrec.SetRoll; k <= borgrec.SetIndex; k++ {
			r := st.State[k].Root()
			sets[k.String()] = map[string]any{"resolved": st.Resolved[k], "count": len(st.State[k]), "root": hx(r[:])}
		}
		g.add("fold-v2", Case{Name: name, Note: note, Hex: map[string]string{"tx": TxHex(tx)},
			Expect: map[string]any{"txid": txid(tx), "sets": sets, "roll": rollEntries(st.State[borgrec.SetRoll])}})
		return st
	}
	yes := [4]bool{true, true, true, true}
	g1 := entry(borgrec.SetRoll, "g1", borgrec.RollQualifier(Root.Pub()))
	g2 := entry(borgrec.SetRoll, "g2", borgrec.RollQualifier(dev.Pub()))
	g3 := entry(borgrec.SetRoll, "g3", borgrec.RollQualifier(dev.Pub()))
	g4 := entry(borgrec.SetRoll, "g4", borgrec.RollQualifier(dev.Pub()))
	junk := entry(borgrec.SetRoll, "junk", borgrec.RollQualifier(dev.Pub()))
	pol := entry(borgrec.SetPolicy, "def", borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator"))

	o0 := first(Root, tree, 0, Signers(AllPerms, dev), 1)
	o0.Sets[borgrec.SetRoll], _ = Apply(borgrec.State{}, []borgrec.Entry{g1}, nil)
	t0 := mine(firstTx(Root, tree, 0, o0))
	s0 := report("first-token", "each set is its add list", t0, yes, 1)

	o1 := next(t0, o0, dev)
	o1.Sets = Keep(s0)
	o1.Sets[borgrec.SetRoll], _ = Apply(s0.State[borgrec.SetRoll], []borgrec.Entry{g2}, nil)
	t1 := mine(stepTx(t0, o0, o1, UnlockSigners, 0, dev))
	s1 := report("step-folds", "the lists reproduce the count and root", t1, yes, 2)

	o2 := next(t1, o1, dev)
	o2.Sets = Keep(s1)
	o2.Sets[borgrec.SetRoll], _ = Apply(s1.State[borgrec.SetRoll], []borgrec.Entry{g3}, nil)
	o2.Sets[borgrec.SetRoll].Root = Label("not the root")
	o2.Sets[borgrec.SetPolicy], _ = Apply(s1.State[borgrec.SetPolicy], []borgrec.Entry{pol}, nil)
	t2 := mine(stepTx(t1, o1, o2, UnlockSigners, 0, dev))
	s2 := report("step-does-not-fold-one-set", "the roll's declared root is not what the lists give, so the roll is unchanged; the policy set folds: each set is judged alone", t2, yes, 2)
	g.check("the policy set folded alone", s2 != nil && len(s2.State[borgrec.SetPolicy]) == 1)

	o3 := next(t2, o2, dev)
	o3.Sets = Keep(s2)
	wrong := borgrec.Entry{Commitment: g2.Commitment, Qualifier: borgrec.RollQualifier(Root.Pub())}
	o3.Sets[borgrec.SetRoll], _ = Apply(s2.State[borgrec.SetRoll], nil, []borgrec.Entry{wrong})
	t3 := mine(stepTx(t2, o2, o3, UnlockSigners, 0, dev))
	s3 := report("step-removes-under-another-qualifier", "the entry is held under another issuer, so nothing is removed", t3, yes, 2)

	// A root step whose lists reproduce its roots.
	r1o := rootNext(t3, o3, t3, borgrec.ByRoot)
	r1o.Sets = Keep(s3)
	r1o.Sets[borgrec.SetRoll], _ = Apply(s3.State[borgrec.SetRoll], []borgrec.Entry{g3}, nil)
	r1 := mine(rootStep(Root, Root.Child(borgrec.KeyOrg), t3, o3, t0, r1o))
	sr1 := report("root-token-resolved", "a root step: the state after its base, folded, is what it declares", r1, yes, 3)

	// Signer work after it: one good step, one of junk.
	o4 := next(r1, r1o, dev)
	o4.Sets = Keep(sr1)
	o4.Sets[borgrec.SetRoll], _ = Apply(sr1.State[borgrec.SetRoll], []borgrec.Entry{g4}, nil)
	t4 := mine(stepTx(r1, r1o, o4, UnlockSigners, 0, dev))
	s4 := report("good-step-before-junk", "", t4, yes, 4)
	o5 := next(t4, o4, dev)
	o5.Sets = Keep(s4)
	o5.Sets[borgrec.SetRoll], _ = Apply(s4.State[borgrec.SetRoll], []borgrec.Entry{junk}, nil)
	t5 := mine(stepTx(t4, o4, o5, UnlockSigners, 0, dev))
	report("junk-step", "", t5, yes, 5)

	// A resume from the latest root token whose base is the good step: the
	// junk step leaves the path and the good step's work is kept.
	r2o := rootNext(r1, r1o, t4, borgrec.ByRoot)
	r2o.Sets = Keep(s4)
	r2 := mine(resume(Root, Root.Child(borgrec.KeyOrg), r1, r2o))
	sr2 := report("resume-base-on-voided-token", "the resume's parent is the latest root token; its base is a step the resume itself leaves behind, whose state it keeps", r2, yes, 4)
	w := borgrec.Walk(m, borgrec.Txid(t0))
	g.check("the resume is the tip", w.Status == borgrec.StatusLive && w.Tip == borgrec.Txid(r2) && len(w.Spine) == 3)

	// A root token whose lists do not reach its declared root: unresolved
	// for that set only; the next root token mends it from a resolved base.
	r3o := rootNext(r2, r2o, r2, borgrec.ByRoot)
	r3o.Sets = Keep(sr2)
	r3o.Sets[borgrec.SetRoll].Root = Label("a root nothing hashes to")
	r3 := mine(rootStep(Root, Root.Child(borgrec.KeyOrg), r2, r2o, r2, r3o))
	report("root-token-unresolved", "the roll's declared root is not the fold from its base: the roll is unresolved, the other sets are not", r3, [4]bool{false, true, true, true}, 0)
	r4o := rootNext(r3, r3o, r2, borgrec.ByRoot)
	r4o.Sets = Keep(sr2)
	r4 := mine(rootStep(Root, Root.Child(borgrec.KeyOrg), r3, r3o, r3, r4o))
	report("root-token-mends", "a later root token whose base is a token with a resolved roll, and whose fold matches", r4, yes, 4)
}

func (g *gen) spineVectors() {
	tree := ChainTree(Root, 2, "spine")
	dev := Devices[0]
	base := NewMem()
	base.Mine(tree, 100)
	o0 := first(Root, tree, 0, Signers(AllPerms, dev), 1)
	t0 := base.Mine(g.reg(firstTx(Root, tree, 0, o0)), 101)
	o1 := next(t0, o0, dev)
	o1.Sets[borgrec.SetIndex], _ = Apply(borgrec.State{}, []borgrec.Entry{entry(borgrec.SetIndex, "p0", nil)}, nil)
	t1 := base.Mine(g.reg(stepTx(t0, o0, o1, UnlockSigners, 0, dev)), 102)
	emit := func(name, note string, m *Mem, txs []*transaction.Transaction, check func(w *borgrec.Walked) bool) *borgrec.Walked {
		w := borgrec.Walk(m, borgrec.Txid(t0))
		g.check(name, check(w))
		hexes := map[string]string{}
		for i, tx := range txs {
			_, h, _ := m.Tx(borgrec.Txid(tx))
			hexes[fmt.Sprintf("tx%d@%d", i, h)] = TxHex(tx)
		}
		e := walkExpect(w)
		e["first"] = txid(t0)
		g.add("spine-v2", Case{Name: name, Note: note, Hex: hexes, Expect: e})
		return w
	}
	emit("steps", "a first token and one step", base, []*transaction.Transaction{t0, t1}, func(w *borgrec.Walked) bool {
		return w.Status == borgrec.StatusLive && w.Tip == borgrec.Txid(t1) && len(w.Spine) == 1 && len(w.Steps) == 1
	})

	// A root step.
	m := base.Clone()
	ro := rootNext(t1, o1, t1, borgrec.ByRoot)
	rs := m.Mine(g.reg(rootStep(Root, Root.Child(borgrec.KeyOrg), t1, o1, t0, ro)), 103)
	_, isResume, err := borgrec.CheckRootTx(t1, t0, rs)
	g.want("root step", err, "ok")
	g.check("a root step is not a resume", !isResume)
	emit("root-step", "the root spends the tip's token output and the current anchor", m, []*transaction.Transaction{t0, t1, rs}, func(w *borgrec.Walked) bool {
		return w.Status == borgrec.StatusLive && w.Tip == borgrec.Txid(rs) && len(w.Spine) == 2 && len(w.Steps) == 0
	})

	// A resume: the step leaves the path.
	m = base.Clone()
	uo := rootNext(t0, o0, t0, borgrec.ByRoot)
	uo.Signers, uo.Quorum = nil, 0
	ru := m.Mine(g.reg(resume(Root, Root.Child(borgrec.KeyOrg), t0, uo)), 103)
	_, isResume, err = borgrec.CheckRootTx(t0, t0, ru)
	g.want("resume", err, "ok")
	g.check("a resume spends the anchor only", isResume)
	emit("resume", "the root spends the current anchor only; its parent is the latest root token and the step after that token is void. The new lock names no signer", m, []*transaction.Transaction{t0, t1, ru}, func(w *borgrec.Walked) bool {
		return w.Status == borgrec.StatusLive && w.Tip == borgrec.Txid(ru) && len(w.Spine) == 2
	})

	// A halt: the tip's token output spent by something that is not a token.
	m = base.Clone()
	junk := transaction.NewTransaction()
	junk.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.FundingScript(dev.Pub()))})
	junk = m.Mine(g.reg(finish(junk, []In{{Tx: t1, Vout: 0, Keys: []*ec.PrivateKey{dev.Child(borgrec.KeyOrg)}, Unlock: UnlockSigners}})), 103)
	emit("halted", "a signer spends the tip's token output to something that is not a token: the state after the tip stays in force, shown as halted", m, []*transaction.Transaction{t0, t1, junk}, func(w *borgrec.Walked) bool {
		return w.Status == borgrec.StatusHalted && w.Tip == borgrec.Txid(t1)
	})
	// The root resumes past the halt.
	ho := rootNext(t0, o0, t1, borgrec.ByRoot)
	ho.Sets = o1.Sets
	ho.Sets[borgrec.SetIndex].Add = nil
	hr := m.Mine(g.reg(resume(Root, Root.Child(borgrec.KeyOrg), t0, ho)), 104)
	emit("resume-past-a-halt", "the resume's base is the halted tip, so its state is kept", m, []*transaction.Transaction{t0, t1, junk, hr}, func(w *borgrec.Walked) bool {
		st, ok := borgrec.NewFolder(m).After(w.Tip)
		return w.Status == borgrec.StatusLive && w.Tip == borgrec.Txid(hr) && ok && st.Resolved[borgrec.SetIndex] && len(st.State[borgrec.SetIndex]) == 1
	})

	// A handover: the old root signs the inputs, the new key the fields.
	m = base.Clone()
	no := rootNext(t1, o1, t1, borgrec.ByRoot)
	no.Org = NewRoot.Pub()
	hand := m.Mine(g.reg(rootStep(Root, NewRoot.Child(borgrec.KeyOrg), t1, o1, t0, no)), 103)
	_, _, err = borgrec.CheckRootTx(t1, t0, hand)
	g.want("handover", err, "ok")
	wrongField := rootStep(Root, Root.Child(borgrec.KeyOrg), t1, o1, t0, no)
	_, _, err = borgrec.CheckRootTx(t1, t0, wrongField)
	g.want("handover signed in the field by the old key", err, "signature")
	emit("handover", "a root step whose org is a new key: the old root signs both inputs, the new key signs the fields, and the new anchor is the new key's", m, []*transaction.Transaction{t0, t1, hand}, func(w *borgrec.Walked) bool {
		return w.Status == borgrec.StatusLive && w.Tip == borgrec.Txid(hand) && bytes.Equal(w.TipOrg.Org, NewRoot.Pub())
	})
	// After it the new root acts and the old one cannot.
	n2 := rootNext(hand, no, hand, borgrec.ByRoot)
	after := m.Mine(g.reg(rootStep(NewRoot, NewRoot.Child(borgrec.KeyOrg), hand, no, hand, n2)), 104)
	emit("after-handover", "the new root's own root step", m, []*transaction.Transaction{t0, t1, hand, after}, func(w *borgrec.Walked) bool {
		return w.Tip == borgrec.Txid(after) && len(w.Spine) == 3
	})

	// An anchor of another chain under the same key.
	b0o := first(Root, tree, 1, nil, 0)
	b0 := g.reg(firstTx(Root, tree, 1, b0o))
	xo := rootNext(t1, o1, t1, borgrec.ByRoot)
	cross := g.reg(rootStep(Root, Root.Child(borgrec.KeyOrg), t1, o1, b0, xo))
	_, _, err = borgrec.CheckRootTx(t1, b0, cross)
	g.add("spine-v2", Case{Name: "anchor-of-another-chain", Note: "a root token that spends the anchor of another chain under the same root key: refused from bytes, because the anchor's origin is not the parent's",
		Hex:    map[string]string{"parent": TxHex(t1), "anchorTx": TxHex(b0), "tx": TxHex(cross)},
		Expect: map[string]any{"verdict": g.want("anchor of another chain", err, "step")}})
}

func (g *gen) recoveryVectors() {
	tree := ChainTree(Root, 2, "recovery")
	dev := Devices[0]
	o0 := first(Root, tree, 0, Signers(AllPerms, dev), 1)
	t0 := g.reg(firstTx(Root, tree, 0, o0))
	// N: a root token by whoever holds the root key (here a thief), which
	// replaces the recovery key. X: the recovery key's token on the first
	// token's recovery anchor, naming a new root.
	no := rootNext(t0, o0, t0, borgrec.ByRoot)
	no.Recovery = Thief.Pub()
	n := g.reg(rootStep(Root, Root.Child(borgrec.KeyOrg), t0, o0, t0, no))
	xo := rootNext(t0, o0, t0, borgrec.ByRecovery)
	xo.Org = NewRoot.Pub()
	x := g.reg(recoveryTx(Recovery, t0, xo))
	_, err := borgrec.CheckRecoveryTx(t0, x)
	g.want("recovery token", err, "ok")
	forged := recoveryTx(Thief, t0, xo)
	_, err = borgrec.CheckRecoveryTx(t0, forged)
	g.want("a recovery token under another key", err, "signature")

	const nAt = 2000
	walk := func(xAt, tip uint32) (*Mem, *borgrec.Walked) {
		m := NewMem()
		m.Mine(tree, 100)
		m.Mine(t0, 101)
		m.Mine(n, nAt)
		m.Mine(x, xAt)
		m.TipAt = tip
		return m, borgrec.Walk(m, borgrec.Txid(t0))
	}
	for _, c := range []struct {
		name, note string
		xAt, tip   uint32
		tipTx      *transaction.Transaction
		status     string
	}{
		{"window-1007", "the recovery token is mined 1,007 blocks after the root token it competes with: the spine goes to the recovery token and the root token is void", nAt + 1007, nAt + 1007 + 5, x, borgrec.StatusLive},
		{"window-1008", "1,008 blocks after: the spine goes to the root token and the recovery token is void", nAt + 1008, nAt + 1008 + 5, n, borgrec.StatusLive},
		{"window-1009", "1,009 blocks after: the root token", nAt + 1009, nAt + 1009 + 5, n, borgrec.StatusLive},
		{"winning-token-not-yet-deep", "a recovery token that would win, 2 blocks deep: a reader waits, unverified, until it is 6 deep", nAt + 1007, nAt + 1007 + 1, nil, borgrec.StatusUnverified},
		{"reorganized-over-the-boundary", "the same token after a one-block reorganization puts it at 1,008: it now loses, and near the boundary a reader waits for 6 blocks before it says so", nAt + 1008, nAt + 1008 + 1, nil, borgrec.StatusUnverified},
		{"plainly-losing-token", "a recovery token mined long after the window: ignored at once, however shallow", nAt + 5000, nAt + 5000, n, borgrec.StatusLive},
		{"recovery-before-the-root-token", "a recovery token mined before the root token it competes with wins", nAt - 10, nAt + 20, x, borgrec.StatusLive},
	} {
		_, w := walk(c.xAt, c.tip)
		ok := w.Status == c.status && (c.tipTx == nil || w.Tip == borgrec.Txid(c.tipTx))
		g.check(c.name, ok)
		g.add("recovery-v2", Case{Name: c.name, Note: c.note,
			Hex:    map[string]string{"first": TxHex(t0), "rootToken": TxHex(n), "recoveryToken": TxHex(x)},
			Expect: map[string]any{"heights": map[string]uint32{"first": 101, "rootToken": nAt, "recoveryToken": c.xAt, "tip": c.tip}, "walk": walkExpect(w)}})
	}
	for _, c := range []struct{ n, x uint32 }{{nAt, nAt + 1007}, {nAt, nAt + 1008}} {
		g.check("choose", (borgrec.Choose(true, c.n, true, c.x) == borgrec.WinRecovery) == (c.x-c.n < borgrec.RecoveryWindow))
	}
	g.check("final only 1,008 above the successor", !borgrec.Final(nAt, nAt+1007) && borgrec.Final(nAt, nAt+1008))
	g.check("fresh within 3 blocks", borgrec.Fresh(97, 100) && !borgrec.Fresh(96, 100) && !borgrec.Fresh(101, 100))

	// Descent: a reader that held a tip under the root token N accepts the
	// walk that follows the recovery token, and no walk of another chain.
	held := func() *borgrec.Walked {
		m := NewMem()
		m.Mine(tree, 100)
		m.Mine(t0, 101)
		m.Mine(n, nAt)
		m.TipAt = nAt + 10
		return borgrec.Walk(m, borgrec.Txid(t0))
	}()
	_, recovered := walk(nAt+500, nAt+600)
	b0o := first(Root, tree, 1, nil, 0)
	b0 := g.reg(firstTx(Root, tree, 1, b0o))
	mb := NewMem()
	mb.Mine(tree, 100)
	mb.Mine(b0, 101)
	otherChain := borgrec.Walk(mb, borgrec.Txid(b0))
	g.check("descent", held.Tip == borgrec.Txid(n) && recovered.Tip == borgrec.Txid(x) &&
		borgrec.Descends(held, recovered) && !borgrec.Descends(held, otherChain))
	g.add("recovery-v2", Case{Name: "descent-from-a-voided-root-token", Note: "a reader holds a tip under the root token; the recovery token then voids it. The reader walks again and accepts the new tip, because the first token is on both spines; it does not accept a walk of another chain under the same key",
		Hex: map[string]string{"first": TxHex(t0), "rootToken": TxHex(n), "recoveryToken": TxHex(x), "otherChainFirst": TxHex(b0)},
		Expect: map[string]any{
			"heldHeights":      map[string]uint32{"first": 101, "rootToken": nAt, "tip": nAt + 10},
			"recoveredHeights": map[string]uint32{"first": 101, "rootToken": nAt, "recoveryToken": nAt + 500, "tip": nAt + 600},
			"otherHeights":     map[string]uint32{"otherChainFirst": 101, "tip": 101},
			"held":             walkExpect(held), "recovered": walkExpect(recovered), "acceptsRecovered": true, "acceptsOtherChain": false}})

	// Recover to self: the recovery key is exposed. Root tokens at 101,
	// 3000, 3900 and 4000; at 4100 the oldest root token under 1,008 blocks
	// old is the one at 3900, so the owner recovers on the anchor of the one
	// before it (3000), naming its own root and a new recovery key, with
	// base at the current tip.
	m := NewMem()
	m.Mine(tree, 100)
	m.Mine(t0, 101)
	prevTx, prevO := t0, o0
	var spine []*transaction.Transaction
	for _, at := range []uint32{3000, 3900, 4000} {
		ro := rootNext(prevTx, prevO, prevTx, borgrec.ByRoot)
		rt := m.Mine(g.reg(rootStep(Root, Root.Child(borgrec.KeyOrg), prevTx, prevO, prevTx, ro)), at)
		spine = append(spine, rt)
		prevTx, prevO = rt, ro
	}
	r1 := spine[0]
	r1o, _ := borgrec.ReadToken(r1)
	so := rootNext(r1, r1o.Org, prevTx, borgrec.ByRecovery)
	so.Recovery = NewRoot.Pub()
	self := m.Mine(g.reg(recoveryTx(Recovery, r1, so)), 4101)
	// The exposed key's holder then spends the first token's recovery
	// anchor: its root token successor is 1,101 blocks older, so it loses.
	lo := rootNext(t0, o0, t0, borgrec.ByRecovery)
	lo.Org = Thief.Pub()
	late := m.Mine(g.reg(recoveryTx(Recovery, t0, lo)), 4102)
	m.TipAt = 4110
	w := borgrec.Walk(m, borgrec.Txid(t0))
	st, ok := borgrec.NewFolder(m).After(w.Tip)
	g.check("recover to self", w.Status == borgrec.StatusLive && w.Tip == borgrec.Txid(self) && len(w.Spine) == 3 &&
		bytes.Equal(w.TipOrg.Recovery, NewRoot.Pub()) && ok && st.Resolved == [4]bool{true, true, true, true})
	g.add("recovery-v2", Case{Name: "recover-to-self", Note: "the owner uses an exposed recovery key first: a recovery token on the earliest recovery anchor still in its window, naming its own root and a new recovery key, with base at the current tip. The two younger root tokens are replaced by it. The old key's later token on the first token's recovery anchor loses at once: its competitor is over 1,008 blocks older",
		Hex: map[string]string{"first@101": TxHex(t0), "root@3000": TxHex(spine[0]), "root@3900": TxHex(spine[1]), "root@4000": TxHex(spine[2]),
			"recoverToSelf@4101": TxHex(self), "deadKey@4102": TxHex(late)},
		Expect: map[string]any{"heights": map[string]uint32{"tip": 4110}, "walk": walkExpect(w)}})
}

func (g *gen) originVectors() {
	tree := ChainTree(Root, 2, "origin")
	dev := Devices[0]
	ao := first(Root, tree, 0, Signers(AllPerms, dev), 1)
	bo := first(Root, tree, 1, Signers(AllPerms, dev), 1)
	a := g.reg(firstTx(Root, tree, 0, ao))
	b := g.reg(firstTx(Root, tree, 1, bo))
	_, errA := borgrec.CheckFirstTx(a)
	_, errB := borgrec.CheckFirstTx(b)
	g.check("two origins", ao.Origin != bo.Origin)
	g.add("origin-v2", Case{Name: "two-chains-under-one-key", Note: "the same root key mints two first tokens in one hall; each spends its own outpoint, so each is its own organization",
		Hex:    map[string]string{"a": TxHex(a), "b": TxHex(b), "originA": hx(ao.Origin[:]), "originB": hx(bo.Origin[:])},
		Expect: map[string]any{"a": g.want("chain a", errA, "ok"), "b": g.want("chain b", errB, "ok")}})
	// A step of chain a built on chain b's first token carries a's origin.
	so := next(b, bo, dev)
	so.Origin = ao.Origin
	s := g.reg(stepTx(b, bo, so, UnlockSigners, 0, dev))
	_, err := borgrec.CheckStepTx(b, s)
	g.add("origin-v2", Case{Name: "step-across-chains", Note: "a token that spends chain b's token output and names chain a's origin is no token of either",
		Hex: map[string]string{"parent": TxHex(b), "step": TxHex(s)}, Expect: map[string]any{"verdict": g.want("step across chains", err, "step")}})
	// A first token whose origin is not the outpoint its first input spends.
	wo := first(Root, tree, 0, nil, 0)
	wo.Origin = bo.Origin
	wt := firstTx(Root, tree, 0, wo)
	_, err = borgrec.CheckFirstTx(wt)
	g.add("origin-v2", Case{Name: "origin-not-the-first-input", Note: "the origin a first token writes is the outpoint its first input spends, and nothing else",
		Hex: map[string]string{"tx": TxHex(wt)}, Expect: map[string]any{"verdict": g.want("wrong origin", err, "chain")}})
	_ = script.Op0
}
