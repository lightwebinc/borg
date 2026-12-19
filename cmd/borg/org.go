package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/principalchain"
	"github.com/lightwebinc/borg/reader"
)

// defaultExpiry is how long a grant runs when -expiry is not given.
const defaultExpiry = 365 * 24 * time.Hour

// defaultRotateEvery is the epoch age limit, in blocks, a new group gets
// when -rotate-every is not given: about 30 days (spec, group key 16). A
// sender stops sealing to an epoch older than this, so a group's key
// ages out even when no member leaves.
const defaultRotateEvery = 4320

// closeWord is what close -confirm takes.
const closeWord = "CLOSE"

// strs is a repeatable string flag.
type strs []string

func (s *strs) String() string     { return strings.Join(*s, ",") }
func (s *strs) Set(v string) error { *s = append(*s, v); return nil }

func newFlags(g *global, name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(g.stderr)
	return fs
}

// parseFlags parses flags given before or after the arguments.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, helpOrUsage(err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func parseKey(s string) ([]byte, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 33 {
		return nil, usage("key %q: want a compressed public key, 66 hex digits", s)
	}
	if _, err := ec.PublicKeyFromBytes(b); err != nil {
		return nil, usage("key %q: %v", s, err)
	}
	return b, nil
}

func parseKeys(ss []string) ([][]byte, error) {
	var out [][]byte
	seen := map[string]bool{}
	for _, s := range ss {
		k, err := parseKey(s)
		if err != nil {
			return nil, err
		}
		if !seen[string(k)] {
			seen[string(k)] = true
			out = append(out, k)
		}
	}
	return out, nil
}

func sortKeys(ks [][]byte) [][]byte {
	out := make([][]byte, len(ks))
	for i, k := range ks {
		out[i] = append([]byte(nil), k...)
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i], out[j]) < 0 })
	return out
}

// op is one command's work on the organization: its env, its verified
// state, and the lists of the next token.
type op struct {
	e      *env
	hall   string
	origin [borgrec.OriginLen]byte
	org    *reader.Org
	lists  engine2.Lists
	notes  []string
	// pending is set when a carrier waits for its funding tree.
	pending bool
	// closing is a close: its record carries its lists already.
	closing bool
	// commits are the group records this op made; lastGroup the last.
	// field signs the next token's fields in place of the root (a
	// handover: the next root); newWallet, when set, becomes the home's
	// wallet once the token is mined (a handover or a recovery to a new
	// wallet).
	field      *engine2.Keys
	newWallet  string
	commits    [][32]byte
	lastGroup  *borgrec.Group
	lastCommit [32]byte
	// lastMembers are lastGroup's members, as epoch made them.
	lastMembers [][]byte
}

// begin reads the home's organization in the hall, and refuses while a
// token of it is unmined.
func begin(ctx context.Context, e *env) (*op, error) { return beginWith(ctx, e, false) }

// beginWith is begin; halted lets a resume through.
func beginWith(ctx context.Context, e *env, halted bool) (*op, error) {
	hall, err := e.hall()
	if err != nil {
		return nil, err
	}
	origin, err := e.origin(ctx, hall)
	if err != nil {
		return nil, err
	}
	org, err := readOrg(ctx, e, hall, origin)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(org.Walk.TipOrg.Org, e.root.Pub()) {
		return nil, refused("the organization's root is %x, not this wallet's %x", org.Walk.TipOrg.Org, e.root.Pub())
	}
	if org.Status == borgrec.StatusHalted && !halted {
		return nil, refused("ALERT: the organization is halted: its tip's token output was spent by something that is not a step. Run borg org resume")
	}
	if org.Pending {
		return nil, incomplete("a token of the organization is not yet mined: wait for its block, run borg confirm, then again")
	}
	return &op{e: e, hall: hall, origin: origin, org: org}, nil
}

func readOrg(ctx context.Context, e *env, hall string, origin [borgrec.OriginLen]byte) (*reader.Org, error) {
	org, err := e.reader(hall).Read(ctx, hall, origin)
	switch {
	case errors.Is(err, reader.ErrNoOrg):
		return nil, incomplete("the organization's first token is not yet seen mined: run borg confirm and try again")
	case err != nil:
		// a read with no answer yet waits (3); evidence that refuses is
		// refused (1), never a wait; anything else is local or transport
		c, ok := readExit(err)
		if !ok {
			c = exitUsage
		}
		return nil, &exitError{c, fmt.Sprintf("read %s %x: %v", hall, origin, err)}
	case org.Walk == nil || org.Walk.TipOrg == nil || org.Sets == nil:
		return nil, incomplete("read %s %x: no verified state", hall, origin)
	}
	return org, nil
}

// tx is a transaction of the hall: from the journal, the chain view, or a
// host, its txid checked.
func (o *op) tx(ctx context.Context, txid [32]byte) (*transaction.Transaction, error) {
	if _, t, ok := o.e.j.Get(chainhash.Hash(txid).String()); ok && t != nil {
		return t, nil
	}
	if t, err := o.e.net.Transaction(ctx, chainhash.Hash(txid)); err == nil && t != nil && borgrec.Txid(t) == txid {
		return t, nil
	}
	var errs []error
	for _, h := range o.e.hosts {
		ts, err := h.ForHall(o.hall).Transactions(ctx, [][32]byte{txid})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, t := range ts {
			if borgrec.Txid(t) == txid {
				return t, nil
			}
		}
	}
	return nil, fmt.Errorf("transaction %x not found: %w", txid, errors.Join(errs...))
}

