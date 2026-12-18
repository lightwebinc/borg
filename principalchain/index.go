package principalchain

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/principal"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/reader"
)

// IndexGroupName is the index group's name: the group whose epoch key
// seals the organization's index pages (spec 14.1).
const IndexGroupName = "index"

// ErrNotRootEpoch is an index epoch the root issued no current wrap of.
var ErrNotRootEpoch = errors.New("principalchain: the root issued no wrap of the index epoch")

// ErrDuplicate is a Commit naming one (app, unit) twice.
var ErrDuplicate = errors.New("principalchain: an entry named twice")

// ErrLostRace is a Commit whose step another step beat to the tip.
var ErrLostRace = errors.New("principalchain: another step took the tip first")

// ErrNoIndexGroup is an organization with no readable index group.
var ErrNoIndexGroup = errors.New("principalchain: no index group")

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

// full is the whole wallet behind k: wraps are encrypted through it.
func full(k *engine2.Keys) (wallet.Interface, error) {
	w, ok := k.W.(wallet.Interface)
	if !ok {
		return nil, errors.New("principalchain: the key's wallet cannot encrypt")
	}
	return w, nil
}

// devicePerms are what a device signer holds: DevicePermissions and the
// index group's own, ascending.
func devicePerms(gid [borgrec.GroupIDLen]byte) []string {
	ps := append(append([]string(nil), principal.DevicePermissions...), borgrec.PermGroup(gid[:]))
	sort.Strings(ps)
	return ps
}

// publish makes a carrier of rec by issuer, submitted to the hall's hosts
// (a pending submission is the engine's to finish), and checks it.
func (c *Chain) publish(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, issuer *engine2.Keys, rec []byte) (*borgrec.Carrier, error) {
	tx, tree, err := c.e.Publish(ctx, hall, origin, issuer, rec)
	if err != nil && !errors.Is(err, engine2.ErrPending) {
		return nil, err
	}
	return borgrec.CheckCarrierTx(tx, tree)
}

// wrap publishes a wrap record by issuer releasing k of epoch to members.
func (c *Chain) wrap(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, issuer *engine2.Keys,
	gid [borgrec.GroupIDLen]byte, epoch uint32, eid, k [32]byte, members [][]byte) ([32]byte, error) {
	w := &borgrec.WrapRecord{Head: borgrec.Head{Hall: hall, Origin: origin, Issuer: issuer.Pub()}, Group: gid, Epoch: uint64(epoch), EpochID: eid}
	for _, m := range sortKeys(members) {
		pub, err := ec.PublicKeyFromBytes(m)
		if err != nil {
			return [32]byte{}, err
		}
		iw, err := full(issuer)
		if err != nil {
			return [32]byte{}, err
		}
		e, err := borgrec.Wrap(ctx, iw, issuer.Pub(), pub, eid, epoch, k)
		if err != nil {
			return [32]byte{}, err
		}
		w.Entries = append(w.Entries, e)
	}
	rec, err := w.Encode()
	if err != nil {
		return [32]byte{}, err
	}
	cr, err := c.publish(ctx, hall, origin, issuer, rec)
	if err != nil {
		return [32]byte{}, err
	}
	return cr.Commitment, nil
}

// group publishes the group record g by issuer and returns its groups
// entry.
func (c *Chain) group(ctx context.Context, issuer *engine2.Keys, g *borgrec.Group) (borgrec.Entry, error) {
	rec, err := g.Encode()
	if err != nil {
		return borgrec.Entry{}, err
	}
	cr, err := c.publish(ctx, g.Hall, g.Origin, issuer, rec)
	if err != nil {
		return borgrec.Entry{}, err
	}
	k, e, ok := cr.Entry()
	if !ok || k != borgrec.SetGroups {
		return borgrec.Entry{}, errors.New("principalchain: the group carrier commits to no groups entry")
	}
	return e, nil
}

func sortKeys(ks [][]byte) [][]byte {
	out := make([][]byte, len(ks))
	for i, k := range ks {
		out[i] = append([]byte(nil), k...)
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i], out[j]) < 0 })
	return out
}

