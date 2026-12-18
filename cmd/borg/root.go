package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/principal"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/engine2"
)

// txView is a borgrec.View over the transactions an op can fetch: enough
// for borgrec.Folder, which follows prev and base only.
type txView struct {
	ctx context.Context
	o   *op
}

func (v txView) Tx(id [32]byte) (*transaction.Transaction, uint32, bool) {
	t, err := v.o.tx(v.ctx, id)
	return t, 0, err == nil
}

func (txView) Spender([borgrec.OriginLen]byte) ([32]byte, bool, bool) {
	return [32]byte{}, false, false
}
func (txView) Tip() uint32 { return 0 }

// stateAt is the state after the token at txid, every set resolved.
func (o *op) stateAt(ctx context.Context, txid [32]byte) ([4]borgrec.State, error) {
	s, ok := borgrec.NewFolder(txView{ctx, o}).After(txid)
	if !ok {
		return [4]borgrec.State{}, incomplete("the state after %s: a token it rests on is not held", chainhash.Hash(txid))
	}
	for k, r := range s.Resolved {
		if !r {
			return [4]borgrec.State{}, refused("the state after %s: set %d is unresolved", chainhash.Hash(txid), k)
		}
	}
	return s.State, nil
}

func parseTxid(s string) ([32]byte, error) {
	h, err := chainhash.NewHashFromHex(s)
	if err != nil {
		return [32]byte{}, usage("txid %q: %v", s, err)
	}
	return [32]byte(*h), nil
}

// sendSpecial sends a resume or a recovery: tokens that do not spend the
// tip's token output.
func (o *op) sendSpecial(ctx context.Context, tx *transaction.Transaction, rec *borgrec.Org, sources ...*transaction.Transaction) error {
	wait, err := sentToken(o.e.e.SendToken(ctx, o.hall, o.origin, tx, sources...))
	if err != nil {
		return err
	}
	for _, n := range o.notes {
		_, _ = fmt.Fprintln(o.e.stdout, n)
	}
	_, _ = fmt.Fprintf(o.e.stdout, "token    %s (seq %d)\n", tx.TxID(), rec.Seq)
	if o.after != nil {
		if err := o.after(); err != nil {
			return err
		}
	}
	if wait {
		return incomplete(unmined)
	}
	return nil
}

// cmdOrgResume is the root's resume (D5): a root token on the latest root
// token's anchor alone, its lists applied to the state after base. It is
// how the root takes back a chain halted by a spend that is not a step,
// or drops steps a thief made: base names the last token kept (default
// the tip), and -drop-signer puts signers out.
func cmdOrgResume(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org resume")
	base := fs.String("base", "", "the last token kept (txid); default the tip")
	var drop strs
	fs.Var(&drop, "drop-signer", "a signer to put out (repeat)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usage("org resume [-base TXID] [-drop-signer KEY]...")
	}
	dropKeys, err := parseKeys(drop)
	if err != nil {
		return err
	}
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	o, err := beginWith(ctx, e, true)
	if err != nil {
		return err
	}
	b := o.org.Walk.Tip
	if *base != "" {
		if b, err = parseTxid(*base); err != nil {
			return err
		}
	}
	anchor, err := o.tx(ctx, o.org.Walk.Root())
	if err != nil {
		return err
	}
	at, err := borgrec.ReadToken(anchor)
	if err != nil {
		return err
	}
	st, err := o.stateAt(ctx, b)
	if err != nil {
		return err
	}
	rec := engine2.NextRoot(anchor, at.Org, b, borgrec.ByRoot)
	for _, k := range dropKeys {
		if engine2.Position(rec.Signers, k) == 0 {
			return refused("%x is not a signer", k)
		}
		var keep []borgrec.Signer
		for _, s := range rec.Signers {
			if !bytes.Equal(s.Key, k) {
				keep = append(keep, s)
			}
		}
		rec.Signers = keep
		// a dropped signer (the device that halted the chain) leaves every
		// group (a new epoch each) and the roll, in the same resume
		if err := o.leaveAll(ctx, k); err != nil {
			return err
		}
		o.notes = append(o.notes, fmt.Sprintf("dropped  %x: out of every group and the roll", k))
	}
	if len(rec.Signers) == 0 {
		rec.Quorum = 0
	} else if rec.Quorum == 0 || rec.Quorum > uint64(len(rec.Signers)) {
		rec.Quorum = 1
	}
	if _, err := o.lists.Apply(rec, st); err != nil {
		return err
	}
	tx, err := e.e.Resume(ctx, e.root, e.root, anchor, rec)
	if err != nil {
		return err
	}
	o.notes = append(o.notes, fmt.Sprintf("resume   on %s, base %s", chainhash.Hash(o.org.Walk.Root()), chainhash.Hash(b)))
	return o.sendSpecial(ctx, tx, rec, anchor)
}