// next is the root token on the tip that o's lists make, with its parent
// and anchor.
func (o *op) next(ctx context.Context) (rec *borgrec.Org, tip, anchor *transaction.Transaction, err error) {
	if tip, err = o.tx(ctx, o.org.Walk.Tip); err != nil {
		return nil, nil, nil, err
	}
	if anchor, err = o.tx(ctx, o.org.Walk.Root()); err != nil {
		return nil, nil, nil, err
	}
	rec = engine2.NextRoot(tip, o.org.Walk.TipOrg, borgrec.Txid(tip), borgrec.ByRoot)
	return rec, tip, anchor, nil
}

// send applies the lists to rec, builds the root token and sends it.
func (o *op) send(ctx context.Context, rec *borgrec.Org, tip, anchor *transaction.Transaction) error {
	if !o.closing {
		if _, err := o.lists.Apply(rec, o.org.Sets.State); err != nil {
			return err
		}
	}
	field := o.e.root
	if o.field != nil {
		field = o.field
	}
	tx, err := o.e.e.RootStep(ctx, o.e.root, field, tip, o.org.Walk.TipOrg, anchor, rec)
	if err != nil {
		return err
	}
	wait, err := sentToken(o.e.e.SendToken(ctx, o.hall, o.origin, tx, tip, anchor))
	if err != nil {
		return err
	}
	for _, n := range o.notes {
		_, _ = fmt.Fprintln(o.e.stdout, n)
	}
	_, _ = fmt.Fprintf(o.e.stdout, "token    %s (seq %d)\n", tx.TxID(), rec.Seq)
	return o.finish(tx, wait)
}

// finish ends a sent token: the home takes its new wallet only once the
// token is mined, now or from confirm (a token the network drops leaves
// the home on the key that still holds the chain); then what still waits.
func (o *op) finish(tx *transaction.Transaction, wait bool) error {
	var werr error
	switch {
	case o.newWallet == "":
	case wait:
		if werr = o.e.pendWallet(o.newWallet, tx.TxID().String()); werr == nil {
			_, _ = fmt.Fprintf(o.e.stdout, "wallet   %s once the token mines (borg confirm)\n", o.newWallet)
		}
	default:
		werr = o.e.setWallet(o.newWallet)
	}
	if werr != nil {
		werr = fmt.Errorf("the home's wallet is not changed: %w", werr)
	}
	switch {
	case o.pending:
		return incomplete("sent; a carrier waits for its funding tree to mine: run borg confirm after the next block%s", also(werr))
	case wait:
		return incomplete("%s%s", unmined, also(werr))
	}
	return werr
}

// also is err as a clause after a message, or nothing.
func also(err error) string {
	if err == nil {
		return ""
	}
	return "; " + err.Error()
}

// change is the common shape of a command that changes the organization.
func change(ctx context.Context, g *global, f func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error)) error {
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	o, err := begin(ctx, e)
	if err != nil {
		return err
	}
	rec, tip, anchor, err := f(ctx, o)
	if err != nil || rec == nil {
		return err
	}
	return o.send(ctx, rec, tip, anchor)
}

// publish makes a carrier of rec by the root, submitted to the hall's
// hosts, and checks it.
func (o *op) publish(ctx context.Context, rec []byte) (*borgrec.Carrier, error) {
	tx, tree, err := o.e.e.Publish(ctx, o.hall, o.origin, o.e.root, rec)
	if errors.Is(err, engine2.ErrPending) {
		o.pending = true
	} else if err != nil {
		return nil, err
	}
	return borgrec.CheckCarrierTx(tx, tree)
}

// grant issues a membership grant to key under the root, revocable by the
// funding output its carrier spends, and puts it on the roll. A grant in a
// transparent organization always carries its reveal (R145).
func (o *op) grant(ctx context.Context, key []byte, expiry time.Duration) error {
	sub, err := ec.PublicKeyFromBytes(key)
	if err != nil {
		return err
	}
	opaque := o.org.Walk.TipOrg.Opaque
	tree, vout, err := o.e.e.NextOutput(ctx, o.e.root)
	if err != nil {
		return err
	}
	s := borgrec.GrantSpec{
		Hall: o.hall, Origin: o.origin, Subject: sub,
		Revocation: borgrec.Outpoint(borgrec.Txid(tree), vout),
		Values:     map[string]string{"expiry": o.e.now().UTC().Add(expiry).Format(borgrec.ExpiryLayout), "scope": "member"},
		FieldKeys:  map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{},
		Reveal: !opaque,
	}
	if !opaque && !s.Reveal {
		return refused("a grant without a reveal in a transparent organization (R145)")
	}
	if _, err := rand.Read(s.Serial[:]); err != nil {
		return err
	}
	for _, f := range borgrec.GrantFieldNames {
		var a, b, d [32]byte
		for _, x := range []*[32]byte{&a, &b, &d} {
			if _, err := rand.Read(x[:]); err != nil {
				return err
			}
		}
		s.FieldKeys[f], s.FieldIVs[f], s.KeyringIVs[f] = a, b, d
	}
	gr, err := borgrec.BuildGrantWallet(ctx, o.e.w, Originator, s)
	if err != nil {
		return err
	}
	rec, err := gr.Encode()
	if err != nil {
		return err
	}
	ctr, err := o.e.e.PublishOn(ctx, o.hall, o.origin, o.e.root, rec, tree, vout)
	if errors.Is(err, engine2.ErrPending) {
		o.pending = true
	} else if err != nil {
		return err
	}
	cr, err := borgrec.CheckCarrierTx(ctr, tree)
	if err != nil {
		return err
	}
	k, ent, ok := cr.Entry()
	if !ok || k != borgrec.SetRoll {
		return errors.New("the grant carrier commits to no roll entry")
	}
	o.lists.Put(borgrec.SetRoll, ent)
	o.notes = append(o.notes, fmt.Sprintf("grant    %x", key))
	return nil
}

