package borgrec

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/record"
)

// Page record keys, after the head.
const (
	IKGroup   = 4
	IKEpoch   = 5
	IKNonce   = 6
	IKSealed  = 7
	IKCreated = 8
	ikLast    = IKCreated
)

// Sealed index sizes.
const (
	// PagePlainLen is a page's plaintext: one canonical CBOR map, then zero
	// bytes.
	PagePlainLen = 3840
	// PageSealedLen is the plaintext under AES-256-GCM with its 16-byte tag.
	PageSealedLen = PagePlainLen + 16
	// PageNonceLen is the GCM nonce, random per page.
	PageNonceLen = 12
	// MaxIndexEntry is the most bytes one encoded entry takes.
	MaxIndexEntry = 330
	// MaxApp, MaxUnit and MaxLabel bound an entry's texts.
	MaxApp   = 16
	MaxUnit  = 128
	MaxLabel = 128
	// IndexGrid is the default commit grid: a committer seals and commits
	// what is queued only after a block whose height is a multiple of it.
	IndexGrid = 36
)

// Index entry keys.
const (
	EKApp   = 0
	EKUnit  = 1
	EKKey   = 2
	EKLabel = 3
	EKAdded = 4
)

// Page is one page of the sealed index: entries sealed to the index group's
// epoch key. Every page has the same size, so a page says nothing of how
// much it holds.
type Page struct {
	Head                       // keys 1 to 3
	Group   [GroupIDLen]byte   // key 4, the index group
	Epoch   uint64             // key 5, the sealing epoch
	Nonce   [PageNonceLen]byte // key 6
	Sealed  []byte             // key 7, exactly PageSealedLen bytes
	Created uint64             // key 8, Unix seconds, a claim
	Extra   cbor.Map           // integer keys above 8, preserved and ignored
}

// Validate applies every rule that needs only the record itself.
func (p *Page) Validate() error {
	if err := record.CheckExtra(p.Extra, ikLast, ikLast+1); err != nil {
		return err
	}
	if err := p.check(); err != nil {
		return err
	}
	if err := record.InRange(p.Epoch, 0, MaxEpoch, "epoch"); err != nil {
		return err
	}
	if len(p.Sealed) != PageSealedLen {
		return fmt.Errorf("%w: sealed is %d bytes, not %d", ErrPage, len(p.Sealed), PageSealedLen)
	}
	return record.InRange(p.Created, 1, MaxTime, "created")
}

// Encode writes the page record in canonical CBOR.
func (p *Page) Encode() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	m := append(p.pairs(MagicPage),
		cbor.Pair{Key: uint64(IKGroup), Val: append([]byte(nil), p.Group[:]...)},
		cbor.Pair{Key: uint64(IKEpoch), Val: p.Epoch},
		cbor.Pair{Key: uint64(IKNonce), Val: append([]byte(nil), p.Nonce[:]...)},
		cbor.Pair{Key: uint64(IKSealed), Val: append([]byte(nil), p.Sealed...)},
		cbor.Pair{Key: uint64(IKCreated), Val: p.Created},
	)
	return record.Encode(m, p.Extra, MaxCarrierRecord)
}

// DecodePage parses a page record in the refusal order.
func DecodePage(b []byte) (*Page, error) {
	f, err := decodeRecord(b, MaxCarrierRecord, ikLast, MagicPage)
	if err != nil {
		return nil, err
	}
	p := &Page{Extra: f.Extra}
	if p.Head, err = f.head(); err != nil {
		return nil, err
	}
	g, err := f.BytesN(IKGroup, GroupIDLen)
	if err != nil {
		return nil, err
	}
	copy(p.Group[:], g)
	if p.Epoch, err = f.Uint(IKEpoch, 0, MaxEpoch); err != nil {
		return nil, err
	}
	n, err := f.BytesN(IKNonce, PageNonceLen)
	if err != nil {
		return nil, err
	}
	copy(p.Nonce[:], n)
	if p.Sealed, err = f.Bytes(IKSealed); err != nil {
		return nil, err
	}
	if len(p.Sealed) != PageSealedLen {
		return nil, fmt.Errorf("%w: sealed is %d bytes, not %d", ErrPage, len(p.Sealed), PageSealedLen)
	}
	if p.Created, err = f.Uint(IKCreated, 1, MaxTime); err != nil {
		return nil, err
	}
	return p, nil
}

