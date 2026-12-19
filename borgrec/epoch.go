package borgrec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"
	"github.com/lightwebinc/bcommon/keyed"
)

// WrapVersion is the BRC-78 version prefix borg writes and requires: the
// bytes go-sdk and ts-sdk write.
var WrapVersion = []byte{0x42, 0x42, 0x10, 0x33}

// Epoch-key errors, a reader's, never a host's.
var (
	ErrScalar     = keyed.ErrScalar
	ErrCommitment = keyed.ErrCommitment
	ErrUnwrap     = keyed.ErrUnwrap
	ErrEpoch      = errors.New("borgrec: the wrap's epoch id is not the group record's epoch")
)

// SampleKey draws an epoch key.
func SampleKey(r io.Reader) ([32]byte, error) { return keyed.SampleKey(r) }

// CheckScalar refuses a 32-byte big-endian value outside [1, n-1].
func CheckScalar(k [32]byte) error { return keyed.CheckScalar(k) }

// SymmetricKey is the symmetric key of an epoch key.
func SymmetricKey(k [32]byte) [32]byte { return keyed.SymmetricKey(k) }

// Commitment is the digest a group record commits its epoch key by.
func Commitment(k [32]byte) [32]byte { return keyed.Commitment(k) }

// EpochID is the identifier of an epoch:
//
//	SHA-256(hall || origin || group || epoch || commitment)
//
// the hall as its bytes, the epoch as four bytes big-endian. Every part
// after the hall has a fixed length, so the hall is unambiguous, and no
// other organization can make the same identifier.
func EpochID(hall string, origin [OriginLen]byte, group [GroupIDLen]byte, epoch uint32, commitment [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(hall))
	h.Write(origin[:])
	h.Write(group[:])
	var e [4]byte
	binary.BigEndian.PutUint32(e[:], epoch)
	h.Write(e[:])
	h.Write(commitment[:])
	return [32]byte(h.Sum(nil))
}

// ReleaseKeyID is the key id bytes of a wrap:
// SHA-256(epoch id || epoch as four bytes big-endian).
func ReleaseKeyID(epochID [32]byte, epoch uint32) [32]byte {
	var e [4]byte
	binary.BigEndian.PutUint32(e[:], epoch)
	return sha256.Sum256(append(epochID[:], e[:]...))
}

func releaseKeyIDString(epochID [32]byte, epoch uint32) string {
	id := ReleaseKeyID(epochID, epoch)
	return base64.StdEncoding.EncodeToString(id[:])
}

// ReleaseInvoice is the BRC-43 invoice number the wrap is derived under.
func ReleaseInvoice(epochID [32]byte, epoch uint32) string {
	return "2-" + ReleaseProtocolName + "-" + releaseKeyIDString(epochID, epoch)
}

func releaseArgs(epochID [32]byte, epoch uint32, counterparty *ec.PublicKey) wallet.EncryptionArgs {
	return wallet.EncryptionArgs{
		ProtocolID:   ReleaseProtocol,
		KeyID:        releaseKeyIDString(epochID, epoch),
		Counterparty: wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: counterparty},
	}
}

// frame writes the BRC-78 serialization around a BRC-2 ciphertext.
func frame(issuer, member []byte, keyID [32]byte, ciphertext []byte) []byte {
	out := make([]byte, 0, WrapLen)
	out = append(out, WrapVersion...)
	out = append(out, issuer...)
	out = append(out, member...)
	out = append(out, keyID[:]...)
	return append(out, ciphertext...)
}

// Wrap releases the epoch key k to member through the issuer's wallet: the
// wallet's BRC-2 ciphertext under [2, "keyed content release"], the derived
// key id and counterparty member, framed as BRC-78 (version, sender,
// recipient, key id, ciphertext). The sender is the issuer.
func Wrap(ctx context.Context, w wallet.Interface, issuer []byte, member *ec.PublicKey, epochID [32]byte, epoch uint32, k [32]byte) ([]byte, error) {
	if err := CheckScalar(k); err != nil {
		return nil, err
	}
	if IsAnyone(member.Compressed()) {
		return nil, fmt.Errorf("%w: never to the anyone key", ErrEntry)
	}
	res, err := w.Encrypt(ctx, wallet.EncryptArgs{EncryptionArgs: releaseArgs(epochID, epoch, member), Plaintext: k[:]}, "")
	if err != nil {
		return nil, err
	}
	out := frame(issuer, member.Compressed(), ReleaseKeyID(epochID, epoch), res.Ciphertext)
	if len(out) != WrapLen {
		return nil, fmt.Errorf("%w: length %d", ErrEntry, len(out))
	}
	return out, nil
}