// epochKey samples an epoch key uniformly from [1, n-1] (spec 12.1).
func epochKey() ([32]byte, error) {
	var k [32]byte
	for {
		if _, err := rand.Read(k[:]); err != nil {
			return k, err
		}
		if borgrec.CheckScalar(k) == nil {
			return k, nil
		}
	}
}

// group is a change to one group.
type group struct {
	id           [borgrec.GroupIDLen]byte
	st           *borgrec.GroupState // nil for a new group
	name         string
	members      [][]byte // after the change
	add, remove  [][]byte
	rotateOnJoin bool
	// rotateEvery, when set, is the epoch age limit the record carries;
	// nil keeps the predecessor's (defaultRotateEvery for a new group).
	rotateEvery *uint64
	// from, when set, is the record the new one follows in place of the
	// line's tip (a group replace), and fromCommit its commitment.
	from       *borgrec.Group
	fromCommit [32]byte
	// result is the record made.
	result *borgrec.Group
}

// epoch publishes the wraps of a fresh epoch key to every member, then the
// group record that begins the epoch, and puts it on the groups set. Every
// change the tooling makes begins an epoch: the root never needs an older
// key back.
func (o *op) epoch(ctx context.Context, gc group) error {
	k, err := epochKey()
	if err != nil {
		return err
	}
	var epoch, seq uint64
	var prev [32]byte
	rotateEvery := uint64(defaultRotateEvery)
	var t *borgrec.Group
	if gc.st != nil {
		t, prev = gc.st.Tip, gc.st.Line[len(gc.st.Line)-1].Commitment
	}
	if gc.from != nil {
		t, prev = gc.from, gc.fromCommit
	}
	if t != nil {
		epoch, seq = t.Epoch+1, t.Seq+1
		gc.name, gc.rotateOnJoin, rotateEvery = t.Name, t.RotateOnJoin, t.RotateEvery
	}
	if gc.rotateEvery != nil {
		rotateEvery = *gc.rotateEvery
	}
	if epoch > 1<<32-1 {
		return refused("group %x: no epoch left", gc.id)
	}
	if err := o.custody(&gc); err != nil {
		return err
	}
	commit := borgrec.Commitment(k)
	eid := borgrec.EpochID(o.hall, o.origin, gc.id, uint32(epoch), commit)
	recv, err := borgrec.ReceivingKey(k, o.hall, o.origin, gc.id, uint32(epoch))
	if err != nil {
		return err
	}
	members := sortKeys(gc.members)
	if len(members) > borgrec.MaxMembers {
		return refused("group %x: %d members with the root's custody key, over the %d a group holds", gc.id, len(members), borgrec.MaxMembers)
	}
	// One wrap record carries at most borgrec.MaxEntries wraps: the members,
	// in ascending order, go in as many records as that takes.
	var wraps [][32]byte
	for i := 0; i < len(members); i += borgrec.MaxEntries {
		w := &borgrec.WrapRecord{Head: borgrec.Head{Hall: o.hall, Origin: o.origin, Issuer: o.e.root.Pub()}, Group: gc.id, Epoch: epoch, EpochID: eid}
		for _, m := range members[i:min(i+borgrec.MaxEntries, len(members))] {
			pub, err := ec.PublicKeyFromBytes(m)
			if err != nil {
				return err
			}
			en, err := borgrec.Wrap(ctx, o.e.w, o.e.root.Pub(), pub, eid, uint32(epoch), k)
			if err != nil {
				return err
			}
			w.Entries = append(w.Entries, en)
		}
		rec, err := w.Encode()
		if err != nil {
			return err
		}
		cr, err := o.publish(ctx, rec)
		if err != nil {
			return err
		}
		wraps = append(wraps, cr.Commitment)
	}
	sort.Slice(wraps, func(i, j int) bool { return bytes.Compare(wraps[i][:], wraps[j][:]) < 0 })
	g := &borgrec.Group{Head: borgrec.Head{Hall: o.hall, Origin: o.origin, Issuer: o.e.root.Pub()}, Group: gc.id, Seq: seq, Prev: prev,
		Name: gc.name, Epoch: epoch, EpochSeq: seq, Commitment: commit, Add: sortKeys(gc.add), Remove: sortKeys(gc.remove),
		Count: uint64(len(members)), Members: borgrec.MembersRoot(members), RotateOnJoin: gc.rotateOnJoin, RotateEvery: rotateEvery,
		Wraps: wraps, Created: uint64(o.e.now().Unix()), Receive: recv.PubKey().Compressed()} //nolint:gosec // a time after 1970
	if t != nil {
		if err := borgrec.CheckGroupTransition(t, prev, g); err != nil {
			return err
		}
	}
	rec, err := g.Encode()
	if err != nil {
		return err
	}
	// a record past gseq 0 goes with its predecessor carrier: the engine
	// finds it in the journal or on the hosts (env.carrier)
	cr, err := o.publish(ctx, rec)
	if err != nil {
		return err
	}
	kind, ent, ok := cr.Entry()
	if !ok || kind != borgrec.SetGroups {
		return errors.New("the group carrier commits to no groups entry")
	}
	o.lists.Put(borgrec.SetGroups, ent)
	o.commits = append(o.commits, cr.Commitment)
	gc.result = g
	o.lastGroup, o.lastCommit, o.lastMembers = g, cr.Commitment, members
	o.notes = append(o.notes, fmt.Sprintf("group    %x %s epoch %d, %d members", gc.id, gc.name, epoch, len(members)))
	return nil
}

