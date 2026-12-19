package vectors2

import (
	"fmt"
	"strings"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/borg/borgrec"
)

// clauseVectors holds one refused (or admitted) case for each clause of the
// token rules that the families above reach only through another clause.
func (g *gen) clauseVectors() {
	tree := ChainTree(Root, 3, "clauses")
	dev, second := Devices[0], Devices[1]
	orgKey := func(p Party) *ec.PrivateKey { return p.Child(borgrec.KeyOrg) }
	anchorIn := func(p Party, tx *transaction.Transaction, u Unlock) In {
		return In{Tx: tx, Vout: borgrec.VoutAnchor, Keys: []*ec.PrivateKey{p.Child(borgrec.KeyAnchor)}, Unlock: u}
	}
	tokenIn := func(p Party, tx *transaction.Transaction, parent *borgrec.Org, u Unlock) In {
		if u == nil {
			u = rootUnlock(parent)
		}
		return In{Tx: tx, Vout: borgrec.VoutToken, Keys: []*ec.PrivateKey{orgKey(p)}, Unlock: u}
	}

	o0 := first(Root, tree, 0, Signers(AllPerms, dev, second), 1)
	t0 := g.reg(firstTx(Root, tree, 0, o0))
	o1 := next(t0, o0, dev)
	t1 := g.reg(stepTx(t0, o0, o1, UnlockSigners, 0, dev))
	r2o := rootNext(t1, o1, t1, borgrec.ByRoot)
	r2 := g.reg(rootStep(Root, orgKey(Root), t1, o1, t0, r2o))
	h3o := rootNext(r2, r2o, r2, borgrec.ByRoot)
	h3o.Org = NewRoot.Pub()
	h3 := g.reg(rootStep(Root, orgKey(NewRoot), r2, r2o, r2, h3o))
	o4 := next(h3, h3o, dev)
	t4 := g.reg(stepTx(h3, h3o, o4, UnlockSigners, 0, dev))

	// Steps.
	step := func(name, note string, tx *transaction.Transaction, reason string) {
		_, err := borgrec.CheckStepTx(t0, tx)
		if reason == "ok" {
			g.reg(tx)
		}
		g.add("step-v2", Case{Name: name, Note: note, Hex: map[string]string{"parent": TxHex(t0), "step": TxHex(tx)},
			Expect: map[string]any{"verdict": g.want(name, err, reason), "txid": txid(tx)}})
	}
	plain := func(mut func(o *borgrec.Org)) *borgrec.Org {
		o := next(t0, o0, dev)
		if mut != nil {
			mut(o)
		}
		return o
	}
	devIn := func(u Unlock, keys ...Party) In {
		in := In{Tx: t0, Vout: borgrec.VoutToken, Unlock: u}
		for _, k := range keys {
			in.Keys = append(in.Keys, orgKey(k))
		}
		return in
	}
	step("unlock-with-the-signature-twice", "the signature pushed once more before the unlock: the lock does not read the push, the spend is mined, and the step is as well formed as without it",
		Token(plain(nil), orgKey(dev), devIn(Before(SameSig, UnlockSigners), dev)), "ok")
	step("unlock-with-a-push-of-another-sighash", "a push shaped like a signature with sighash byte 0x01 before the unlock: ignored, as every push is that is not a 0x41 signature of a key by names",
		Token(plain(nil), orgKey(dev), devIn(Before(OtherSigHash, UnlockSigners), dev)), "ok")
	step("input-signed-by-another-signer", "quorum 1: by names one signer, whose field signature it carries; the input is signed by another signer of the lock. The script accepts the spend and the step is not well formed",
		Token(plain(nil), orgKey(dev), devIn(UnlockSigners, second)), "unlock")
	step("signature-under-sighash-byte-0x01", "the signer's signature of this spend, pushed with sighash byte 0x01: only a signature that ends in 0x41 is read",
		Token(plain(nil), orgKey(dev), devIn(func(sigs [][]byte) []byte { return UnlockSigners([][]byte{OtherSigHash(sigs)}) }, dev)), "unlock")
	step("by-names-a-position-with-no-signer", "by is [5] and the parent has two signers",
		Token(plain(func(o *borgrec.Org) { o.By = []uint64{5} }), orgKey(dev), devIn(UnlockSigners, dev)), "step")
	step("change-opaque", "", Token(plain(func(o *borgrec.Org) { o.Opaque = true }), orgKey(dev), devIn(UnlockSigners, dev)), "step")
	step("change-hall", "", Token(plain(func(o *borgrec.Org) { o.Hall = "another_hall_qmzkvtwrxp" }), orgKey(dev), devIn(UnlockSigners, dev)), "step")
	step("token-output-of-2-satoshis", "", TokenWith(plain(nil), orgKey(dev), func(tx *transaction.Transaction) { tx.Outputs[0].Satoshis = 2 }, devIn(UnlockSigners, dev)), "shape")

	// Record keys above 17: kept by a step, added only by the root.
	ox := first(Root, tree, 2, Signers(AllPerms, dev, second), 1)
	ox.Extra = cbor.Map{{Key: uint64(18), Val: []byte("a later version's field")}}
	tx0 := g.reg(firstTx(Root, tree, 2, ox))
	unknown := func(name, note string, parentTx *transaction.Transaction, parent *borgrec.Org, extra cbor.Map, reason string) {
		o := next(parentTx, parent, dev)
		o.Extra = extra
		tx := Token(o, orgKey(dev), In{Tx: parentTx, Vout: borgrec.VoutToken, Keys: []*ec.PrivateKey{orgKey(dev)}, Unlock: UnlockSigners})
		_, err := borgrec.CheckStepTx(parentTx, tx)
		if reason == "ok" {
			g.reg(tx)
		}
		g.add("step-v2", Case{Name: name, Note: note, Hex: map[string]string{"parent": TxHex(parentTx), "step": TxHex(tx)},
			Expect: map[string]any{"verdict": g.want(name, err, reason), "txid": txid(tx)}})
	}
	unknown("add-a-record-key-above-17", "a signer writes key 18 the parent does not have: only the root adds a key this version does not define", t0, o0, ox.Extra, "step")
	unknown("keep-a-record-key-above-17", "the parent's key 18, kept byte for byte", tx0, ox, ox.Extra, "ok")
	unknown("drop-a-record-key-above-17", "", tx0, ox, nil, "step")
	unknown("change-a-record-key-above-17", "", tx0, ox, cbor.Map{{Key: uint64(18), Val: []byte("another value")}}, "step")

	// Root tokens from bytes.
	root := func(name, note string, parentTx, anchorTx, tx *transaction.Transaction, reason string, wantResume bool) {
		_, isResume, err := borgrec.CheckRootTx(parentTx, anchorTx, tx)
		if reason == "ok" {
			g.reg(tx)
			g.check(name+" resume", isResume == wantResume)
		}
		g.add("spine-v2", Case{Name: name, Note: note, Hex: map[string]string{"parent": TxHex(parentTx), "anchorTx": TxHex(anchorTx), "tx": TxHex(tx)},
			Expect: map[string]any{"verdict": g.want(name, err, reason)}})
	}
	onR2 := func(mut func(o *borgrec.Org)) *borgrec.Org {
		o := rootNext(r2, r2o, r2, borgrec.ByRoot)
		if mut != nil {
			mut(o)
		}
		return o
	}
	rs := func(o *borgrec.Org, mut func(tx *transaction.Transaction)) *transaction.Transaction {
		return TokenWith(o, orgKey(Root), mut, tokenIn(Root, r2, r2o, nil), anchorIn(Root, r2, UnlockOne))
	}
	root("root-step-unlocks-with-extra-pushes", "the token output's unlock carries its signature twice and the anchor's a push of another sighash",
		r2, r2, Token(onR2(nil), orgKey(Root), tokenIn(Root, r2, r2o, Before(SameSig, rootUnlock(r2o))), anchorIn(Root, r2, Before(OtherSigHash, UnlockOne))), "ok", false)
	root("resume-unlocks-with-an-extra-push", "", r2, r2, Token(onR2(nil), orgKey(Root), anchorIn(Root, r2, Before(SameSig, UnlockOne))), "ok", true)
	root("resume-on-an-older-anchor", "a resume names the latest root token as its parent and spends the first token's anchor: a resume spends its parent's anchor",
		r2, t0, Token(onR2(nil), orgKey(Root), anchorIn(Root, t0, UnlockOne)), "step", true)
	root("resume-whose-parent-is-a-step", "", t1, t0, Token(rootNext(t1, o1, t1, borgrec.ByRoot), orgKey(Root), anchorIn(Root, t0, UnlockOne)), "step", true)
	root("root-token-with-another-prev", "", r2, r2, rs(onR2(func(o *borgrec.Org) { o.Prev = borgrec.Txid(t1) }), nil), "step", false)
	root("root-token-skips-a-seq", "", r2, r2, rs(onR2(func(o *borgrec.Org) { o.Seq++ }), nil), "step", false)
	root("anchor-above-the-parent", "the anchor spent is that of a root token at a seq higher than the parent's",
		t1, r2, Token(rootNext(t1, o1, t1, borgrec.ByRoot), orgKey(Root), tokenIn(Root, t1, o1, nil), anchorIn(Root, r2, UnlockOne)), "step", false)
	root("anchor-under-another-root-key", "after a handover, a root token of the new key spends an anchor of the old key's",
		t4, t0, Token(rootNext(t4, o4, t4, borgrec.ByRoot), orgKey(NewRoot), tokenIn(NewRoot, t4, o4, nil), anchorIn(Root, t0, UnlockOne)), "step", false)
	anchorOut := func(p Party, sats uint64) *transaction.TransactionOutput {
		return &transaction.TransactionOutput{Satoshis: sats, LockingScript: mustScript(borgrec.AnchorScript(p.Pub()))}
	}
	recOut := func() *transaction.TransactionOutput {
		return &transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.RecoveryScript(Recovery.Pub()))}
	}
	// A signer can write the root's anchor script into a step; the step is
	// then not well formed, and the output is not an anchor of the chain.
	withAnchor := g.reg(TokenWith(next(t0, o0, dev), orgKey(dev), func(tx *transaction.Transaction) { tx.AddOutput(anchorOut(Root, 1)) }, devIn(UnlockSigners, dev)))
	root("anchor-on-a-step", "the output spent as an anchor has the anchor's script and is the second output of a token that is not a root token",
		r2, withAnchor, Token(onR2(nil), orgKey(Root), tokenIn(Root, r2, r2o, nil), anchorIn(Root, withAnchor, UnlockOne)), "step", false)
	root("two-anchors", "", r2, r2, rs(onR2(nil), func(tx *transaction.Transaction) { tx.AddOutput(anchorOut(Root, 1)) }), "lock", false)
	root("anchor-of-2-satoshis", "", r2, r2, rs(onR2(nil), func(tx *transaction.Transaction) { tx.Outputs[1] = anchorOut(Root, 2) }), "lock", false)
	root("two-recovery-anchors", "", r2, r2, rs(onR2(nil), func(tx *transaction.Transaction) { tx.AddOutput(recOut()) }), "lock", false)
	root("no-recovery-anchor-with-a-recovery-key", "", r2, r2, rs(onR2(nil), func(tx *transaction.Transaction) { tx.Outputs = tx.Outputs[:2] }), "lock", false)
	root("recovery-anchor-without-a-recovery-key", "", r2, r2, rs(onR2(func(o *borgrec.Org) { o.Recovery = nil }), func(tx *transaction.Transaction) { tx.AddOutput(recOut()) }), "lock", false)
	root("root-step-ok", "the same root step with nothing bent", r2, r2, rs(onR2(nil), nil), "ok", false)

	// Walks.
	type at struct {
		tx       *transaction.Transaction
		h        uint32
		withheld bool
	}
	walk := func(file, name, note string, check func(w *borgrec.Walked) bool, txs ...at) {
		m := NewMem()
		m.Mine(tree, 100)
		hexes := map[string]string{}
		for i, a := range txs {
			m.Mine(a.tx, a.h)
			key := fmt.Sprintf("tx%d@%d", i, a.h)
			if a.withheld {
				key = "withheld:" + key
			}
			hexes[key] = TxHex(a.tx)
		}
		for _, a := range txs {
			if a.withheld {
				m.Hide(borgrec.Txid(a.tx))
			}
		}
		w := borgrec.Walk(m, borgrec.Txid(t0))
		g.check(name, check(w))
		e := walkExpect(w)
		e["first"] = txid(t0)
		g.add(file, Case{Name: name, Note: note, Hex: hexes, Expect: e})
	}
	unverified := func(w *borgrec.Walked) bool { return w.Status == borgrec.StatusUnverified }
	resumeTx := g.reg(resume(Root, orgKey(Root), t0, rootNext(t0, o0, t0, borgrec.ByRoot)))
	walk("spine-v2", "withheld-resume", "the view says the first token's anchor is spent and does not have the spender: the reader has no answer, and does not take the step it can see for the tip", unverified,
		at{t0, 101, false}, at{t1, 102, false}, at{resumeTx, 103, true})
	walk("spine-v2", "withheld-parent-of-a-root-step", "the root token that spends the anchor is held and its parent is not", unverified,
		at{t0, 101, false}, at{t1, 102, true}, at{r2, 103, false})
	walk("spine-v2", "root-step-on-a-parent-the-view-lacks", "the view has the root token that spends the anchor and knows nothing of the step it names as its parent, not even that the first token's output is spent: whether the root token is on the spine cannot be told, so there is no answer", unverified,
		at{t0, 101, false}, at{r2, 103, false})
	bad := next(t0, o0, dev)
	bad.Name = "Renamed"
	badTx := g.reg(stepTx(t0, o0, bad, UnlockSigners, 0, dev))
	onBad := g.reg(Token(rootNext(badTx, bad, badTx, borgrec.ByRoot), orgKey(Root), tokenIn(Root, badTx, bad, nil), anchorIn(Root, t0, UnlockOne)))
	_, _, err := borgrec.CheckRootTx(badTx, t0, onBad)
	g.want("a root step on a malformed step, from bytes", err, "ok")
	walk("spine-v2", "root-step-on-a-malformed-step", "a signer spends the first token's output to a token that is not a well-formed step, and a root step names that token as its parent. The root step's parent does not follow the latest root token through well-formed steps, so it is not on the spine: the chain is halted at the first token and its anchor is spent. A resume is no longer possible; a recovery token is",
		func(w *borgrec.Walked) bool {
			return w.Status == borgrec.StatusHalted && w.Tip == borgrec.Txid(t0) && len(w.Spine) == 1
		},
		at{t0, 101, false}, at{badTx, 102, false}, at{onBad, 103, false})

	// Recovery tokens from bytes.
	rec := func(name, note string, pTx *transaction.Transaction, o *borgrec.Org, vout uint32, reason string) *transaction.Transaction {
		k := Recovery.Child(borgrec.KeyRecover)
		tx := Token(o, k, In{Tx: pTx, Vout: vout, Keys: []*ec.PrivateKey{k}, Unlock: UnlockOne})
		_, err := borgrec.CheckRecoveryTx(pTx, tx)
		if reason == "ok" {
			g.reg(tx)
		}
		g.add("recovery-v2", Case{Name: name, Note: note, Hex: map[string]string{"p": TxHex(pTx), "tx": TxHex(tx)},
			Expect: map[string]any{"verdict": g.want(name, err, reason)}})
		return tx
	}
	onP := func(mut func(o *borgrec.Org)) *borgrec.Org {
		o := rootNext(r2, r2o, r2, borgrec.ByRecovery)
		o.Org = NewRoot.Pub()
		if mut != nil {
			mut(o)
		}
		return o
	}
	x := rec("recovery-token-ok", "from the token and the transaction of the root token whose recovery anchor it spends", r2, onP(nil), borgrec.VoutRecovery, "ok")
	rec("recovery-token-with-another-prev", "", r2, onP(func(o *borgrec.Org) { o.Prev = borgrec.Txid(t0) }), borgrec.VoutRecovery, "step")
	rec("recovery-token-of-another-hall", "", r2, onP(func(o *borgrec.Org) { o.Hall = "another_hall_qmzkvtwrxp" }), borgrec.VoutRecovery, "step")
	rec("recovery-token-of-another-origin", "", r2, onP(func(o *borgrec.Org) { o.Origin = borgrec.Outpoint(borgrec.Txid(tree), 1) }), borgrec.VoutRecovery, "step")
	stepWithOutput := g.reg(TokenWith(next(t0, o0, dev), orgKey(dev), func(tx *transaction.Transaction) {
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.FundingScript(dev.Pub()))})
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.FundingScript(Recovery.Pub()))})
	}, devIn(UnlockSigners, dev)))
	sO, _ := borgrec.ReadToken(stepWithOutput)
	onStep := rootNext(stepWithOutput, sO.Org, stepWithOutput, borgrec.ByRecovery)
	rec("recovery-token-on-a-step", "the token named as the root token is a step: only a root token has a recovery anchor", stepWithOutput, onStep, 2, "step")
	noKey := first(Root, tree, 1, nil, 0)
	noKey.Recovery = nil
	noKeyTx := g.reg(TokenWith(noKey, orgKey(Root), func(tx *transaction.Transaction) {
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.FundingScript(Recovery.Pub()))})
	}, In{Tx: tree, Vout: 1, Keys: []*ec.PrivateKey{Root.Child(borgrec.KeyChain)}, Unlock: UnlockOne}))
	rec("recovery-token-on-a-root-token-without-a-recovery-key", "", noKeyTx, rootNext(noKeyTx, noKey, noKeyTx, borgrec.ByRecovery), 2, "step")
	walk("recovery-v2", "withheld-recovery-token", "the view says the latest root token's recovery anchor is spent and does not have the spender", unverified,
		at{t0, 101, false}, at{t1, 102, false}, at{r2, 103, false}, at{x, 104, true})

	// The first token.
	_, err = borgrec.CheckFirstTx(t0)
	tok, _ := borgrec.ReadToken(t0)
	g.want("first token", err, "ok")
	otherTree := ChainTree(Other, 1, "clauses-other")
	g.add("origin-v2", Case{Name: "chain-funding", Note: "the output a first token spends is its root's chain funding: <derive(org, \"chain\")> OP_CHECKSIG <62 6f 02> OP_DROP",
		Hex: map[string]string{"tx": TxHex(t0), "funding": hx(*tree.Outputs[0].LockingScript), "fundingOfAnotherKey": hx(*otherTree.Outputs[0].LockingScript), "carrierFunding": hx(mustScriptBytes(borgrec.FundingScript(Root.Pub())))},
		Expect: map[string]any{"funding": g.want("chain funding", borgrec.CheckChainFunding(tok, *tree.Outputs[0].LockingScript), "ok"),
			"fundingOfAnotherKey": g.want("chain funding of another key", borgrec.CheckChainFunding(tok, *otherTree.Outputs[0].LockingScript), "lock"),
			"carrierFunding":      g.want("carrier funding as chain funding", borgrec.CheckChainFunding(tok, mustScriptBytes(borgrec.FundingScript(Root.Pub()))), "lock")}})
	// The hall identifier grammar (section 15), accepted and refused.
	for _, c := range []struct{ name, hall, reason string }{
		{"hall-shortest", "a_abcdefghij", "ok"},
		{"hall-longest", strings.Repeat("a", 31) + "_abcdefghij", "ok"},
		{"hall-inner-underscores", "my_big_org_abcdefghij", "ok"},
		{"hall-name-32-bytes", strings.Repeat("a", 32) + "_abcdefghij", "hall"},
		{"hall-empty-name", "_abcdefghij", "hall"},
		{"hall-name-leading-underscore", "_a_abcdefghij", "hall"},
		{"hall-name-trailing-underscore", "a__abcdefghij", "hall"},
		{"hall-name-double-underscore", "a__b_abcdefghij", "hall"},
		{"hall-name-digit", "a1_abcdefghij", "hall"},
		{"hall-name-upper", "A_abcdefghij", "hall"},
		{"hall-suffix-9", "a_abcdefghi", "hall"},
		{"hall-suffix-11", "a_abcdefghijk", "hall"},
		{"hall-suffix-upper", "a_abcdefghiJ", "hall"},
		{"hall-suffix-digit", "a_abcdefghi1", "hall"},
		{"hall-no-underscore", "aabcdefghijk", "hall"},
	} {
		g.add("origin-v2", Case{Name: c.name, Input: map[string]any{"hall": c.hall}, Expect: map[string]any{"verdict": g.want("hall "+c.name, borgrec.CheckHall(c.hall), c.reason)}})
	}
	custodyRec := first(Root, tree, 0, nil, 0)
	custodyRec.Recovery = must(borgrec.CustodyKey(Root.Pub()))
	_, err = custodyRec.Encode()
	g.add("org-v2", Case{Name: "record-recovery-is-the-custody-key", Note: "the recovery key is neither the root key nor the root's custody key", Expect: map[string]any{"encode": g.want("recovery custody", err, "identity")}})
	wrong := first(Root, tree, 0, nil, 0)
	wrong.Sets[borgrec.SetRoll].Root = Label("not the empty root")
	_, err = wrong.Encode()
	g.add("org-v2", Case{Name: "first-token-root-not-its-add-list", Note: "at seq 0 each set is its add list, so its root is that list's", Expect: map[string]any{"encode": g.want("first token root", err, "set")}})
}

func mustScriptBytes(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}
