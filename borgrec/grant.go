package borgrec

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/auth/certificates"
	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/chaintoken"
	"github.com/lightwebinc/bcommon/keyed"
	"github.com/lightwebinc/bcommon/record"
)

// Grant record keys, after the head.
const (
	MKSubject    = 4
	MKSerial     = 5
	MKRevocation = 6
	MKFields     = 7
	MKSignature  = 8
	MKKeyring    = 9
	MKReveal     = 10
	mkLast       = MKReveal
)

// Field ciphertext bounds: BRC-2's 32-byte IV and 16-byte tag around a value
// whose own bound is the field's rule.
var fieldCipherBounds = map[string][2]int{
	"expiry": {48 + len(ExpiryLayout), 48 + len(ExpiryLayout)},
	"scope":  {49, 48 + MaxScope},
}

// Grant is one membership grant: a BRC-52 certificate whose certifier is
// the issuer (the root or a signer) and whose subject is the member, laid
// out as CBOR, with the subject's master keyring and, unless the
// organization is opaque, a public reveal of every field. It carries an
// expiry and a scope and no role: roles come from bindings only.
type Grant struct {
	Head                         // keys 1 to 3; the issuer is the certifier
	Subject    []byte            // key 4, the member's identity key
	Serial     [32]byte          // key 5, the certificate serial number
	Revocation [OriginLen]byte   // key 6, [txid, vout]: the carrier's funding outpoint
	Fields     map[string][]byte // key 7, each field's BRC-2 ciphertext
	Signature  []byte            // key 8, the certifier's DER signature
	Keyring    map[string][]byte // key 9, each field revelation key encrypted to the subject
	Reveal     map[string][]byte // key 10, each field revelation key in the clear; nil when absent
	Extra      cbor.Map          // integer keys above 10, preserved and ignored
}

func checkNames(m map[string][]byte, what string) error {
	if len(m) != len(GrantFieldNames) {
		return fmt.Errorf("%w: %s", ErrFields, what)
	}
	for _, n := range GrantFieldNames {
		if _, ok := m[n]; !ok {
			return fmt.Errorf("%w: %s", ErrFields, what)
		}
	}
	return nil
}

func checkFields(m map[string][]byte) error {
	if err := checkNames(m, "fields"); err != nil {
		return err
	}
	for n, c := range m {
		b := fieldCipherBounds[n]
		if len(c) < b[0] || len(c) > b[1] {
			return fmt.Errorf("%w: field %s length", ErrFields, n)
		}
	}
	return nil
}

func checkSized(m map[string][]byte, size int, what string) error {
	if err := checkNames(m, what); err != nil {
		return err
	}
	for n, c := range m {
		if len(c) != size {
			return fmt.Errorf("%w: %s %s length", ErrFields, what, n)
		}
	}
	return nil
}

// Validate applies every rule that needs only the record itself.
func (g *Grant) Validate() error {
	defined := mkLast
	if g.Reveal != nil {
		defined++
	}
	if err := record.CheckExtra(g.Extra, mkLast, defined); err != nil {
		return err
	}
	if err := g.check(); err != nil {
		return err
	}
	if err := CheckIdentity(g.Subject); err != nil {
		return err
	}
	if err := checkFields(g.Fields); err != nil {
		return err
	}
	if err := chaintoken.CheckDER(g.Signature); err != nil {
		return err
	}
	if err := checkSized(g.Keyring, KeyringEntryLen, "keyring"); err != nil {
		return err
	}
	if g.Reveal != nil {
		if err := checkSized(g.Reveal, RevealLen, "reveal"); err != nil {
			return err
		}
	}
	return g.cross()
}

func (g *Grant) cross() error {
	if IsAnyone(g.Subject) {
		return fmt.Errorf("%w: the subject is the anyone key", ErrMembers)
	}
	return nil
}

func textMap(m map[string][]byte) cbor.Map {
	out := make(cbor.Map, 0, len(m))
	for k, v := range m {
		out = append(out, cbor.Pair{Key: k, Val: append([]byte(nil), v...)})
	}
	return out
}

func outpointValue(o [OriginLen]byte) cbor.Value {
	return []cbor.Value{append([]byte(nil), o[:32]...), uint64(uint32(o[32]) | uint32(o[33])<<8 | uint32(o[34])<<16 | uint32(o[35])<<24)}
}