// custody keeps the root's custody key a member of the group and takes
// out the custody key of every earlier root of the spine (spec 11.5): the
// key is added (or kept) whoever the change names, and refused as a
// removal. gc.members, gc.add and gc.remove change to match.
func (o *op) custody(gc *group) error {
	cur, err := borgrec.CustodyKey(o.e.root.Pub())
	if err != nil {
		return err
	}
	if holdsKey(gc.remove, cur) {
		return refused("%x is the root's custody key: it stays a member of every group", cur)
	}
	// copies: the lists may share a backing array with the caller's
	gc.members = append([][]byte(nil), gc.members...)
	gc.add = append([][]byte(nil), gc.add...)
	gc.remove = append([][]byte(nil), gc.remove...)
	if !holdsKey(gc.members, cur) {
		gc.members = append(gc.members, cur)
		gc.add = append(gc.add, cur)
	}
	for _, root := range o.org.Roots() {
		old, err := borgrec.CustodyKey(root)
		if err != nil || bytes.Equal(old, cur) || !holdsKey(gc.members, old) {
			continue
		}
		gc.members = dropKey(gc.members, old)
		if holdsKey(gc.add, old) {
			gc.add = dropKey(gc.add, old)
		} else {
			gc.remove = append(gc.remove, old)
		}
	}
	return nil
}

// withCustody is members with the root's custody key in it.
func (o *op) withCustody(members [][]byte) ([][]byte, error) {
	cur, err := borgrec.CustodyKey(o.e.root.Pub())
	if err != nil || holdsKey(members, cur) {
		return members, err
	}
	return append(append([][]byte(nil), members...), cur), nil
}

func holdsKey(ks [][]byte, k []byte) bool {
	for _, x := range ks {
		if bytes.Equal(x, k) {
			return true
		}
	}
	return false
}

func dropKey(ks [][]byte, k []byte) [][]byte {
	var out [][]byte
	for _, x := range ks {
		if !bytes.Equal(x, k) {
			out = append(out, x)
		}
	}
	return out
}

