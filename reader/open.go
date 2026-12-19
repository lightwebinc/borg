package reader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
)

// Errors of the members' and senders' side of a group (spec 11.6, 12).
var (
	// ErrNoEpoch: the group's line holds no record of the epoch asked.
	ErrNoEpoch = errors.New("reader: the group has no record of that epoch")
	// ErrNoWrap: no current wrap of the epoch opens for this member.
	ErrNoWrap = errors.New("reader: no current wrap of the epoch opens for this member")
	// ErrReceive: the epoch key opened, and the receiving key its records
	// carry does not derive from it. The group is group-line for this
	// member, who raises it (spec 11.6): nothing is sealed to it.
	ErrReceive = errors.New("reader: the epoch's receiving key does not derive from its epoch key")
	// ErrEpochAge: the current epoch began more than rotateEvery blocks
	// before the reader's header tip, or its beginning is not on the path
	// this reader verified; a sender refuses it (spec 11.6).
	ErrEpochAge = errors.New("reader: the current epoch is past its age limit, or its age cannot be read")
)

// Opened is an epoch key a member opened, with what it is checked against.
type Opened struct {
	Group      [borgrec.GroupIDLen]byte
	Epoch      uint64
	EpochID    [32]byte
	Commitment [32]byte
	// Key is the epoch key k: a scalar whose commitment is Commitment.
	// Keep it in the member's borg client.
	Key [32]byte
	// Receiving is the epoch's receiving key, derived from Key and checked
	// against the public half the epoch's records carry.
	Receiving *ec.PrivateKey
	// Issuer is the wrap's issuer; Wrap the carrier commitment it came in.
	Issuer []byte
	Wrap   [32]byte
}

// epochRecord is the record of the line that began epoch e.
func epochRecord(st *borgrec.GroupState, e uint64) *borgrec.Group {
	for _, r := range st.Line {
		// The line rises by epoch, so the first record of e began it.
		if r.Record.Epoch == e {
			return r.Record
		}
	}
	return nil
}

// wrapCarrier is the wrap carrier whose commitment is c, read from the
// hosts and checked from its bytes.
func (o *Org) wrapCarrier(ctx context.Context, c [32]byte) *borgrec.WrapRecord {
	r := o.r
	r.mu.Lock()
	car, ok := r.carriers[c]
	r.mu.Unlock()
	if !ok {
		for _, h := range r.Hosts {
			tx, err := h.Carrier(ctx, o.Hall, o.Origin, c)
			if err != nil {
				o.Faults = append(o.Faults, err)
				continue
			}
			if tx == nil || len(tx.Inputs) != 1 {
				continue
			}
			got, err := borgrec.CheckCarrierTx(tx, tx.Inputs[0].SourceTransaction)
			if err != nil || got.Commitment != c {
				o.Faults = append(o.Faults, fmt.Errorf("reader: a carrier answered for %x does not verify", c[:8]))
				continue
			}
			r.mu.Lock()
			r.carriers[c] = got
			r.mu.Unlock()
			car, ok = got, true
			break
		}
	}
	// Nil unless a wrap; a wrap of another organization fails
	// CheckEpochRecord, which the caller applies.
	if !ok {
		return nil
	}
	return car.Wrap
}

// CurrentWrap is one current wrap record of an epoch, with its carrier's
// commitment.
type CurrentWrap struct {
	Commitment [32]byte
	Record     *borgrec.WrapRecord
}

// Wraps are the current wrap records of the group's epoch e: carriers a
// current record of that epoch names, by the same issuer, that verify and
// give the epoch's id (spec 12.2). A wrap no host answers is left out: it
// can only leave a member without the key.
func (o *Org) Wraps(ctx context.Context, id [borgrec.GroupIDLen]byte, e uint64) ([]CurrentWrap, error) {
	st, err := o.Group(ctx, id)
	if err != nil {
		return nil, err
	}
	return o.wraps(ctx, st, e)
}

func (o *Org) wraps(ctx context.Context, st *borgrec.GroupState, e uint64) ([]CurrentWrap, error) {
	desc := epochRecord(st, e)
	if desc == nil {
		return nil, ErrNoEpoch
	}
	var out []CurrentWrap
	seen := map[[32]byte]bool{}
	for _, r := range st.Line {
		if r.Record.Epoch != e {
			continue
		}
		for _, c := range r.Record.Wraps {
			if seen[c] {
				continue
			}
			seen[c] = true
			w := o.wrapCarrier(ctx, c)
			if w == nil || borgrec.CheckEpochRecord(desc, w) != nil || !st.Names(c, e, w.Issuer) {
				continue
			}
			out = append(out, CurrentWrap{Commitment: c, Record: w})
		}
	}
	return out, nil
}

// Missing are the group's members that no current wrap of the current
// epoch names: the members still to be released the key.
func (o *Org) Missing(ctx context.Context, id [borgrec.GroupIDLen]byte) ([][]byte, error) {
	st, err := o.Group(ctx, id)
	if err != nil {
		return nil, err
	}
	ws, err := o.wraps(ctx, st, st.Tip.Epoch)
	if err != nil {
		return nil, err
	}
	named := map[string]bool{}
	for _, w := range ws {
		for _, k := range w.Record.Recipients() {
			named[string(k)] = true
		}
	}
	var out [][]byte
	for _, m := range st.Members {
		if !named[string(m)] {
			out = append(out, m)
		}
	}
	return out, nil
}