// cmdOrgRecover is a recovery token (D6, D7): the recovery key spends the
// recovery anchor of a root token (-from, default the latest), naming a
// root and a recovery key. Recover-to-self keeps the root and names a new
// recovery key (an exposed one); a recovery from a stolen root names the
// root token before the thief's and a new root (-to-wallet).
func cmdOrgRecover(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org recover")
	rw := fs.String("recovery-wallet", "", "the wallet of the recovery key")
	from := fs.String("from", "", "the root token whose recovery anchor is spent (txid); default the latest")
	to := fs.String("to-wallet", "", "the wallet of the new root; default this home's wallet")
	newRec := fs.String("new-recovery", "", "the new recovery key (hex); default the one named now")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 || *rw == "" {
		return usage("org recover -recovery-wallet URL [-from TXID] [-to-wallet URL] [-new-recovery KEY]")
	}
	var nr []byte
	if *newRec != "" {
		if nr, err = parseKey(*newRec); err != nil {
			return err
		}
	}
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	hall, err := e.hall()
	if err != nil {
		return err
	}
	origin, err := e.origin(ctx, hall)
	if err != nil {
		return err
	}
	org, err := readOrg(ctx, e, hall, origin)
	if err != nil {
		return err
	}
	o := &op{e: e, hall: hall, origin: origin, org: org}
	pid := org.Walk.Root()
	if *from != "" {
		if pid, err = parseTxid(*from); err != nil {
			return err
		}
		onSpine := false
		for _, s := range org.Walk.Spine {
			onSpine = onSpine || s == pid
		}
		if !onSpine {
			return refused("%s is not a root token on the spine", *from)
		}
	}
	pTx, err := o.tx(ctx, pid)
	if err != nil {
		return err
	}
	p, err := borgrec.ReadToken(pTx)
	if err != nil {
		return err
	}
	if len(p.Org.Recovery) == 0 {
		return refused("that root token names no recovery key")
	}
	rk, _, err := e.openKeys(ctx, *rw)
	if err != nil {
		return err
	}
	if !bytes.Equal(rk.Pub(), p.Org.Recovery) {
		return refused("the recovery wallet's key %x is not the recovery key %x", rk.Pub(), p.Org.Recovery)
	}
	root := e.root.Pub()
	if *to != "" {
		nk, _, err := e.openKeys(ctx, *to)
		if err != nil {
			return err
		}
		root = nk.Pub()
		o.after = func() error { return e.setWallet(*to) }
	} else {
		g.say("borg: notice: the root goes back to this wallet's key %x; if that key is compromised, recover with -to-wallet URL instead", root)
	}
	st, err := o.stateAt(ctx, pid)
	if err != nil {
		return err
	}
	rec := engine2.NextRoot(pTx, p.Org, pid, borgrec.ByRecovery)
	rec.Org = root
	if nr != nil {
		rec.Recovery = nr
	}
	if _, err := o.lists.Apply(rec, st); err != nil {
		return err
	}
	if err := rec.Validate(); err != nil {
		return refused("%v", err)
	}
	tx, err := e.e.Recovery(ctx, rk, pTx, rec)
	if err != nil {
		return err
	}
	o.notes = append(o.notes, fmt.Sprintf("recover  on %s: root %x, recovery %x", chainhash.Hash(pid), rec.Org, rec.Recovery),
		fmt.Sprintf("next     readers act on it once it is %d blocks deep; then borg group rotate -all", borgrec.RecoveryConfirmations))
	return o.sendSpecial(ctx, tx, rec, pTx)
}