// findGroup is the group named by s: its id in hex, or its name.
func (o *op) findGroup(ctx context.Context, s string) ([borgrec.GroupIDLen]byte, *borgrec.GroupState, error) {
	var id [borgrec.GroupIDLen]byte
	ids, err := o.org.GroupIDs()
	if err != nil {
		return id, nil, incomplete("groups: %v", err)
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == len(id) {
		copy(id[:], b)
		st, err := o.org.Group(ctx, id)
		if err != nil {
			return id, nil, refused("group %s: %v", s, err)
		}
		return id, st, nil
	}
	var found []int
	var sts []*borgrec.GroupState
	for i, gid := range ids {
		st, err := o.org.Group(ctx, gid)
		if err == nil && st.Tip.Name == s {
			found = append(found, i)
			sts = append(sts, st)
		}
	}
	switch len(found) {
	case 0:
		return id, nil, refused("no group %q", s)
	case 1:
		return ids[found[0]], sts[0], nil
	}
	return id, nil, refused("more than one group is named %q: name it by id", s)
}

// grantMissing grants every key not a current member.
func (o *op) grantMissing(ctx context.Context, keys [][]byte, expiry time.Duration) error {
	for _, k := range keys {
		m, err := o.org.Member(ctx, k)
		if err != nil {
			return incomplete("roll: %v", err)
		}
		if !m {
			if err := o.grant(ctx, k, expiry); err != nil {
				return err
			}
		}
	}
	return nil
}

func cmdOrgCreate(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org create")
	public := fs.Bool("public", false, "a transparent organization: every grant carries its reveal")
	recovery := fs.String("recovery", "", "the recovery key (hex); without one no signer can be named")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("org create <name> [-public] [-recovery KEY]")
	}
	var rk []byte
	if *recovery != "" {
		if rk, err = parseKey(*recovery); err != nil {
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
	if _, ok := e.s.Orgs[hall]; ok {
		return refused("this home has an organization in %s already", hall)
	}
	// A tree the network did not take yet is journaled all the same: the
	// organization is built on it, and confirm sends both.
	ctree, unsent := e.e.ChainTree(ctx, e.root, 1)
	if unsent != nil && (ctree == nil || !errors.Is(unsent, engine2.ErrUnsent)) {
		return unsent
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	rec := engine2.FirstRecord{Hall: hall, Name: pos[0], Root: e.root.Pub(), Recovery: rk, Opaque: !*public,
		Created: uint64(e.now().Unix()), Origin: origin}.Org() //nolint:gosec // a time after 1970
	if err := rec.Validate(); err != nil {
		return refused("%v", err)
	}
	first, err := e.e.First(ctx, e.root, ctree, 0, rec)
	if err != nil {
		return err
	}
	if err := e.keep(hall, origin); err != nil {
		return err
	}
	if err := e.e.SendToken(ctx, hall, origin, first, ctree); err != nil && !errors.Is(err, engine2.ErrUnsent) && !errors.Is(err, engine2.ErrUnmined) {
		return err
	} else if unsent == nil {
		unsent = err
	}
	g.out("hall     %s", hall)
	g.out("origin   %x", origin)
	g.out("token    %s (seq 0)", first.TxID())
	if unsent != nil {
		return incomplete("%v; it is journaled: run borg confirm", unsent)
	}
	return nil
}

func cmdOrgShow(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org show")
	name := fs.String("name", "", "a home with no organization in the hall finds the one of this name")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	e, err := g.open(ctx)
	if err == nil {
		e.find = *name
	}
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
	t := org.Walk.TipOrg
	g.out("hall     %s", hall)
	g.out("origin   %x", origin)
	g.out("name     %s", t.Name)
	g.out("root     %x", t.Org)
	if t.Recovery != nil {
		g.out("recovery %x", t.Recovery)
	} else {
		g.out("recovery none")
	}
	g.out("opaque   %v", t.Opaque)
	g.out("status   %s", org.Status)
	g.out("tip      %s (seq %d)", chainhash.Hash(org.Walk.Tip), t.Seq)
	g.out("pending  %v", org.Pending)
	g.out("quorum   %d", t.Quorum)
	for _, s := range t.Signers {
		g.out("signer   %x %s", s.Key, strings.Join(s.Permissions, " "))
	}
	g.out("roll     %d grants", len(org.Sets.State[borgrec.SetRoll].Entries()))
	ids, err := org.GroupIDs()
	if err != nil {
		return incomplete("groups: %v", err)
	}
	for _, id := range ids {
		st, err := org.Group(ctx, id)
		if err != nil {
			g.out("group    %x unreadable: %v", id, err)
			continue
		}
		g.out("group    %x %s epoch %d, %d members, %s", id, st.Tip.Name, st.Tip.Epoch, len(st.Members), ageLimit(org, id, st.Tip))
	}
	for _, a := range alerts(ctx, e, org) {
		g.out("ALERT    %s", a)
	}
	for _, f := range org.Faults {
		g.say("borg: fault: %v", f)
	}
	return nil
}

// ageLimit says a group's epoch age limit and how old its current epoch
// is, or how to set a limit when it has none. The index group has none by
// design: only its members seal to it.
func ageLimit(org *reader.Org, id [borgrec.GroupIDLen]byte, t *borgrec.Group) string {
	switch {
	case t.RotateEvery > 0:
		if age, ok := epochAge(org, id, t); ok {
			return fmt.Sprintf("epoch age limit %d blocks, the epoch %d blocks old", t.RotateEvery, age)
		}
		return fmt.Sprintf("epoch age limit %d blocks", t.RotateEvery)
	case t.Name == principalchain.IndexGroupName:
		return "no epoch age limit"
	}
	return fmt.Sprintf("no epoch age limit; set one with borg group rotate %x -rotate-every %d", id, defaultRotateEvery)
}

// epochAge is how many blocks ago the token that began the group's current
// epoch was mined, by the reader's header tip; ok is false when that token
// is not on the path the read walked (it came before a handover or a
// recovery).
func epochAge(org *reader.Org, id [borgrec.GroupIDLen]byte, t *borgrec.Group) (uint32, bool) {
	began, ok := org.Began(id, t.Epoch)
	if !ok || org.TipHeight < began {
		return 0, false
	}
	return org.TipHeight - began, true
}

// ageAlert is the alert for a group whose current epoch is past its age
// limit, or within a tenth of it: senders refuse an epoch past the limit,
// and a group whose members do not change never begins another by itself.
func ageAlert(org *reader.Org, id [borgrec.GroupIDLen]byte, t *borgrec.Group) string {
	if t.RotateEvery == 0 {
		return ""
	}
	age, ok := epochAge(org, id, t)
	if !ok {
		return ""
	}
	switch left := int64(t.RotateEvery) - int64(age); {
	case left < 0:
		return fmt.Sprintf("rotation overdue: group %x (%s) epoch %d is %d blocks old, past its age limit of %d: senders refuse it; run borg group rotate %x",
			id, t.Name, t.Epoch, age, t.RotateEvery, id)
	case uint64(left) <= t.RotateEvery/10:
		return fmt.Sprintf("rotation due: group %x (%s) epoch %d is %d blocks old, its age limit is %d: senders refuse it in %d blocks; run borg group rotate %x",
			id, t.Name, t.Epoch, age, t.RotateEvery, left, id)
	}
	return ""
}

// rotateEveryFlag is -rotate-every: an epoch age limit in blocks, 0 for
// none, within what the group record carries.
type rotateEveryFlag struct{ v *uint64 }

func (f *rotateEveryFlag) String() string {
	if f.v == nil {
		return ""
	}
	return strconv.FormatUint(*f.v, 10)
}

func (f *rotateEveryFlag) Set(s string) error {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n > borgrec.MaxEpoch {
		return fmt.Errorf("blocks: 0 to %d", uint64(borgrec.MaxEpoch))
	}
	f.v = &n
	return nil
}

// alerts are what an operator must act on: a halt, a root token that is
// not this wallet's, groups whose current epoch an older root began (after
// a handover or a recovery, until every group is rotated), and groups
// whose current epoch is near or past its age limit.
func alerts(ctx context.Context, e *env, org *reader.Org) []string {
	var out []string
	t := org.Walk.TipOrg
	if org.Status == borgrec.StatusHalted {
		out = append(out, "halted: the tip's token output was spent by something that is not a step; run borg org resume")
	}
	if !bytes.Equal(t.Org, e.root.Pub()) {
		out = append(out, fmt.Sprintf("foreign root token: the root is %x, this wallet is %x; if it was stolen, run borg org recover", t.Org, e.root.Pub()))
	}
	ids, _ := org.GroupIDs()
	for _, id := range ids {
		st, err := org.Group(ctx, id)
		if err != nil {
			continue
		}
		if !bytes.Equal(st.Tip.Issuer, t.Org) {
			out = append(out, fmt.Sprintf("rotation due: group %x epoch %d was begun by %x, not the root; run borg group rotate -all", id, st.Tip.Epoch, st.Tip.Issuer))
		} else if a := ageAlert(org, id, st.Tip); a != "" {
			out = append(out, a)
		}
	}
	return out
}

func cmdOrgAdd(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org add")
	grp := fs.String("group", "", "the group (id or name)")
	exp := fs.Duration("expiry", defaultExpiry, "how long each new grant runs")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 || *grp == "" || *exp <= 0 {
		return usage("org add <key>... -group G [-expiry DUR]")
	}
	keys, err := parseKeys(pos)
	if err != nil {
		return err
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		id, st, err := o.findGroup(ctx, *grp)
		if err != nil {
			return nil, nil, nil, err
		}
		var add [][]byte
		for _, k := range keys {
			if !st.Holds(k) {
				add = append(add, k)
			}
		}
		if err := o.grantMissing(ctx, keys, *exp); err != nil {
			return nil, nil, nil, err
		}
		if len(add) > 0 {
			members := append(append([][]byte(nil), st.Members...), add...)
			if err := o.epoch(ctx, group{id: id, st: st, members: members, add: add}); err != nil {
				return nil, nil, nil, err
			}
		}
		if len(o.lists.Add[borgrec.SetRoll]) == 0 && len(o.lists.Add[borgrec.SetGroups]) == 0 {
			g.out("nothing to do: every key is a member of the group")
			return nil, nil, nil, nil
		}
		return o.next(ctx)
	})
}

func cmdOrgRemove(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org remove")
	grp := fs.String("group", "", "the group (id or name); without it, every group and the roll")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usage("org remove <key>... [-group G]")
	}
	keys, err := parseKeys(pos)
	if err != nil {
		return err
	}
	drop := func(ms [][]byte) (left, gone [][]byte) {
		for _, m := range ms {
			out := false
			for _, k := range keys {
				out = out || bytes.Equal(m, k)
			}
			if out {
				gone = append(gone, m)
			} else {
				left = append(left, m)
			}
		}
		return left, gone
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		var targets [][borgrec.GroupIDLen]byte
		states := map[[borgrec.GroupIDLen]byte]*borgrec.GroupState{}
		if *grp != "" {
			id, st, err := o.findGroup(ctx, *grp)
			if err != nil {
				return nil, nil, nil, err
			}
			targets, states[id] = append(targets, id), st
		} else {
			ids, err := o.org.GroupIDs()
			if err != nil {
				return nil, nil, nil, incomplete("groups: %v", err)
			}
			for _, id := range ids {
				st, err := o.org.Group(ctx, id)
				if err != nil {
					return nil, nil, nil, incomplete("group %x: %v", id, err)
				}
				targets, states[id] = append(targets, id), st
			}
		}
		for _, id := range targets {
			st := states[id]
			left, gone := drop(st.Members)
			if len(gone) == 0 {
				continue
			}
			if err := o.epoch(ctx, group{id: id, st: st, members: left, remove: gone}); err != nil {
				return nil, nil, nil, err
			}
		}
		if *grp == "" {
			for _, en := range o.org.Sets.State[borgrec.SetRoll].Entries() {
				c := o.org.Carrier(ctx, borgrec.SetRoll, en)
				if c == nil || c.Grant == nil {
					continue
				}
				if _, gone := drop([][]byte{c.Grant.Subject}); len(gone) > 0 {
					o.lists.Drop(borgrec.SetRoll, en)
					o.notes = append(o.notes, fmt.Sprintf("revoke   %x", c.Grant.Subject))
				}
			}
		}
		if len(o.lists.Add[borgrec.SetGroups]) == 0 && len(o.lists.Remove[borgrec.SetRoll]) == 0 {
			g.out("nothing to do: no key named is a member")
			return nil, nil, nil, nil
		}
		return o.next(ctx)
	})
}