// Encode writes the grant record in canonical CBOR.
func (g *Grant) Encode() ([]byte, error) {
	if err := g.Validate(); err != nil {
		return nil, err
	}
	m := append(g.pairs(MagicGrant),
		cbor.Pair{Key: uint64(MKSubject), Val: g.Subject},
		cbor.Pair{Key: uint64(MKSerial), Val: append([]byte(nil), g.Serial[:]...)},
		cbor.Pair{Key: uint64(MKRevocation), Val: outpointValue(g.Revocation)},
		cbor.Pair{Key: uint64(MKFields), Val: textMap(g.Fields)},
		cbor.Pair{Key: uint64(MKSignature), Val: g.Signature},
		cbor.Pair{Key: uint64(MKKeyring), Val: textMap(g.Keyring)},
	)
	if g.Reveal != nil {
		m = append(m, cbor.Pair{Key: uint64(MKReveal), Val: textMap(g.Reveal)})
	}
	return record.Encode(m, g.Extra, MaxCarrierRecord)
}

// DecodeGrant parses a grant record in the refusal order. The certificate's
// signature, the revocation outpoint and the reveal are content rules
// (CheckCarrierTx), applied after the carrier's.
func DecodeGrant(p []byte) (*Grant, error) {
	f, err := decodeRecord(p, MaxCarrierRecord, mkLast, MagicGrant)
	if err != nil {
		return nil, err
	}
	g := &Grant{Extra: f.Extra}
	if g.Head, err = f.head(); err != nil {
		return nil, err
	}
	if g.Subject, err = f.BytesN(MKSubject, -1); err != nil {
		return nil, err
	}
	if err := CheckIdentity(g.Subject); err != nil {
		return nil, err
	}
	b, err := f.BytesN(MKSerial, 32)
	if err != nil {
		return nil, err
	}
	copy(g.Serial[:], b)
	rv, err := f.Array(MKRevocation, 2)
	if err != nil || len(rv) != 2 {
		return nil, fmt.Errorf("%w: key %d", ErrType, MKRevocation)
	}
	txid, ok := rv[0].([]byte)
	vout, ok2 := rv[1].(uint64)
	if !ok || !ok2 {
		return nil, fmt.Errorf("%w: key %d", ErrType, MKRevocation)
	}
	if len(txid) != 32 || vout > MaxEpoch {
		return nil, fmt.Errorf("%w: key %d", ErrRange, MKRevocation)
	}
	g.Revocation = Outpoint([32]byte(txid), uint32(vout))
	if g.Fields, err = f.textMap(MKFields); err != nil {
		return nil, err
	}
	if err := checkFields(g.Fields); err != nil {
		return nil, err
	}
	if g.Signature, err = f.BytesN(MKSignature, -1); err != nil {
		return nil, err
	}
	if err := chaintoken.CheckDER(g.Signature); err != nil {
		return nil, err
	}
	if g.Keyring, err = f.textMap(MKKeyring); err != nil {
		return nil, err
	}
	if err := checkSized(g.Keyring, KeyringEntryLen, "keyring"); err != nil {
		return nil, err
	}
	if _, ok := f.Get(MKReveal); ok {
		if g.Reveal, err = f.textMap(MKReveal); err != nil {
			return nil, err
		}
		if err := checkSized(g.Reveal, RevealLen, "reveal"); err != nil {
			return nil, err
		}
	}
	if err := g.cross(); err != nil {
		return nil, err
	}
	return g, nil
}

// Certificate is the grant as a go-sdk BRC-52 certificate: this version's
// type, the serial, subject, certifier (the issuer), revocation outpoint,
// each field's ciphertext in standard padded base64, and the signature.
func (g *Grant) Certificate() (*certificates.Certificate, error) {
	subject, err := ec.PublicKeyFromBytes(g.Subject)
	if err != nil {
		return nil, ErrIdentity
	}
	issuer, err := ec.PublicKeyFromBytes(g.Issuer)
	if err != nil {
		return nil, ErrIdentity
	}
	fields := make(map[wallet.CertificateFieldNameUnder50Bytes]wallet.StringBase64, len(g.Fields))
	for n, c := range g.Fields {
		fields[wallet.CertificateFieldNameUnder50Bytes(n)] = wallet.StringBase64(base64.StdEncoding.EncodeToString(c))
	}
	rv := outpointValue(g.Revocation).([]cbor.Value)
	return certificates.NewCertificate(
		wallet.StringBase64(GrantTypeBase64()),
		wallet.StringBase64(base64.StdEncoding.EncodeToString(g.Serial[:])),
		*subject, *issuer,
		&transaction.Outpoint{Txid: chainhash.Hash(g.Revocation[:32]), Index: uint32(rv[1].(uint64))},
		fields, append([]byte(nil), g.Signature...),
	), nil
}

