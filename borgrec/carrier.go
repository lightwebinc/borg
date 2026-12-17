package borgrec

import (
	"bytes"
	"context"
	"fmt"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/carrier"
	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/chaintoken"
	"github.com/lightwebinc/bcommon/pushdrop"
	"github.com/lightwebinc/bcommon/record"
)

// The keys every carrier record begins with.
const (
	CKMagic  = 0
	CKHall   = 1
	CKOrigin = 2
	CKIssuer = 3
)

// Head is what every carrier record carries: the hall, the organization it
// belongs to (by origin) and the key that issued it, which owns the carrier.
type Head struct {
	Hall   string          // key 1
	Origin [OriginLen]byte // key 2
	Issuer []byte          // key 3
}

func (h *Head) check() error {
	if err := CheckHall(h.Hall); err != nil {
		return err
	}
	return checkOrgKey(h.Issuer)
}

// Of reports whether the record belongs to the organization [hall, origin].
// A reader ignores a committed carrier of another organization.
func (h *Head) Of(hall string, origin [OriginLen]byte) bool {
	return h.Hall == hall && h.Origin == origin
}

func (h *Head) pairs(magic []byte) cbor.Map {
	return cbor.Map{
		{Key: uint64(CKMagic), Val: magic},
		{Key: uint64(CKHall), Val: h.Hall},
		{Key: uint64(CKOrigin), Val: append([]byte(nil), h.Origin[:]...)},
		{Key: uint64(CKIssuer), Val: append([]byte(nil), h.Issuer...)},
	}
}

func (f *fields) head() (Head, error) {
	var h Head
	var err error
	if h.Hall, err = f.Text(CKHall); err != nil {
		return h, err
	}
	if err := CheckHall(h.Hall); err != nil {
		return h, err
	}
	b, err := f.BytesN(CKOrigin, OriginLen)
	if err != nil {
		return h, err
	}
	copy(h.Origin[:], b)
	if h.Issuer, err = f.BytesN(CKIssuer, -1); err != nil {
		return h, err
	}
	return h, checkOrgKey(h.Issuer)
}

// CarrierLockTime is a carrier's nLockTime: with a non-final input it is
// never mined.
const CarrierLockTime = carrier.LockTime

// CarrierScript is a carrier's one output: the record in a PushDrop locked
// to derive(issuer, "carrier"), with the field signature.
func CarrierScript(issuer, rec, sig []byte) ([]byte, error) {
	k, err := derive(CarrierDerivation, issuer)
	if err != nil {
		return nil, err
	}
	return pushdrop.Script(k, [][]byte{rec}, sig), nil
}

// Carrier is a carrier read from a submission's bytes.
type Carrier struct {
	Kind Kind
	Head Head
	// Record is the record as encoded; Commitment the carrier's commitment,
	// which a token's set entry names; Funding the outpoint its input spends.
	Record     []byte
	Commitment [32]byte
	Funding    [OriginLen]byte
	// Exactly one of these is set, by Kind.
	Grant  *Grant
	Group  *Group
	Policy *Policy
	Wrap   *WrapRecord
	Page   *Page
}