// WrapWithIV is Wrap with a caller's 32-byte IV in place of a random one,
// for golden vectors only; the result decrypts through any wallet's Decrypt.
func WrapWithIV(issuerKey *ec.PrivateKey, member *ec.PublicKey, epochID [32]byte, epoch uint32, k [32]byte, iv [32]byte) ([]byte, error) {
	sk, err := wallet.NewKeyDeriver(issuerKey).DeriveSymmetricKey(ReleaseProtocol, releaseKeyIDString(epochID, epoch),
		wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: member})
	if err != nil {
		return nil, err
	}
	ct, err := keyed.SymmetricSeal(sk.ToBytes(), iv, k[:])
	if err != nil {
		return nil, err
	}
	return frame(issuerKey.PubKey().Compressed(), member.Compressed(), ReleaseKeyID(epochID, epoch), ct), nil
}

// WrapEntry is a parsed wrap: the BRC-78 header and the ciphertext.
type WrapEntry struct {
	Sender     []byte
	Recipient  []byte
	KeyID      [32]byte
	Ciphertext []byte
}

// ParseEntry splits one wrap without checking it against a record.
func ParseEntry(b []byte) (*WrapEntry, error) {
	if len(b) != WrapLen || !bytes.Equal(b[:4], WrapVersion) {
		return nil, ErrEntry
	}
	e := &WrapEntry{Sender: b[4:37], Recipient: b[37:70], Ciphertext: b[102:]}
	copy(e.KeyID[:], b[70:102])
	return e, nil
}

// CheckEntry is the rule for one wrap of a wrap record: exactly WrapLen
// bytes, the version, the issuer as sender, a canonical recipient that is
// not the anyone key, and the key id of the record's epoch.
func CheckEntry(b, issuer []byte, epochID [32]byte, epoch uint32) (*WrapEntry, error) {
	e, err := ParseEntry(b)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(e.Sender, issuer) {
		return nil, fmt.Errorf("%w: sender is not the issuer", ErrEntry)
	}
	if CheckIdentity(e.Recipient) != nil || IsAnyone(e.Recipient) {
		return nil, fmt.Errorf("%w: recipient", ErrEntry)
	}
	if e.KeyID != ReleaseKeyID(epochID, epoch) {
		return nil, fmt.Errorf("%w: key id", ErrEntry)
	}
	return e, nil
}

// CheckEpochRecord is the member's first check of a wrap: the group record
// g is of the wrap's organization, group and epoch, and gives the wrap's
// epoch id. That g is current, and names the wrap, is the caller's
// (GroupState.Names).
func CheckEpochRecord(g *Group, w *WrapRecord) error {
	if !g.Of(w.Hall, w.Origin) || g.Group != w.Group || g.Epoch != w.Epoch || g.EpochID() != w.EpochID {
		return ErrEpoch
	}
	return nil
}

// UnwrapIssuerSide is the issuer's side of a wrap it made: BRC-2 derives
// the same key from either end, so the issuer's wallet decrypts with the
// wrap's recipient as counterparty, and the key stays in the wallet. A
// root reads its index epoch this way through the wrap it made to its own
// custody key. The checks are Unwrap's.
func UnwrapIssuerSide(ctx context.Context, w wallet.Interface, wrap []byte, issuer []byte, epochID [32]byte, epoch uint32, commitment [32]byte) ([32]byte, error) {
	var k [32]byte
	e, err := CheckEntry(wrap, issuer, epochID, epoch)
	if err != nil {
		return k, err
	}
	member, err := ec.PublicKeyFromBytes(e.Recipient)
	if err != nil {
		return k, ErrIdentity
	}
	res, err := w.Decrypt(ctx, wallet.DecryptArgs{EncryptionArgs: releaseArgs(epochID, epoch, member), Ciphertext: e.Ciphertext}, "")
	if err != nil {
		return k, fmt.Errorf("%w: %v", ErrUnwrap, err)
	}
	return keyed.CheckOpened(res.Plaintext, commitment)
}

// Unwrap is the member's side: it decrypts its wrap through its own wallet
// (counterparty the issuer), refuses a value that is not a scalar, and
// checks it against the epoch's commitment before anything else uses it.
// The commitment check catches a wrong key whoever wrapped it.
func Unwrap(ctx context.Context, w wallet.Interface, wrap []byte, issuer *ec.PublicKey, epochID [32]byte, epoch uint32, commitment [32]byte) ([32]byte, error) {
	var k [32]byte
	e, err := CheckEntry(wrap, issuer.Compressed(), epochID, epoch)
	if err != nil {
		return k, err
	}
	res, err := w.Decrypt(ctx, wallet.DecryptArgs{EncryptionArgs: releaseArgs(epochID, epoch, issuer), Ciphertext: e.Ciphertext}, "")
	if err != nil {
		return k, fmt.Errorf("%w: %v", ErrUnwrap, err)
	}
	return keyed.CheckOpened(res.Plaintext, commitment)
}