// Preimage is the BRC-52 binary form without the signature: the bytes the
// issuer signs.
func (g *Grant) Preimage() ([]byte, error) {
	c, err := g.Certificate()
	if err != nil {
		return nil, err
	}
	return c.ToBinary(false)
}

// CheckCertificate is the content rule grant-signature: the certificate's
// signature verifies under BRC-52 against the issuer as certifier.
func (g *Grant) CheckCertificate(ctx context.Context) error {
	c, err := g.Certificate()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCert, err)
	}
	if err := c.Verify(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrCert, err)
	}
	return nil
}

// CheckReveal is the content rule grant-reveal, applied when the record
// carries a reveal: every revealed key opens its field, and every value
// meets its rule. It returns the plaintext fields.
func (g *Grant) CheckReveal() (map[string]string, error) {
	if g.Reveal == nil {
		return nil, nil
	}
	out := make(map[string]string, len(g.Fields))
	for _, n := range GrantFieldNames {
		pt, err := keyed.SymmetricOpen(g.Reveal[n], g.Fields[n])
		if err != nil {
			return nil, fmt.Errorf("%w: %s does not decrypt", ErrReveal, n)
		}
		if err := CheckFieldValue(n, string(pt)); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrReveal, err)
		}
		out[n] = string(pt)
	}
	return out, nil
}

// GrantSpec is everything a grant is built from. The random values (field
// revelation keys, IVs) are inputs so that vectors are reproducible; a
// client draws them from a CSPRNG.
type GrantSpec struct {
	Hall       string
	Origin     [OriginLen]byte
	Subject    *ec.PublicKey
	Serial     [32]byte
	Revocation [OriginLen]byte
	Values     map[string]string   // expiry and scope in the clear
	FieldKeys  map[string][32]byte // each field's revelation key
	FieldIVs   map[string][32]byte // each field ciphertext's IV
	KeyringIVs map[string][32]byte // each keyring entry's IV
	Reveal     bool                // publish the revelation keys
}

// BuildGrant issues a grant under the issuer's private key: each field
// encrypted under its revelation key (BRC-52), each revelation key encrypted
// to the subject under [2, "certificate field encryption"] with the field
// name as key id (the master keyring), and the certificate signed by the
// issuer under [2, "certificate signature"] (go-sdk's Sign). A client with
// only a BRC-100 wallet builds the same record through Encrypt and
// CreateSignature.
func BuildGrant(ctx context.Context, issuerKey *ec.PrivateKey, s GrantSpec) (*Grant, error) {
	g := &Grant{
		Head:    Head{Hall: s.Hall, Origin: s.Origin, Issuer: issuerKey.PubKey().Compressed()},
		Subject: s.Subject.Compressed(), Serial: s.Serial, Revocation: s.Revocation,
		Fields: map[string][]byte{}, Keyring: map[string][]byte{},
	}
	if s.Reveal {
		g.Reveal = map[string][]byte{}
	}
	names := append([]string(nil), GrantFieldNames...)
	sort.Strings(names)
	kd := wallet.NewKeyDeriver(issuerKey)
	for _, n := range names {
		v, ok := s.Values[n]
		if !ok {
			return nil, fmt.Errorf("%w: %s missing", ErrFields, n)
		}
		if err := CheckFieldValue(n, v); err != nil {
			return nil, err
		}
		fk := s.FieldKeys[n]
		c, err := keyed.SymmetricSeal(fk[:], s.FieldIVs[n], []byte(v))
		if err != nil {
			return nil, err
		}
		g.Fields[n] = c
		proto, keyID := certificates.GetCertificateEncryptionDetails(n, "")
		sk, err := kd.DeriveSymmetricKey(proto, keyID, wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: s.Subject})
		if err != nil {
			return nil, err
		}
		if g.Keyring[n], err = keyed.SymmetricSeal(sk.ToBytes(), s.KeyringIVs[n], fk[:]); err != nil {
			return nil, err
		}
		if s.Reveal {
			g.Reveal[n] = append([]byte(nil), fk[:]...)
		}
	}
	c, err := g.Certificate()
	if err != nil {
		return nil, err
	}
	c.Signature = nil
	pw, err := wallet.NewCompletedProtoWallet(issuerKey)
	if err != nil {
		return nil, err
	}
	if err := c.Sign(ctx, pw); err != nil {
		return nil, err
	}
	g.Signature = c.Signature
	if err := g.Validate(); err != nil {
		return nil, err
	}
	return g, nil
}