// newIndexGroup makes the index group of a new organization: epoch 0 with
// a fresh key, the root's custody key and the device its members, the key
// wrapped to both by the root. It returns the group and its groups entry.
func (c *Chain) newIndexGroup(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, rk *engine2.Keys, device *ec.PublicKey) ([borgrec.GroupIDLen]byte, borgrec.Entry, error) {
	var none borgrec.Entry
	gid, err := borgrec.NewGroupID(rand.Reader)
	if err != nil {
		return gid, none, err
	}
	custody, err := borgrec.CustodyKey(rk.Pub())
	if err != nil {
		return gid, none, err
	}
	k, err := epochKey()
	if err != nil {
		return gid, none, err
	}
	commit := borgrec.Commitment(k)
	eid := borgrec.EpochID(hall, origin, gid, 0, commit)
	recv, err := borgrec.ReceivingKey(k, hall, origin, gid, 0)
	if err != nil {
		return gid, none, err
	}
	members := sortKeys([][]byte{custody, device.Compressed()})
	w, err := c.wrap(ctx, hall, origin, rk, gid, 0, eid, k, members)
	if err != nil {
		return gid, none, err
	}
	// RotateEvery 0: the index group is sealed to by its own members only,
	// never by a sender, so no receiving key ages out.
	g := &borgrec.Group{Head: borgrec.Head{Hall: hall, Origin: origin, Issuer: rk.Pub()}, Group: gid, Name: IndexGroupName,
		Commitment: commit, Add: members, Count: uint64(len(members)), Members: borgrec.MembersRoot(members),
		Wraps: [][32]byte{w}, Created: uint64(c.now().Unix()), Receive: recv.PubKey().Compressed()} //nolint:gosec // a time after 1970
	e, err := c.group(ctx, rk, g)
	return gid, e, err
}

// indexGroup is the organization's index group: the one group named
// IndexGroupName that reads whole.
func indexGroup(ctx context.Context, org *reader.Org) ([borgrec.GroupIDLen]byte, *borgrec.GroupState, error) {
	ids, err := org.GroupIDs()
	if err != nil {
		return [borgrec.GroupIDLen]byte{}, nil, err
	}
	for _, id := range ids {
		st, err := org.Group(ctx, id)
		if err != nil || st.Tip == nil || st.Tip.Name != IndexGroupName {
			continue
		}
		return id, st, nil
	}
	return [borgrec.GroupIDLen]byte{}, nil, ErrNoIndexGroup
}

// joinIndexGroup adds device to the index group in its current epoch, so
// the device reads every page of the epoch. The root reads the epoch key
// from a current wrap it issued (borgrec.UnwrapIssuerSide), through its
// wallet: the key never leaves it. It returns the group and the next
// record's groups entry, or ok false when the device is a member already.
//
// What BRC-100 cannot do: open a wrap to the custody key that another key
// issued (an epoch a device began). That needs a decryption as the custody
// key, a child of the root, and BRC-100 decrypts only as the wallet's own
// identity. This adapter begins every index epoch with the root (Mint), so
// the root issued a current wrap of it; ErrNotRootEpoch otherwise.
func (c *Chain) joinIndexGroup(ctx context.Context, org *reader.Org, rk *engine2.Keys, device *ec.PublicKey) ([borgrec.GroupIDLen]byte, borgrec.Entry, bool, error) {
	var none borgrec.Entry
	gid, st, err := indexGroup(ctx, org)
	if err != nil {
		return gid, none, false, err
	}
	dev := device.Compressed()
	if st.Holds(dev) {
		return gid, none, false, nil
	}
	rw, err := full(rk)
	if err != nil {
		return gid, none, false, err
	}
	tip := st.Tip
	ws, err := org.Wraps(ctx, gid, tip.Epoch)
	if err != nil {
		return gid, none, false, err
	}
	var k [32]byte
	found := false
	for _, cw := range ws {
		if found || !bytes.Equal(cw.Record.Issuer, rk.Pub()) {
			continue
		}
		for _, e := range cw.Record.Entries {
			if k, err = borgrec.UnwrapIssuerSide(ctx, rw, e, rk.Pub(), tip.EpochID(), uint32(tip.Epoch), tip.Commitment); err == nil { //nolint:gosec // an epoch is at most 2^32-1
				found = true
				break
			}
		}
	}
	if !found {
		return gid, none, false, ErrNotRootEpoch
	}
	op := struct {
		Epoch   uint64
		EpochID [32]byte
		Key     [32]byte
	}{tip.Epoch, tip.EpochID(), k}
	w, err := c.wrap(ctx, org.Hall, org.Origin, rk, gid, uint32(op.Epoch), op.EpochID, op.Key, [][]byte{dev}) //nolint:gosec // an epoch is at most 2^32-1
	if err != nil {
		return gid, none, false, err
	}
	members := sortKeys(append(append([][]byte(nil), st.Members...), dev))
	g := &borgrec.Group{Head: borgrec.Head{Hall: org.Hall, Origin: org.Origin, Issuer: rk.Pub()}, Group: gid, Seq: tip.Seq + 1,
		Prev: st.Line[len(st.Line)-1].Commitment, Name: tip.Name, Epoch: tip.Epoch, EpochSeq: tip.EpochSeq, Commitment: tip.Commitment,
		Add: [][]byte{dev}, Count: uint64(len(members)), Members: borgrec.MembersRoot(members), RotateOnJoin: tip.RotateOnJoin,
		RotateEvery: tip.RotateEvery, Wraps: [][32]byte{w}, Created: uint64(c.now().Unix()), Receive: tip.Receive} //nolint:gosec // a time after 1970
	e, err := c.group(ctx, rk, g)
	return gid, e, err == nil, err
}