// dueGrant is a grant on the roll and its expiry, as the root reads it.
type dueGrant struct {
	entry   borgrec.Entry
	subject []byte
	expiry  time.Time
	known   bool // false: the root cannot read the expiry
	issuer  []byte
}

// grantExpiries reads the expiry of every grant on the roll: from its
// reveal, else through the root's wallet as the grant's issuer (an opaque
// organization's grants). A grant another key issued without a reveal has
// an expiry the root cannot read. An entry whose carrier no host answers
// may be a grant that is current, so it makes the read incomplete; one
// whose carrier answered and does not count is skipped.
func (o *op) grantExpiries(ctx context.Context) ([]dueGrant, error) {
	var out []dueGrant
	var missing []string
	for _, en := range o.org.Sets.State[borgrec.SetRoll].Entries() {
		c, answered := o.org.CarrierAnswered(ctx, borgrec.SetRoll, en)
		if !answered {
			missing = append(missing, fmt.Sprintf("%x", en.Commitment))
			continue
		}
		if c == nil || c.Grant == nil {
			continue
		}
		gr := c.Grant
		d := dueGrant{entry: en, subject: gr.Subject, issuer: gr.Issuer}
		fields, err := gr.CheckReveal()
		if fields == nil && err == nil && bytes.Equal(gr.Issuer, o.e.root.Pub()) {
			fields, err = gr.OpenFieldsAsIssuer(ctx, o.e.w)
		}
		if err == nil && fields != nil {
			if t, err := borgrec.ParseExpiry(fields["expiry"]); err == nil {
				d.expiry, d.known = t, true
			}
		}
		out = append(out, d)
	}
	if len(missing) > 0 {
		return nil, incomplete("no host answers the grant carrier of roll entries %s: run again when the hosts have them", strings.Join(missing, ", "))
	}
	return out, nil
}