// BuildGrantWallet is BuildGrant through a BRC-100 wallet: the keys stay
// in it. Each master keyring entry is the wallet's Encrypt of the field
// key to the subject under [2, "certificate field encryption"] (the wallet
// picks its IV, so s.KeyringIVs is not read), and the certificate is
// signed by the wallet's CreateSignature. The issuer is the wallet's
// identity key. The record opens exactly as BuildGrant's does.
func BuildGrantWallet(ctx context.Context, w wallet.Interface, originator string, s GrantSpec) (*Grant, error) {
	id, err := w.GetPublicKey(ctx, wallet.GetPublicKeyArgs{IdentityKey: true}, originator)
	if err != nil {
		return nil, fmt.Errorf("borgrec: the issuer's identity key: %w", err)
	}
	g := &Grant{
		Head:    Head{Hall: s.Hall, Origin: s.Origin, Issuer: id.PublicKey.Compressed()},
		Subject: s.Subject.Compressed(), Serial: s.Serial, Revocation: s.Revocation,
		Fields: map[string][]byte{}, Keyring: map[string][]byte{},
	}
	if s.Reveal {
		g.Reveal = map[string][]byte{}
	}
	names := append([]string(nil), GrantFieldNames...)
	sort.Strings(names)
	for _, n := range names {
		v, ok := s.Values[n]
		if !ok {
			return nil, fmt.Errorf("%w: %s missing", ErrFields, n)
		}
		if err := CheckFieldValue(n, v); err != nil {
			return nil, err
		}
		fk := s.FieldKeys[n]
		c, err := keyed.SymmetricSeal(fk[:], s.FieldIVs[n], []byte(v))
		if err != nil {
			return nil, err
		}
		g.Fields[n] = c
		proto, keyID := certificates.GetCertificateEncryptionDetails(n, "")
		r, err := w.Encrypt(ctx, wallet.EncryptArgs{EncryptionArgs: wallet.EncryptionArgs{ProtocolID: proto, KeyID: keyID,
			Counterparty: wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: s.Subject}}, Plaintext: fk[:]}, originator)
		if err != nil {
			return nil, fmt.Errorf("borgrec: the keyring of %s: %w", n, err)
		}
		g.Keyring[n] = r.Ciphertext
		if s.Reveal {
			g.Reveal[n] = append([]byte(nil), fk[:]...)
		}
	}
	c, err := g.Certificate()
	if err != nil {
		return nil, err
	}
	c.Signature = nil
	if err := c.Sign(ctx, w); err != nil {
		return nil, err
	}
	g.Signature = c.Signature
	if err := g.Validate(); err != nil {
		return nil, err
	}
	return g, nil
}

// OpenFields is the subject's side: it decrypts its master keyring through
// its own wallet (counterparty the issuer) and every field with it.
func (g *Grant) OpenFields(ctx context.Context, subject wallet.Interface) (map[string]string, error) {
	issuer, err := ec.PublicKeyFromBytes(g.Issuer)
	if err != nil {
		return nil, ErrIdentity
	}
	return g.openFields(ctx, subject, issuer)
}

// OpenFieldsAsIssuer is the issuer's side of the same keyring: how an
// issuer reads back the fields of a grant it issued without a reveal.
func (g *Grant) OpenFieldsAsIssuer(ctx context.Context, issuer wallet.Interface) (map[string]string, error) {
	subject, err := ec.PublicKeyFromBytes(g.Subject)
	if err != nil {
		return nil, ErrIdentity
	}
	return g.openFields(ctx, issuer, subject)
}

func (g *Grant) openFields(ctx context.Context, w wallet.Interface, other *ec.PublicKey) (map[string]string, error) {
	ring := make(map[wallet.CertificateFieldNameUnder50Bytes]wallet.StringBase64, len(g.Keyring))
	fields := make(map[wallet.CertificateFieldNameUnder50Bytes]wallet.StringBase64, len(g.Fields))
	for n, c := range g.Keyring {
		ring[wallet.CertificateFieldNameUnder50Bytes(n)] = wallet.StringBase64(base64.StdEncoding.EncodeToString(c))
	}
	for n, c := range g.Fields {
		fields[wallet.CertificateFieldNameUnder50Bytes(n)] = wallet.StringBase64(base64.StdEncoding.EncodeToString(c))
	}
	out, err := certificates.DecryptFields(ctx, w, ring, fields,
		wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: other}, false, "")
	if err != nil {
		return nil, err
	}
	res := make(map[string]string, len(out))
	for k, v := range out {
		res[string(k)] = v
	}
	return res, nil
}