// decodeCarrierRecord decodes rec as the record its magic claims.
func decodeCarrierRecord(k Kind, rec []byte) (*Carrier, error) {
	c := &Carrier{Kind: k, Record: rec}
	var err error
	switch k {
	case KindGrant:
		if c.Grant, err = DecodeGrant(rec); err == nil {
			c.Head = c.Grant.Head
		}
	case KindGroup:
		if c.Group, err = DecodeGroup(rec); err == nil {
			c.Head = c.Group.Head
		}
	case KindPolicy:
		if c.Policy, err = DecodePolicy(rec); err == nil {
			c.Head = c.Policy.Head
		}
	case KindWrap:
		if c.Wrap, err = DecodeWrap(rec); err == nil {
			c.Head = c.Wrap.Head
		}
	case KindPage:
		if c.Page, err = DecodePage(rec); err == nil {
			c.Head = c.Page.Head
		}
	default:
		return nil, fmt.Errorf("%w: the output is no carrier record", ErrShape)
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// CheckCarrierTx is every rule a carrier meets from the submission's bytes:
// the carrier and the funding tree whose output it spends. In order:
//
//  1. shape: one input, which spends an output of tree; one output of the
//     same value;
//  2. the record's own rules, for the record its magic claims;
//  3. never mined: nLockTime exactly 4102444800 and a non-final input;
//  4. the unlock: one minimal push of one strict signature with sighash
//     byte 0x41;
//  5. the lock: the script is, byte for byte, the PushDrop of the record
//     under derive(issuer, "carrier") with the field signature;
//  6. the field signature verifies under that key;
//  7. funding: the spent output is
//     <derive(issuer, "carrier")> OP_CHECKSIG <62 6f 02> OP_DROP, and the
//     input's signature verifies under that key. So only the issuer
//     publishes a carrier on its funding output;
//  8. a grant's content rules (revocation, certificate, reveal).
//
// For a group record at gseq above 0 the caller then holds it to its
// predecessor (CheckGroupTransition).
func CheckCarrierTx(tx, tree *transaction.Transaction) (*Carrier, error) {
	if len(tx.Inputs) != 1 || len(tx.Outputs) != 1 || tx.Outputs[0].LockingScript == nil {
		return nil, fmt.Errorf("%w: a carrier has one input and one output", ErrShape)
	}
	in, out := tx.Inputs[0], tx.Outputs[0]
	if tree == nil || in.SourceTXID == nil || [32]byte(*in.SourceTXID) != Txid(tree) || int(in.SourceTxOutIndex) >= len(tree.Outputs) {
		return nil, fmt.Errorf("%w: the input does not spend the funding tree given", ErrShape)
	}
	src := tree.Outputs[in.SourceTxOutIndex]
	if src.LockingScript == nil || src.Satoshis != out.Satoshis {
		return nil, fmt.Errorf("%w: the output's value is not the input's", ErrShape)
	}
	s := []byte(*out.LockingScript)
	f, ok := pushdrop.Fields(s)
	if !ok || len(f) != 2 {
		return nil, fmt.Errorf("%w: a carrier's output is its record and a signature", ErrLock)
	}
	c, err := decodeCarrierRecord(Classify(s), f[0])
	if err != nil {
		return nil, err
	}
	c.Commitment = carrier.Commitment(tx)
	c.Funding = inputOutpoint(in)
	if tx.LockTime != CarrierLockTime || in.SequenceNumber == transaction.MaxTxInSequenceNum {
		return nil, ErrMineable
	}
	if err := carrier.CheckUnlocking(tx); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnlock, err)
	}
	key, err := derive(CarrierDerivation, c.Head.Issuer)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(s, pushdrop.Script(key, [][]byte{f[0]}, f[1])) {
		return nil, ErrLock
	}
	if err := chaintoken.CheckDER(f[1]); err != nil {
		return nil, err
	}
	if !chaintoken.VerifyField(key, f[0], f[1]) {
		return nil, ErrFieldSig
	}
	if !bytes.Equal(*src.LockingScript, tagged(key, TagFunding)) {
		return nil, ErrFunding
	}
	if err := VerifyInput(tx, 0, *src.LockingScript, src.Satoshis, []*ec.PublicKey{key}); err != nil {
		return nil, err
	}
	if g := c.Grant; g != nil {
		if g.Revocation != c.Funding {
			return nil, ErrRevocation
		}
		if err := g.CheckCertificate(context.Background()); err != nil {
			return nil, err
		}
		if _, err := g.CheckReveal(); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Entry is the set and the entry a token commits this carrier by. A wrap
// has none: a group record names it.
func (c *Carrier) Entry() (SetKind, Entry, bool) {
	e := Entry{Commitment: c.Commitment}
	switch c.Kind {
	case KindGrant:
		e.Qualifier = RollQualifier(c.Head.Issuer)
		return SetRoll, e, true
	case KindPolicy:
		e.Qualifier = PolicyQualifier(byte(c.Policy.Kind), c.Policy.Role)
		return SetPolicy, e, true
	case KindGroup:
		e.Qualifier = GroupQualifier(c.Group.Group, uint32(c.Group.Epoch))
		return SetGroups, e, true
	case KindPage:
		return SetIndex, e, true
	}
	return 0, Entry{}, false
}

// Counts reports whether the carrier is what the entry e of set k of the
// organization [hall, origin] commits: the same commitment, a qualifier its
// own fields give, and that organization. A carrier that disagrees with its
// entry is not current, whatever its commitment.
func (c *Carrier) Counts(k SetKind, e Entry, hall string, origin [OriginLen]byte) bool {
	kind, own, ok := c.Entry()
	return ok && kind == k && own.Equal(e) && c.Head.Of(hall, origin)
}

// ReadCarrierRecord reads a carrier a reader holds as its record and its
// commitment, for the record its magic claims. It checks the record's own
// rules only: that the commitment is the carrier's is the proof the reader
// took the record by.
func ReadCarrierRecord(rec []byte, commitment [32]byte) (*Carrier, error) {
	k := KindNone
	for kind, magic := range map[Kind][]byte{KindGrant: MagicGrant, KindGroup: MagicGroup, KindPolicy: MagicPolicy, KindWrap: MagicWrap, KindPage: MagicPage} {
		if record.Claims(rec, magic) {
			k = kind
		}
	}
	c, err := decodeCarrierRecord(k, rec)
	if err != nil {
		return nil, err
	}
	c.Commitment = commitment
	return c, nil
}