// cmdOrgDue lists the grants on the roll that have expired, or expire
// within -within, and with -apply takes every member whose grants have all
// expired out of every group (a new epoch each) and off the roll, and drops
// an expired grant of a member who holds a later one. A transparent
// organization's readers stop counting an expired grant themselves, but its
// holder keeps the keys of its groups until it is removed; an opaque
// organization's readers cannot see an expiry at all, so the grant counts
// until it leaves the roll (R145). Run it from a timer.
func cmdOrgDue(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org due")
	within := fs.Duration("within", 30*24*time.Hour, "also list grants that expire within this long")
	apply := fs.Bool("apply", false, "remove what is due now")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if *within < 0 {
		return usage("org due [-within DUR] [-apply]")
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		now := o.e.now()
		grants, err := o.grantExpiries(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		current := map[string]bool{} // subjects holding a grant not expired
		var expired []dueGrant
		for _, d := range grants {
			switch {
			case !d.known:
				g.out("unknown  %x: the expiry of a grant %x issued cannot be read by the root", d.subject, d.issuer)
				current[string(d.subject)] = true
			case !now.Before(d.expiry.Add(reader.Skew)): // as readers count it
				g.out("expired  %x %s", d.subject, d.expiry.Format(borgrec.ExpiryLayout))
				expired = append(expired, d)
			default:
				current[string(d.subject)] = true
				if d.expiry.Sub(now) <= *within {
					g.out("expires  %x %s", d.subject, d.expiry.Format(borgrec.ExpiryLayout))
				}
			}
		}
		if len(expired) == 0 {
			g.out("nothing due")
			return nil, nil, nil, nil
		}
		if !*apply {
			g.out("due      %d expired grants: run borg org due -apply", len(expired))
			return nil, nil, nil, nil
		}
		var gone [][]byte
		for _, d := range expired {
			o.lists.Drop(borgrec.SetRoll, d.entry)
			o.notes = append(o.notes, fmt.Sprintf("revoke   %x (expired)", d.subject))
			if !current[string(d.subject)] && !holdsKey(gone, d.subject) {
				gone = append(gone, d.subject)
			}
		}
		ids, err := o.org.GroupIDs()
		if err != nil {
			return nil, nil, nil, incomplete("groups: %v", err)
		}
		for _, id := range ids {
			st, err := o.org.Group(ctx, id)
			if err != nil {
				return nil, nil, nil, incomplete("group %x: %v", id, err)
			}
			var left, out [][]byte
			for _, m := range st.Members {
				if holdsKey(gone, m) {
					out = append(out, m)
				} else {
					left = append(left, m)
				}
			}
			if len(out) == 0 {
				continue
			}
			if err := o.epoch(ctx, group{id: id, st: st, members: left, remove: out}); err != nil {
				return nil, nil, nil, err
			}
		}
		rec, tip, anchor, err := o.next(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		// an expired device is out as device out puts it: no longer a signer
		var keep []borgrec.Signer
		for _, s := range rec.Signers {
			if holdsKey(gone, s.Key) {
				o.notes = append(o.notes, fmt.Sprintf("device   %x out (expired)", s.Key))
			} else {
				keep = append(keep, s)
			}
		}
		if len(keep) != len(rec.Signers) {
			rec.Signers = keep
			if len(keep) == 0 {
				rec.Quorum = 0
			} else {
				rec.Quorum = 1
			}
		}
		return rec, tip, anchor, nil
	})
}

func cmdGroupCreate(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "group create")
	var members strs
	fs.Var(&members, "member", "a member's key (repeat)")
	rotate := fs.Bool("rotate-on-join", true, "adding a member begins an epoch")
	every := rotateEveryFlag{}
	fs.Var(&every, "rotate-every", "the epoch age limit in blocks, 0 for none (default 4320, about 30 days)")
	exp := fs.Duration("expiry", defaultExpiry, "how long each new grant runs")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *exp <= 0 {
		return usage("group create <name> [-member KEY]... [-rotate-every BLOCKS]")
	}
	if pos[0] == "" || len(pos[0]) > borgrec.MaxName {
		return usage("group name %q: 1 to %d bytes", pos[0], borgrec.MaxName)
	}
	if pos[0] == principalchain.IndexGroupName {
		return usage("group name %q is reserved: a principal chain finds its index group by that name", pos[0])
	}
	keys, err := parseKeys(members)
	if err != nil {
		return err
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		id, err := borgrec.NewGroupID(rand.Reader)
		if err != nil {
			return nil, nil, nil, err
		}
		if err := o.grantMissing(ctx, keys, *exp); err != nil {
			return nil, nil, nil, err
		}
		if err := o.epoch(ctx, group{id: id, name: pos[0], members: keys, add: keys, rotateOnJoin: *rotate, rotateEvery: every.v}); err != nil {
			return nil, nil, nil, err
		}
		return o.next(ctx)
	})
}