// SealingKey is the key a page is sealed under: HKDF-SHA-256 of the index
// group's epoch key, with no salt and the info
//
//	"borg index v2" || group || epoch (4 bytes, big endian)
//
// 32 bytes out. The epoch key is the 32-byte value the group's wraps
// release.
func SealingKey(epochKey [32]byte, group [GroupIDLen]byte, epoch uint32) ([32]byte, error) {
	info := append([]byte(IndexInfo), group[:]...)
	info = binary.BigEndian.AppendUint32(info, epoch)
	k, err := hkdf.Key(sha256.New, epochKey[:], nil, string(info), 32)
	if err != nil {
		return [32]byte{}, err
	}
	return [32]byte(k), nil
}

func pageAEAD(key [32]byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// IndexEntry is one unit a principal has made: which app, the unit's
// identifier in that app's form, its public key, and the context label the
// key is derived from.
type IndexEntry struct {
	App   string // key 0, 1 to 16 bytes
	Unit  string // key 1, 1 to 128 bytes
	Key   []byte // key 2, the unit's public key
	Label string // key 3, 1 to 128 bytes
	Added uint64 // key 4
}

func (e *IndexEntry) check() error {
	text := func(s string, limit int) bool { return len(s) >= 1 && len(s) <= limit && utf8.ValidString(s) }
	if !text(e.App, MaxApp) || !text(e.Unit, MaxUnit) || !text(e.Label, MaxLabel) || e.Added > MaxSafe {
		return fmt.Errorf("%w: an entry's fields break their bounds", ErrPage)
	}
	if CheckIdentity(e.Key) != nil {
		return fmt.Errorf("%w: an entry's key", ErrPage)
	}
	return nil
}

func (e *IndexEntry) value() cbor.Value {
	return cbor.Map{
		{Key: uint64(EKApp), Val: e.App},
		{Key: uint64(EKUnit), Val: e.Unit},
		{Key: uint64(EKKey), Val: append([]byte(nil), e.Key...)},
		{Key: uint64(EKLabel), Val: e.Label},
		{Key: uint64(EKAdded), Val: e.Added},
	}
}

// before is the packing order: by app, then unit, as bytes.
func (e *IndexEntry) before(o *IndexEntry) bool {
	if e.App != o.App {
		return e.App < o.App
	}
	return e.Unit < o.Unit
}

func checkOrder(entries []IndexEntry) error {
	for i := range entries {
		if err := entries[i].check(); err != nil {
			return err
		}
		if i > 0 && !entries[i-1].before(&entries[i]) {
			return fmt.Errorf("%w: entries are not ascending by app and unit", ErrPage)
		}
	}
	return nil
}

// encodeEntries is a page's CBOR: the map {0: [entries]}, before padding.
func encodeEntries(entries []IndexEntry) ([]byte, error) {
	a := make([]cbor.Value, len(entries))
	for i := range entries {
		a[i] = entries[i].value()
	}
	return cbor.Encode(cbor.Map{{Key: uint64(0), Val: a}})
}

// PagePlain is a page's plaintext: the canonical CBOR map {0: entries},
// entries ascending by (app, unit), zero-padded to PagePlainLen.
func PagePlain(entries []IndexEntry) ([]byte, error) {
	if err := checkOrder(entries); err != nil {
		return nil, err
	}
	b, err := encodeEntries(entries)
	if err != nil {
		return nil, err
	}
	if len(b) > PagePlainLen {
		return nil, fmt.Errorf("%w: %d bytes of entries in a page of %d", ErrPage, len(b), PagePlainLen)
	}
	return append(b, make([]byte, PagePlainLen-len(b))...), nil
}

// ParsePlain reads a page's plaintext: exactly PagePlainLen bytes, one
// canonical CBOR map {0: entries} followed by zero bytes only, the entries
// within their bounds and ascending.
func ParsePlain(b []byte) ([]IndexEntry, error) {
	if len(b) != PagePlainLen {
		return nil, fmt.Errorf("%w: plaintext is %d bytes", ErrPage, len(b))
	}
	// The item ends at or after the last non-zero byte; its own last bytes
	// can be zero (an added of 0, or of a multiple of 256), at most 8.
	end := len(bytes.TrimRight(b, "\x00"))
	var v cbor.Value
	var err error
	for n := end; n <= end+8 && n <= len(b); n++ {
		if v, err = cbor.DecodeValue(b[:n]); err == nil {
			break
		}
	}
	bad := fmt.Errorf("%w: plaintext is not the map {0: entries} and zero padding", ErrPage)
	m, ok := v.(cbor.Map)
	if err != nil || !ok || len(m) != 1 || m[0].Key != uint64(0) {
		return nil, bad
	}
	a, ok := m[0].Val.([]cbor.Value)
	if !ok {
		return nil, bad
	}
	out := make([]IndexEntry, len(a))
	for i, x := range a {
		em, ok := x.(cbor.Map)
		if !ok || len(em) != 5 {
			return nil, bad
		}
		f, err := record.Split(em, EKAdded)
		if err != nil {
			return nil, bad
		}
		e := &out[i]
		if e.App, err = f.Text(EKApp); err != nil {
			return nil, bad
		}
		if e.Unit, err = f.Text(EKUnit); err != nil {
			return nil, bad
		}
		if e.Key, err = f.BytesN(EKKey, 33); err != nil {
			return nil, bad
		}
		if e.Label, err = f.Text(EKLabel); err != nil {
			return nil, bad
		}
		if e.Added, err = f.Uint(EKAdded, 0, MaxSafe); err != nil {
			return nil, bad
		}
	}
	if err := checkOrder(out); err != nil {
		return nil, err
	}
	return out, nil
}

// aad is a page's additional data: hall || origin. A page opens only as a
// page of its own organization.
func (p *Page) aad() []byte { return append([]byte(p.Hall), p.Origin[:]...) }

// Seal seals entries into p.Sealed under the sealing key of the page's
// group and epoch, with the page's nonce and additional data hall ||
// origin.
func (p *Page) Seal(epochKey [32]byte, entries []IndexEntry) error {
	plain, err := PagePlain(entries)
	if err != nil {
		return err
	}
	key, err := SealingKey(epochKey, p.Group, uint32(p.Epoch))
	if err != nil {
		return err
	}
	a, err := pageAEAD(key)
	if err != nil {
		return err
	}
	p.Sealed = a.Seal(nil, p.Nonce[:], plain, p.aad())
	return nil
}

// Open opens a page with the epoch key of its group and epoch.
func (p *Page) Open(epochKey [32]byte) ([]IndexEntry, error) {
	key, err := SealingKey(epochKey, p.Group, uint32(p.Epoch))
	if err != nil {
		return nil, err
	}
	a, err := pageAEAD(key)
	if err != nil {
		return nil, err
	}
	plain, err := a.Open(nil, p.Nonce[:], p.Sealed, p.aad())
	if err != nil {
		return nil, fmt.Errorf("%w: the page does not open under this epoch key", ErrPage)
	}
	return ParsePlain(plain)
}

// Pack is the canonical packing: the entries, sorted by (app, unit) as
// bytes, fill pages in order, each page taking entries until the next would
// not fit in PagePlainLen. Two entries of one (app, unit) are refused. No
// entries is no page.
func Pack(entries []IndexEntry) ([][]IndexEntry, error) {
	sorted := append([]IndexEntry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].before(&sorted[j]) })
	if err := checkOrder(sorted); err != nil {
		return nil, err
	}
	var pages [][]IndexEntry
	for start := 0; start < len(sorted); {
		end := start + 1
		for end < len(sorted) {
			b, err := encodeEntries(sorted[start : end+1])
			if err != nil {
				return nil, err
			}
			if len(b) > PagePlainLen {
				break
			}
			end++
		}
		pages = append(pages, sorted[start:end])
		start = end
	}
	return pages, nil
}
