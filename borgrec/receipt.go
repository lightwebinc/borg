package borgrec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/chaintoken"
	"github.com/lightwebinc/bcommon/pushdrop"
	"github.com/lightwebinc/bcommon/record"
)

// The verdict receipt (spec 17.1): what one decision rested on, signed by
// the deciding service's wallet.
const (
	// ReceiptProtocolName is the BRC-43 protocol of a receipt signature,
	// at security level 1, counterparty anyone: a checker derives the key
	// from the service's identity key alone.
	ReceiptProtocolName = "borg verdict receipt"
	// KeyReceipt is its key id.
	KeyReceipt = "receipt"
	// MaxReceipt bounds a receipt's bytes.
	MaxReceipt = 1024
	// MaxReason bounds a receipt's reason.
	MaxReason = 32
)

// MagicReceipt is key 0 of a receipt.
var MagicReceipt = []byte{'b', 'o', 'v', 0x02}

// ReceiptDerivation is the derivation a receipt is signed and checked
// under.
var ReceiptDerivation = pushdrop.Derivation{
	Protocol: wallet.Protocol{SecurityLevel: wallet.SecurityLevelEveryApp, Protocol: ReceiptProtocolName},
	KeyID:    KeyReceipt,
}

// Receipt keys.
const (
	RKMagic = iota
	RKHall
	RKOrigin
	RKBy
	RKSubject
	RKPermission
	RKAllow
	RKReason
	RKStatus
	RKRoot
	RKRootHeight
	RKTip
	RKHeaderHeight
	RKTime
	rkLast = RKTime
)

// ErrReceipt is a receipt whose fields break a rule of spec 17.1.
var ErrReceipt = errors.New("borgrec: receipt")

// Receipt is one verdict and what it rested on.
type Receipt struct {
	Hall         string          // key 1
	Origin       [OriginLen]byte // key 2, the organization decided in
	By           []byte          // key 3, the deciding service's identity key
	Subject      []byte          // key 4
	Permission   string          // key 5, as asked
	Allow        bool            // key 6
	Reason       string          // key 7
	Status       string          // key 8: live, halted or unverified
	Root         [32]byte        // key 9, the latest root token; zero when unverified
	RootHeight   uint64          // key 10; 0 when unverified
	Tip          [32]byte        // key 11, the canonical tip; zero when unverified
	HeaderHeight uint64          // key 12, the service's header tip at the read
	Time         uint64          // key 13, Unix seconds at the verdict
}

func checkReason(s string) error {
	if len(s) == 0 || len(s) > MaxReason {
		return fmt.Errorf("%w: reason length", ErrReceipt)
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && c != '-' {
			return fmt.Errorf("%w: reason %q", ErrReceipt, s)
		}
	}
	return nil
}

// Validate applies spec 17.1's rules.
func (r *Receipt) Validate() error {
	if err := CheckHall(r.Hall); err != nil {
		return err
	}
	if err := checkOrgKey(r.By); err != nil {
		return err
	}
	if err := CheckIdentity(r.Subject); err != nil {
		return err
	}
	if _, err := ParsePermission(r.Permission); err != nil {
		return err
	}
	if err := checkReason(r.Reason); err != nil {
		return err
	}
	switch r.Status {
	case StatusLive, StatusHalted:
		if r.Root == ([32]byte{}) || r.Tip == ([32]byte{}) || r.RootHeight == 0 {
			return fmt.Errorf("%w: a read chain names its root and tip", ErrReceipt)
		}
	case StatusUnverified:
		if r.Allow || r.Root != ([32]byte{}) || r.Tip != ([32]byte{}) || r.RootHeight != 0 {
			return fmt.Errorf("%w: an unverified read allows nothing and names no root", ErrReceipt)
		}
	default:
		return fmt.Errorf("%w: status %q", ErrReceipt, r.Status)
	}
	if r.Allow != (r.Reason == "allowed") {
		return fmt.Errorf("%w: an allow and only an allow has the reason allowed", ErrReceipt)
	}
	for _, n := range []struct {
		v, hi uint64
		k     int
	}{{r.RootHeight, MaxEpoch, RKRootHeight}, {r.HeaderHeight, MaxEpoch, RKHeaderHeight}, {r.Time, MaxTime, RKTime}} {
		if n.v > n.hi {
			return fmt.Errorf("%w: key %d", ErrRange, n.k)
		}
	}
	if r.Time == 0 {
		return fmt.Errorf("%w: key %d", ErrRange, RKTime)
	}
	if r.RootHeight > r.HeaderHeight {
		return fmt.Errorf("%w: the root is above the header tip", ErrReceipt)
	}
	return nil
}