// cmdOrgHandover moves the root to the key of another wallet (D8) in one
// root token, signed by the old root and with its fields by the new. The
// home's wallet becomes the new one; every group is rotated after it.
func cmdOrgHandover(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org handover")
	to := fs.String("to-wallet", "", "the wallet of the new root")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 || *to == "" {
		return usage("org handover -to-wallet URL")
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		nk, _, err := o.e.openKeys(ctx, *to)
		if err != nil {
			return nil, nil, nil, err
		}
		if bytes.Equal(nk.Pub(), o.e.root.Pub()) {
			return nil, nil, nil, refused("the new wallet's key is the root already")
		}
		rec, tip, anchor, err := o.next(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		rec.Org = nk.Pub()
		o.field = nk
		o.after = func() error { return o.e.setWallet(*to) }
		o.notes = append(o.notes, fmt.Sprintf("handover to %x", nk.Pub()), "next     once mined: borg group rotate -all (the home now uses the new wallet)")
		return rec, tip, anchor, nil
	})
}

// cmdDevicePair names a device a signer (D3): granted, with the device
// permissions, quorum 1, and added to each group named. A device given by
// its own wallet (-device-wallet) proves it holds the key.
func cmdDevicePair(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "device pair")
	dw := fs.String("device-wallet", "", "the device's own wallet")
	var groups strs
	fs.Var(&groups, "group", "a group the device joins (repeat)")
	exp := fs.Duration("expiry", defaultExpiry, "how long the device's grant runs")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if (len(pos) == 1) == (*dw != "") || len(pos) > 1 || *exp <= 0 {
		return usage("device pair (<key> | -device-wallet URL) [-group G]...")
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		var key []byte
		if *dw != "" {
			dk, _, err := o.e.openKeys(ctx, *dw)
			if err != nil {
				return nil, nil, nil, err
			}
			key = dk.Pub()
		} else if key, err = parseKey(pos[0]); err != nil {
			return nil, nil, nil, err
		}
		t := o.org.Walk.TipOrg
		if t.Recovery == nil {
			return nil, nil, nil, refused("the organization has no recovery key: no signer is named without one")
		}
		if engine2.Position(t.Signers, key) > 0 {
			return nil, nil, nil, refused("%x is a signer already", key)
		}
		if err := o.grantMissing(ctx, [][]byte{key}, *exp); err != nil {
			return nil, nil, nil, err
		}
		for _, gn := range groups {
			id, st, err := o.findGroup(ctx, gn)
			if err != nil {
				return nil, nil, nil, err
			}
			if st.Holds(key) {
				continue
			}
			members := append(append([][]byte(nil), st.Members...), key)
			if err := o.epoch(ctx, group{id: id, st: st, members: members, add: [][]byte{key}}); err != nil {
				return nil, nil, nil, err
			}
		}
		rec, tip, anchor, err := o.next(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		ps := append([]string(nil), principal.DevicePermissions...)
		sort.Strings(ps)
		rec.Signers = append(rec.Signers, borgrec.Signer{Key: key, Permissions: ps})
		sort.Slice(rec.Signers, func(i, j int) bool { return bytes.Compare(rec.Signers[i].Key, rec.Signers[j].Key) < 0 })
		rec.Quorum = 1
		o.notes = append(o.notes, fmt.Sprintf("device   %x paired", key))
		return rec, tip, anchor, nil
	})
}

// cmdDeviceOut puts a device out by the root: no longer a signer, out of
// every group (a new epoch each) and off the roll.
func cmdDeviceOut(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "device out")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("device out <key>")
	}
	key, err := parseKey(pos[0])
	if err != nil {
		return err
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		if err := o.leaveAll(ctx, key); err != nil {
			return nil, nil, nil, err
		}
		rec, tip, anchor, err := o.next(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		var keep []borgrec.Signer
		for _, s := range rec.Signers {
			if !bytes.Equal(s.Key, key) {
				keep = append(keep, s)
			}
		}
		if len(keep) == len(rec.Signers) && len(o.lists.Add[borgrec.SetGroups]) == 0 && len(o.lists.Remove[borgrec.SetRoll]) == 0 {
			return nil, nil, nil, refused("%x is not a signer, a member or on the roll", key)
		}
		rec.Signers = keep
		if len(keep) == 0 {
			rec.Quorum = 0
		} else {
			rec.Quorum = 1
		}
		o.notes = append(o.notes, fmt.Sprintf("device   %x out", key))
		return rec, tip, anchor, nil
	})
}