// pack sorts entries by (app, unit) and fills pages in order, each taking
// entries until the next would not fit (spec 14.2, the canonical packing).
func pack(es []borgrec.IndexEntry) ([][]borgrec.IndexEntry, error) {
	es = append([]borgrec.IndexEntry(nil), es...)
	sort.Slice(es, func(i, j int) bool {
		if es[i].App != es[j].App {
			return es[i].App < es[j].App
		}
		return es[i].Unit < es[j].Unit
	})
	var pages [][]borgrec.IndexEntry
	var cur []borgrec.IndexEntry
	for _, e := range es {
		next := append(append([]borgrec.IndexEntry(nil), cur...), e)
		if _, err := borgrec.PagePlain(next); err == nil {
			cur = next
			continue
		}
		if len(cur) == 0 {
			_, err := borgrec.PagePlain([]borgrec.IndexEntry{e})
			return nil, err
		}
		pages, cur = append(pages, cur), []borgrec.IndexEntry{e}
	}
	if len(cur) > 0 {
		pages = append(pages, cur)
	}
	return pages, nil
}

// Commit seals entries into pages under the index group's current epoch
// key, which device opens from its own wrap, publishes them by device, and
// commits them in one step signed by device. Pages are appended: the
// index is the union of the current pages (spec 14.2), so earlier pages
// stay as they are. Entries are one per (app, unit): a duplicate is
// ErrDuplicate.
//
// The pages go out before the step. When the step loses the race for the
// tip (another device's step spent it first), Commit is ErrLostRace and
// the pages stay uncommitted carriers: no token names them, so they cost
// their fees and nothing else, and the caller commits again on the new
// tip.
func (c *Chain) Commit(ctx context.Context, hall string, origin principal.Origin, device *ec.PrivateKey, entries []principal.Entry) error {
	if device == nil {
		return errors.New("principalchain: no device")
	}
	if len(entries) == 0 {
		return nil
	}
	if len(principal.Dedupe(entries)) != len(entries) {
		return ErrDuplicate
	}
	dk, err := engine2.FromPrivate(device)
	if err != nil {
		return err
	}
	// held first: a step waiting below may need it for a rebuild
	c.hold(dk)
	if err := c.waitingOn(hall, origin); err != nil {
		return err
	}
	org, err := c.read(ctx, hall, origin)
	if err != nil {
		return err
	}
	parent := org.Walk.TipOrg
	pos := engine2.Position(parent.Signers, dk.Pub())
	if pos == 0 {
		return errors.New("principalchain: the device is not a signer")
	}
	gid, _, err := indexGroup(ctx, org)
	if err != nil {
		return err
	}
	op, err := org.OpenCurrent(ctx, dk.W.(wallet.Interface), dk.Pub(), gid) //nolint:forcetypeassert // FromPrivate's wallet is a whole one
	if err != nil {
		return fmt.Errorf("principalchain: the device opens no index epoch: %w", err)
	}
	ies := make([]borgrec.IndexEntry, len(entries))
	for i, e := range entries {
		ies[i] = borgrec.IndexEntry{App: e.App, Unit: e.Unit, Key: e.Key, Label: e.Label, Added: e.Added}
	}
	pages, err := pack(ies)
	if err != nil {
		return err
	}
	tip, err := c.tx(ctx, hall, org.Walk.Tip)
	if err != nil {
		return err
	}
	var l engine2.Lists
	for _, es := range pages {
		p := &borgrec.Page{Head: borgrec.Head{Hall: hall, Origin: org.Origin, Issuer: dk.Pub()}, Group: gid, Epoch: op.Epoch,
			Created: uint64(c.now().Unix())} //nolint:gosec // a time after 1970
		if _, err := rand.Read(p.Nonce[:]); err != nil {
			return err
		}
		if err := p.Seal(op.Key, es); err != nil {
			return err
		}
		rec, err := p.Encode()
		if err != nil {
			return err
		}
		cr, err := c.publish(ctx, hall, org.Origin, dk, rec)
		if err != nil {
			return err
		}
		k, e, ok := cr.Entry()
		if !ok || k != borgrec.SetIndex {
			return errors.New("principalchain: the page carrier commits to no index entry")
		}
		l.Put(borgrec.SetIndex, e)
	}
	o := engine2.NextStep(tip, parent, pos)
	if _, err := l.Apply(o, org.Sets.State); err != nil {
		return err
	}
	st, err := c.e.Step(ctx, tip, parent, o, dk)
	if err != nil {
		return err
	}
	sendErr := sent(c.e.SendToken(ctx, hall, org.Origin, st, tip))
	// a loss is proven by the tip's spender, whatever the send answered
	if by, spent, err := c.o.Net.SpentBy(ctx, *tip.TxID(), borgrec.VoutToken); err == nil && spent && by != *st.TxID() {
		return fmt.Errorf("%w: the tip went to %s", ErrLostRace, by)
	}
	return sendErr
}