func cmdGroupRotate(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "group rotate")
	all := fs.Bool("all", false, "every group: after a handover or a recovery")
	every := rotateEveryFlag{}
	fs.Var(&every, "rotate-every", "set the epoch age limit in blocks, 0 for none (default: kept)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if (len(pos) != 1) == !*all {
		return usage("group rotate (<group> | -all) [-rotate-every BLOCKS]")
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		var ids [][borgrec.GroupIDLen]byte
		if *all {
			if ids, err = o.org.GroupIDs(); err != nil {
				return nil, nil, nil, incomplete("groups: %v", err)
			}
		} else {
			id, _, err := o.findGroup(ctx, pos[0])
			if err != nil {
				return nil, nil, nil, err
			}
			ids = append(ids, id)
		}
		for _, id := range ids {
			st, err := o.org.Group(ctx, id)
			if err != nil {
				return nil, nil, nil, incomplete("group %x: %v", id, err)
			}
			if err := o.epoch(ctx, group{id: id, st: st, members: st.Members, rotateEvery: rotateEveryFor(*all, st.Tip, every.v)}); err != nil {
				return nil, nil, nil, err
			}
		}
		if len(ids) == 0 {
			g.out("nothing to do: no group")
			return nil, nil, nil, nil
		}
		return o.next(ctx)
	})
}

// rotateEveryFor is the age limit group rotate writes: v as given, except
// that -all leaves the index group's as it is (none, by design: only its
// members seal to it).
func rotateEveryFor(all bool, t *borgrec.Group, v *uint64) *uint64 {
	if all && t.Name == principalchain.IndexGroupName {
		return nil
	}
	return v
}

func cmdGroupList(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "group list")
	if _, err := parseFlags(fs, args); err != nil {
		return err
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
	ids, err := org.GroupIDs()
	if err != nil {
		return incomplete("groups: %v", err)
	}
	// the root's custody key is marked: the tooling keeps it in every group
	custody, err := borgrec.CustodyKey(org.Walk.TipOrg.Org)
	if err != nil {
		return err
	}
	for _, id := range ids {
		st, err := org.Group(ctx, id)
		if err != nil {
			g.out("%x unreadable: %v", id, err)
			continue
		}
		g.out("%x %s epoch %d", id, st.Tip.Name, st.Tip.Epoch)
		for _, m := range st.Members {
			if bytes.Equal(m, custody) {
				g.out("  %x custody", m)
			} else {
				g.out("  %x", m)
			}
		}
	}
	return nil
}

func cmdSignerAdd(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "signer add")
	var perms strs
	fs.Var(&perms, "permission", "a permission the signer holds (repeat)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || len(perms) == 0 {
		return usage("signer add <key> -permission P...")
	}
	key, err := parseKey(pos[0])
	if err != nil {
		return err
	}
	for _, p := range perms {
		if _, err := borgrec.CheckSignerPermission(p); err != nil {
			return usage("permission %q: %v", p, err)
		}
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		t := o.org.Walk.TipOrg
		if t.Recovery == nil {
			return nil, nil, nil, refused("the organization has no recovery key: no signer is named without one")
		}
		if engine2.Position(t.Signers, key) > 0 {
			return nil, nil, nil, refused("%x is a signer already", key)
		}
		rec, tip, anchor, err := o.next(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		ps := append([]string(nil), perms...)
		sort.Strings(ps)
		rec.Signers = append(rec.Signers, borgrec.Signer{Key: key, Permissions: ps})
		sort.Slice(rec.Signers, func(i, j int) bool { return bytes.Compare(rec.Signers[i].Key, rec.Signers[j].Key) < 0 })
		rec.Quorum = 1
		o.notes = append(o.notes, fmt.Sprintf("signer   %x", key))
		return rec, tip, anchor, nil
	})
}

func cmdSignerDrop(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "signer drop")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("signer drop <key>")
	}
	key, err := parseKey(pos[0])
	if err != nil {
		return err
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		if engine2.Position(o.org.Walk.TipOrg.Signers, key) == 0 {
			return nil, nil, nil, refused("%x is not a signer", key)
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
		rec.Signers = keep
		if len(keep) == 0 {
			rec.Quorum = 0
		} else {
			rec.Quorum = 1
		}
		o.notes = append(o.notes, fmt.Sprintf("dropped  %x", key))
		return rec, tip, anchor, nil
	})
}

func cmdClose(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "close")
	confirm := fs.String("confirm", "", "the word "+closeWord+": closing cannot be undone")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usage("close -confirm %s", closeWord)
	}
	if *confirm != closeWord {
		return refused("closing the chain cannot be undone: give -confirm %s", closeWord)
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		tip, err := o.tx(ctx, o.org.Walk.Tip)
		if err != nil {
			return nil, nil, nil, err
		}
		anchor, err := o.tx(ctx, o.org.Walk.Root())
		if err != nil {
			return nil, nil, nil, err
		}
		rec, err := engine2.CloseRecord(tip, o.org.Walk.TipOrg, o.org.Sets.State)
		if err != nil {
			return nil, nil, nil, err
		}
		// CloseRecord applied its own lists: send applies none more.
		o.lists = engine2.Lists{}
		o.closing = true
		return rec, tip, anchor, nil
	})
}