// Open is the member's side (spec 12.2): it finds a current wrap of epoch
// e to me, decrypts it through the member's wallet with the issuer as
// counterparty, checks the key against the epoch's commitment, and checks
// that the receiving key the epoch's records carry derives from it. me is
// the member's identity key, as the wrap names it.
//
// The current epoch is open to its members; an earlier one only by a wrap
// of that epoch that a current record names: a release on the chain, never
// a default.
func (o *Org) Open(ctx context.Context, w wallet.Interface, me []byte, id [borgrec.GroupIDLen]byte, e uint64) (*Opened, error) {
	st, err := o.Group(ctx, id)
	if err != nil {
		return nil, err
	}
	desc := epochRecord(st, e)
	if desc == nil {
		return nil, ErrNoEpoch
	}
	ws, err := o.wraps(ctx, st, e)
	if err != nil {
		return nil, err
	}
	eid := desc.EpochID()
	var errs []error
	for _, cw := range ws {
		for _, entry := range cw.Record.Entries {
			ent, err := borgrec.ParseEntry(entry)
			if err != nil || !bytes.Equal(ent.Recipient, me) {
				continue
			}
			issuer, err := ec.PublicKeyFromBytes(cw.Record.Issuer)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			k, err := borgrec.Unwrap(ctx, w, entry, issuer, eid, uint32(e), desc.Commitment)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			recv, err := borgrec.ReceivingKey(k, o.Hall, o.Origin, id, uint32(e))
			if err != nil {
				return nil, err
			}
			for _, r := range st.Line {
				if r.Record.Epoch == e && !bytes.Equal(r.Record.Receive, recv.PubKey().Compressed()) {
					return nil, ErrReceive
				}
			}
			return &Opened{Group: id, Epoch: e, EpochID: eid, Commitment: desc.Commitment, Key: k, Receiving: recv,
				Issuer: append([]byte(nil), cw.Record.Issuer...), Wrap: cw.Commitment}, nil
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%w: %v", ErrNoWrap, errors.Join(errs...))
	}
	return nil, ErrNoWrap
}

// Receiving is what a sender seals to: the current epoch's public
// receiving key.
type Receiving struct {
	Group [borgrec.GroupIDLen]byte
	Epoch uint64
	Key   *ec.PublicKey
	// Began is the height of the first token of the path this read
	// verified whose groups set holds an entry of the epoch.
	Began uint32
}

// Receiving reads the key a sender seals the group to (spec 11.6): the
// group read whole from this read (so under section 7.3's freshness, and
// never below the highest gseq and epoch this reader has seen of it), its
// current epoch's receive, and the epoch's age against the reader's header
// tip. An epoch older than rotateEvery blocks, or one whose beginning is
// not on the verified path (it began before a root step this read does not
// walk; tooling rotates every group after a handover or recovery), is
// ErrEpochAge, wrapped with which. The read admits mined tokens only: a
// rotation not yet mined is not seen, and senders seal to the epoch before
// it until its block.
func (o *Org) Receiving(ctx context.Context, id [borgrec.GroupIDLen]byte) (*Receiving, error) {
	st, err := o.Group(ctx, id)
	if err != nil {
		return nil, err
	}
	tip := st.Tip
	key, err := ec.PublicKeyFromBytes(tip.Receive)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrReceive, err)
	}
	out := &Receiving{Group: id, Epoch: tip.Epoch, Key: key}
	began, found := o.Began(id, tip.Epoch)
	out.Began = began
	if tip.RotateEvery > 0 {
		// The read admits mined tokens only, so an epoch whose token is
		// not mined yet is not the tip here: senders seal to the one
		// before it until the block.
		switch {
		case !found:
			return nil, fmt.Errorf("%w: epoch %d began before a root step this read does not walk (a handover or a recovery); the group needs a rotation", ErrEpochAge, tip.Epoch)
		case o.TipHeight < out.Began:
			return nil, fmt.Errorf("%w: epoch %d began at height %d, above the header tip %d; try after the headers catch up", ErrEpochAge, tip.Epoch, out.Began, o.TipHeight)
		case uint64(o.TipHeight-out.Began) > tip.RotateEvery:
			return nil, fmt.Errorf("%w: epoch %d is %d blocks old, past its limit of %d; the group needs a rotation", ErrEpochAge, tip.Epoch, o.TipHeight-out.Began, tip.RotateEvery)
		}
	}
	return out, nil
}

// Began is the height of the token on the verified path that first
// committed the record beginning epoch e of group id: when the epoch
// began on the chain. ok is false when that token is not on the path this
// read walks (it came before a root step the read does not walk) or the
// epoch was never begun.
func (o *Org) Began(id [borgrec.GroupIDLen]byte, e uint64) (height uint32, ok bool) {
	if e > math.MaxUint32 {
		return 0, false
	}
	q := borgrec.GroupQualifier(id, uint32(e))
	for _, t := range o.path {
		for _, x := range t.org.Sets[borgrec.SetGroups].Add {
			if bytes.Equal(x.Qualifier, q) {
				return t.height, true
			}
		}
	}
	return 0, false
}

// OpenCurrent is Open for the group's current epoch: what a member that
// seals the group's pages, a principal committing its index, calls to get
// the epoch key (Opened.Key, for borgrec.Page.Seal or SealingKey) and the
// epoch it seals under.
func (o *Org) OpenCurrent(ctx context.Context, w wallet.Interface, me []byte, id [borgrec.GroupIDLen]byte) (*Opened, error) {
	st, err := o.Group(ctx, id)
	if err != nil {
		return nil, err
	}
	return o.Open(ctx, w, me, id, st.Tip.Epoch)
}