// Index is the organization's index as the device reads it: the union of
// the current pages it opens, by (app, unit), the latest added kept.
func (c *Chain) Index(ctx context.Context, hall string, origin principal.Origin, device *ec.PrivateKey) ([]principal.Entry, error) {
	dk, err := engine2.FromPrivate(device)
	if err != nil {
		return nil, err
	}
	org, err := c.read(ctx, hall, origin)
	if err != nil {
		return nil, err
	}
	gid, _, err := indexGroup(ctx, org)
	if err != nil {
		return nil, err
	}
	keys := map[uint64][32]byte{}
	var out []principal.Entry
	for _, e := range org.Sets.State[borgrec.SetIndex].Entries() {
		cr := org.Carrier(ctx, borgrec.SetIndex, e)
		if cr == nil || cr.Page == nil || cr.Page.Group != gid {
			continue
		}
		k, ok := keys[cr.Page.Epoch]
		if !ok {
			op, err := org.Open(ctx, dk.W.(wallet.Interface), dk.Pub(), gid, cr.Page.Epoch) //nolint:forcetypeassert // FromPrivate's wallet is a whole one
			if err != nil {
				continue // an epoch this device was never given
			}
			k, keys[cr.Page.Epoch] = op.Key, op.Key
		}
		es, err := cr.Page.Open(k)
		if err != nil {
			return nil, err
		}
		for _, ie := range es {
			out = append(out, principal.Entry{App: ie.App, Unit: ie.Unit, Key: ie.Key, Label: ie.Label, Added: ie.Added})
		}
	}
	return principal.Dedupe(byAdded(out)), nil
}

// byAdded orders entries by Added, so Dedupe keeps the latest.
func byAdded(es []principal.Entry) []principal.Entry {
	sort.SliceStable(es, func(i, j int) bool { return es[i].Added < es[j].Added })
	return es
}
