package borgrec

import (
	"bytes"
	"fmt"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/record"
)

// Wrap record keys, after the head.
const (
	WKGroup   = 4
	WKEpoch   = 5
	WKEpochID = 6
	WKEntries = 7
	wkLast    = WKEntries
)

// WrapRecord is one wrap record: it releases one epoch's key to up to
// MaxEntries members, one BRC-78 wrap each, from the issuer. It is current
// when a current group record of the same group and epoch, with the same
// issuer, names its carrier.
type WrapRecord struct {
	Head                     // keys 1 to 3; the issuer is the releaser
	Group   [GroupIDLen]byte // key 4
	Epoch   uint64           // key 5
	EpochID [32]byte         // key 6
	Entries [][]byte         // key 7, WrapLen bytes each, ascending by recipient
	Extra   cbor.Map         // integer keys above 7, preserved and ignored
}

// Recipients returns each entry's recipient key, in record order.
func (w *WrapRecord) Recipients() [][]byte {
	out := make([][]byte, len(w.Entries))
	for i, e := range w.Entries {
		out[i] = e[37:70]
	}
	return out
}

func (w *WrapRecord) checkEntries() error {
	if len(w.Entries) < 1 || len(w.Entries) > MaxEntries {
		return fmt.Errorf("%w: entries", ErrList)
	}
	var last []byte
	for _, e := range w.Entries {
		ent, err := CheckEntry(e, w.Issuer, w.EpochID, uint32(w.Epoch))
		if err != nil {
			return err
		}
		if last != nil && bytes.Compare(last, ent.Recipient) >= 0 {
			return fmt.Errorf("%w: recipients not ascending", ErrEntry)
		}
		last = ent.Recipient
	}
	return nil
}

// Validate applies every rule that needs only the record itself.
func (w *WrapRecord) Validate() error {
	if err := record.CheckExtra(w.Extra, wkLast, wkLast+1); err != nil {
		return err
	}
	if err := w.check(); err != nil {
		return err
	}
	if err := record.InRange(w.Epoch, 0, MaxEpoch, "epoch"); err != nil {
		return err
	}
	return w.checkEntries()
}

// Encode writes the wrap record in canonical CBOR.
func (w *WrapRecord) Encode() ([]byte, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	m := append(w.pairs(MagicWrap),
		cbor.Pair{Key: uint64(WKGroup), Val: append([]byte(nil), w.Group[:]...)},
		cbor.Pair{Key: uint64(WKEpoch), Val: w.Epoch},
		cbor.Pair{Key: uint64(WKEpochID), Val: append([]byte(nil), w.EpochID[:]...)},
		cbor.Pair{Key: uint64(WKEntries), Val: valuesBytes(w.Entries)},
	)
	return record.Encode(m, w.Extra, MaxCarrierRecord)
}

// DecodeWrap parses a wrap record in the refusal order.
func DecodeWrap(p []byte) (*WrapRecord, error) {
	f, err := decodeRecord(p, MaxCarrierRecord, wkLast, MagicWrap)
	if err != nil {
		return nil, err
	}
	w := &WrapRecord{Extra: f.Extra}
	if w.Head, err = f.head(); err != nil {
		return nil, err
	}
	b, err := f.BytesN(WKGroup, GroupIDLen)
	if err != nil {
		return nil, err
	}
	copy(w.Group[:], b)
	if w.Epoch, err = f.Uint(WKEpoch, 0, MaxEpoch); err != nil {
		return nil, err
	}
	if b, err = f.BytesN(WKEpochID, 32); err != nil {
		return nil, err
	}
	copy(w.EpochID[:], b)
	a, err := f.Array(WKEntries, MaxEntries)
	if err != nil {
		return nil, err
	}
	w.Entries = make([][]byte, len(a))
	for i, e := range a {
		eb, ok := e.([]byte)
		if !ok {
			return nil, fmt.Errorf("%w: entry", ErrEntry)
		}
		w.Entries[i] = eb
	}
	if err := w.checkEntries(); err != nil {
		return nil, err
	}
	return w, nil
}