// leaveAll takes key out of every group and off the roll.
func (o *op) leaveAll(ctx context.Context, key []byte) error {
	ids, err := o.org.GroupIDs()
	if err != nil {
		return incomplete("groups: %v", err)
	}
	for _, id := range ids {
		st, err := o.org.Group(ctx, id)
		if err != nil {
			return incomplete("group %x: %v", id, err)
		}
		if !st.Holds(key) {
			continue
		}
		var left [][]byte
		for _, m := range st.Members {
			if !bytes.Equal(m, key) {
				left = append(left, m)
			}
		}
		if err := o.epoch(ctx, group{id: id, st: st, members: left, remove: [][]byte{key}}); err != nil {
			return err
		}
	}
	for _, en := range o.org.Sets.State[borgrec.SetRoll].Entries() {
		c := o.org.Carrier(ctx, borgrec.SetRoll, en)
		if c != nil && c.Grant != nil && bytes.Equal(c.Grant.Subject, key) {
			o.lists.Drop(borgrec.SetRoll, en)
		}
	}
	return nil
}

// cmdGroupReplace forks a group (D10): the record at the line's tip leaves
// the groups set and a record of the same gseq takes its place, beginning
// an epoch above the one removed (two records when the removed one began
// an epoch itself), with the members given (default the current ones).
// Members and senders who saw the removed epoch never see the group fall
// below it.
func cmdGroupReplace(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "group replace")
	var members strs
	fs.Var(&members, "member", "a member after the replace (repeat); default the current members")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("group replace <group> [-member KEY]...")
	}
	keys, err := parseKeys(members)
	if err != nil {
		return err
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		id, st, err := o.findGroup(ctx, pos[0])
		if err != nil {
			return nil, nil, nil, err
		}
		if len(st.Line) < 2 {
			return nil, nil, nil, refused("group %x has one record: nothing to replace", id)
		}
		removed := st.Line[len(st.Line)-1]
		base := st.Line[len(st.Line)-2]
		var gone *borgrec.Entry
		for _, en := range o.org.Sets.State[borgrec.SetGroups].Entries() {
			if en.Commitment == removed.Commitment {
				gone = &en
			}
		}
		if gone == nil {
			return nil, nil, nil, incomplete("group %x: the tip record's entry is not in the groups set", id)
		}
		// The members before the removed record.
		before := map[string]bool{}
		for _, m := range st.Members {
			before[string(m)] = true
		}
		for _, m := range removed.Record.Add {
			delete(before, string(m))
		}
		for _, m := range removed.Record.Remove {
			before[string(m)] = true
		}
		after := keys
		if len(after) == 0 {
			after = st.Members
		}
		want := map[string]bool{}
		var add, remove [][]byte
		for _, m := range after {
			want[string(m)] = true
			if !before[string(m)] {
				add = append(add, m)
			}
		}
		for m := range before {
			if !want[m] {
				remove = append(remove, []byte(m))
			}
		}
		o.lists.Drop(borgrec.SetGroups, *gone)
		gc := group{id: id, members: after, add: add, remove: remove, from: base.Record, fromCommit: base.Commitment}
		if err := o.epoch(ctx, gc); err != nil {
			return nil, nil, nil, err
		}
		if o.lastGroup.Epoch <= removed.Record.Epoch {
			if err := o.epoch(ctx, group{id: id, members: after, from: o.lastGroup, fromCommit: o.lastCommit}); err != nil {
				return nil, nil, nil, err
			}
		}
		if o.lastGroup.Epoch <= removed.Record.Epoch {
			return nil, nil, nil, errors.New("group replace: the epoch did not rise above the one removed")
		}
		o.notes = append(o.notes, fmt.Sprintf("replaced %x gseq %d epoch %d", id, removed.Record.Seq, removed.Record.Epoch))
		return o.next(ctx)
	})
}