// Encode is the receipt's bytes: canonical CBOR, keys 0 to 13, no other.
func (r *Receipt) Encode() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	m := cbor.Map{
		{Key: uint64(RKMagic), Val: append([]byte(nil), MagicReceipt...)},
		{Key: uint64(RKHall), Val: r.Hall},
		{Key: uint64(RKOrigin), Val: append([]byte(nil), r.Origin[:]...)},
		{Key: uint64(RKBy), Val: append([]byte(nil), r.By...)},
		{Key: uint64(RKSubject), Val: append([]byte(nil), r.Subject...)},
		{Key: uint64(RKPermission), Val: r.Permission},
		{Key: uint64(RKAllow), Val: r.Allow},
		{Key: uint64(RKReason), Val: r.Reason},
		{Key: uint64(RKStatus), Val: r.Status},
		{Key: uint64(RKRoot), Val: append([]byte(nil), r.Root[:]...)},
		{Key: uint64(RKRootHeight), Val: r.RootHeight},
		{Key: uint64(RKTip), Val: append([]byte(nil), r.Tip[:]...)},
		{Key: uint64(RKHeaderHeight), Val: r.HeaderHeight},
		{Key: uint64(RKTime), Val: r.Time},
	}
	return record.Encode(m, nil, MaxReceipt)
}

// DecodeReceipt reads a receipt's bytes. The bytes must be the receipt's
// own encoding, so a key above 13, or any other spelling, is refused.
func DecodeReceipt(b []byte) (*Receipt, error) {
	f, err := decodeRecord(b, MaxReceipt, rkLast, MagicReceipt)
	if err != nil {
		return nil, err
	}
	r := &Receipt{}
	if r.Hall, err = f.Text(RKHall); err != nil {
		return nil, err
	}
	o, err := f.BytesN(RKOrigin, OriginLen)
	if err != nil {
		return nil, err
	}
	copy(r.Origin[:], o)
	if r.By, err = f.BytesN(RKBy, 33); err != nil {
		return nil, err
	}
	if r.Subject, err = f.BytesN(RKSubject, 33); err != nil {
		return nil, err
	}
	if r.Permission, err = f.Text(RKPermission); err != nil {
		return nil, err
	}
	if r.Allow, err = f.Bool(RKAllow); err != nil {
		return nil, err
	}
	if r.Reason, err = f.Text(RKReason); err != nil {
		return nil, err
	}
	if r.Status, err = f.Text(RKStatus); err != nil {
		return nil, err
	}
	for _, x := range []struct {
		k   uint64
		dst *[32]byte
	}{{RKRoot, &r.Root}, {RKTip, &r.Tip}} {
		v, err := f.BytesN(x.k, 32)
		if err != nil {
			return nil, err
		}
		copy(x.dst[:], v)
	}
	if r.RootHeight, err = f.Uint(RKRootHeight, 0, MaxEpoch); err != nil {
		return nil, err
	}
	if r.HeaderHeight, err = f.Uint(RKHeaderHeight, 0, MaxEpoch); err != nil {
		return nil, err
	}
	if r.Time, err = f.Uint(RKTime, 1, MaxTime); err != nil {
		return nil, err
	}
	again, err := r.Encode()
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(again, b) {
		return nil, fmt.Errorf("%w: not the receipt's own encoding", ErrReceipt)
	}
	return r, nil
}

// SignReceipt encodes r and signs SHA-256 of the bytes through the
// service's wallet under ReceiptDerivation. The wallet's identity key must
// be r.By: SignReceipt checks that before it signs.
func SignReceipt(ctx context.Context, w wallet.Interface, originator string, r *Receipt) (record, signature []byte, err error) {
	if w == nil {
		return nil, nil, errors.New("borgrec: no wallet to sign the receipt")
	}
	id, err := w.GetPublicKey(ctx, wallet.GetPublicKeyArgs{IdentityKey: true}, originator)
	if err != nil {
		return nil, nil, fmt.Errorf("borgrec: the wallet's identity key: %w", err)
	}
	if !bytes.Equal(id.PublicKey.Compressed(), r.By) {
		return nil, nil, fmt.Errorf("%w: by is not the wallet's identity key", ErrReceipt)
	}
	b, err := r.Encode()
	if err != nil {
		return nil, nil, err
	}
	d := sha256.Sum256(b)
	res, err := w.CreateSignature(ctx, wallet.CreateSignatureArgs{
		EncryptionArgs: wallet.EncryptionArgs{
			ProtocolID:   ReceiptDerivation.Protocol,
			KeyID:        ReceiptDerivation.KeyID,
			Counterparty: pushdrop.Anyone(),
		},
		HashToDirectlySign: d[:],
	}, originator)
	if err != nil {
		return nil, nil, fmt.Errorf("borgrec: sign the receipt: %w", err)
	}
	return b, res.Signature.Serialize(), nil
}

// VerifyReceipt reads a receipt and checks its signature, strict low-S DER
// over SHA-256 of the bytes, under the key ReceiptDerivation gives the
// receipt's By. It returns the receipt only when the signature verifies.
func VerifyReceipt(rec, signature []byte) (*Receipt, error) {
	r, err := DecodeReceipt(rec)
	if err != nil {
		return nil, err
	}
	by, err := ec.PublicKeyFromBytes(r.By)
	if err != nil {
		return nil, ErrIdentity
	}
	key, err := ReceiptDerivation.ExpectedLockingKey(by)
	if err != nil {
		return nil, err
	}
	if !chaintoken.VerifyField(key, rec, signature) {
		return nil, ErrFieldSig
	}
	return r, nil
}
