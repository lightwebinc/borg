package borgrec

import (
	"bytes"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"

	"github.com/lightwebinc/bcommon/pushdrop"
	"github.com/lightwebinc/bcommon/record"
)

// Kind names what an output claims to be.
type Kind string

// The kinds of output a script can be.
const (
	KindNone     Kind = ""
	KindToken    Kind = "token"
	KindAnchor   Kind = "anchor"
	KindRecovery Kind = "recovery-anchor"
	KindFunding  Kind = "funding"
	KindGrant    Kind = "grant"
	KindGroup    Kind = "group"
	KindPolicy   Kind = "policy"
	KindWrap     Kind = "wrap"
	KindPage     Kind = "page"
)

// lockLen is the length of `<33-byte key> OP_CHECKSIG`.
const lockLen = 1 + 33 + 1

// tagged is `<key> OP_CHECKSIG <tag> OP_DROP`, the shape of a funding
// output, an anchor and a recovery anchor.
func tagged(key *ec.PublicKey, tag []byte) []byte {
	return pushdrop.Script(key, [][]byte{tag}, nil)
}

// FundingScript is a funding output of issuer's funding tree:
// `<derive(issuer, "carrier")> OP_CHECKSIG <62 6f 02> OP_DROP`.
func FundingScript(issuer []byte) ([]byte, error) {
	k, err := derive(CarrierDerivation, issuer)
	if err != nil {
		return nil, err
	}
	return tagged(k, TagFunding), nil
}

// ChainFundingScript is an output of the tree that pays for a chain's first
// token: `<derive(org, "chain")> OP_CHECKSIG <62 6f 02> OP_DROP`.
func ChainFundingScript(org []byte) ([]byte, error) {
	k, err := derive(ChainDerivation, org)
	if err != nil {
		return nil, err
	}
	return tagged(k, TagFunding), nil
}

// AnchorScript is the anchor of a root token whose root key is org:
// `<derive(org, "anchor")> OP_CHECKSIG <62 6f 04> OP_DROP`.
func AnchorScript(org []byte) ([]byte, error) {
	k, err := derive(AnchorDerivation, org)
	if err != nil {
		return nil, err
	}
	return tagged(k, TagAnchor), nil
}

// RecoveryScript is the recovery anchor of a root token whose recovery key
// is recovery: `<derive(recovery, "recover")> OP_CHECKSIG <62 6f 05> OP_DROP`.
func RecoveryScript(recovery []byte) ([]byte, error) {
	k, err := derive(RecoverDerivation, recovery)
	if err != nil {
		return nil, err
	}
	return tagged(k, TagRecovery), nil
}

// TokenScript is the token output of the record o, encoded as rec, with the
// field signature sig. With no signers:
//
//	<derive(org, "org")> OP_CHECKSIG <62 6f 01> <rec> <sig> OP_2DROP OP_DROP
//
// With N signers and quorum m:
//
//	OP_IF <derive(org, "org")> OP_CHECKSIG
//	OP_ELSE OP_m <derive(s1, "org")> ... <derive(sN, "org")> OP_N OP_CHECKMULTISIG
//	OP_ENDIF <62 6f 01> <rec> <sig> OP_2DROP OP_DROP
//
// The signers' keys are in the record's order. The no-signer form has no
// multisignature branch because OP_0 OP_0 OP_CHECKMULTISIG is true for
// anyone.
func TokenScript(o *Org, rec, sig []byte) ([]byte, error) {
	root, err := derive(OrgDerivation, o.Org)
	if err != nil {
		return nil, err
	}
	plain := pushdrop.Script(root, [][]byte{TagToken, rec}, sig)
	if len(o.Signers) == 0 {
		return plain, nil
	}
	if o.Quorum < 1 || o.Quorum > uint64(len(o.Signers)) || len(o.Signers) > MaxSigners {
		return nil, ErrSigners
	}
	out := make([]byte, 0, len(plain)+8+34*len(o.Signers))
	out = append(out, script.OpIF)
	out = append(out, plain[:lockLen]...)
	out = append(out, script.OpELSE, script.Op1-1+byte(o.Quorum))
	for _, s := range o.Signers {
		k, err := derive(OrgDerivation, s.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, 33)
		out = append(out, k.Compressed()...)
	}
	out = append(out, script.Op1-1+byte(len(o.Signers)), script.OpCHECKMULTISIG, script.OpENDIF)
	return append(out, plain[lockLen:]...), nil
}

// tokenTail finds where a token script's fields begin: after the lock. It
// reads only the shape; ReadTokenScript holds the whole script to the one
// its record gives.
func tokenTail(s []byte) (int, bool) {
	switch {
	case len(s) > lockLen && s[0] == 33 && s[34] == script.OpCHECKSIG:
		return lockLen, true
	case len(s) > 1+lockLen+2 && s[0] == script.OpIF && s[1] == 33 && s[35] == script.OpCHECKSIG && s[36] == script.OpELSE:
		i := 37
		if i >= len(s) || s[i] < script.Op1 || s[i] > script.Op1-1+MaxSigners {
			return 0, false
		}
		i++
		n := 0
		for i < len(s) && s[i] == 33 {
			if i+34 > len(s) {
				return 0, false
			}
			i += 34
			n++
		}
		if n < 1 || n > MaxSigners || i+3 > len(s) || s[i] != script.Op1-1+byte(n) ||
			s[i+1] != script.OpCHECKMULTISIG || s[i+2] != script.OpENDIF {
			return 0, false
		}
		return i + 3, true
	}
	return 0, false
}

// tailFields reads the pushes of a script's fields from off.
func tailFields(s []byte, off int) ([][]byte, bool) {
	probe := make([]byte, 0, lockLen+len(s)-off)
	probe = append(probe, 33)
	probe = append(probe, make([]byte, 33)...)
	probe = append(probe, script.OpCHECKSIG)
	return pushdrop.Fields(append(probe, s[off:]...))
}

// Classify says what a locking script claims, reading nothing else of it. A
// script that claims something is then held to the exact script rebuilt from
// its fields; this is only the first look.
func Classify(s []byte) Kind {
	off, ok := tokenTail(s)
	if !ok {
		return KindNone
	}
	f, ok := tailFields(s, off)
	if !ok {
		return KindNone
	}
	p := f[0]
	if off != lockLen {
		if bytes.Equal(p, TagToken) {
			return KindToken
		}
		return KindNone
	}
	single := len(s) == lockLen+len(TagToken)+1+1 && s[len(s)-1] == script.OpDROP
	switch {
	case bytes.Equal(p, TagToken):
		return KindToken
	case bytes.Equal(p, TagFunding) && single:
		return KindFunding
	case bytes.Equal(p, TagAnchor) && single:
		return KindAnchor
	case bytes.Equal(p, TagRecovery) && single:
		return KindRecovery
	case record.Claims(p, MagicGrant):
		return KindGrant
	case record.Claims(p, MagicGroup):
		return KindGroup
	case record.Claims(p, MagicPolicy):
		return KindPolicy
	case record.Claims(p, MagicWrap):
		return KindWrap
	case record.Claims(p, MagicPage):
		return KindPage
	}
	return KindNone
}

// TokenOutput is a token output read from its script alone.
type TokenOutput struct {
	Org    *Org
	Record []byte // the record as encoded, the second field
	Sig    []byte // the field signature
}

// Signed is what the field signature signs: the tag, then the record.
func (t *TokenOutput) Signed() []byte {
	return append(append([]byte(nil), TagToken...), t.Record...)
}

// ReadTokenScript reads a token output from its locking script and holds
// the script, byte for byte, to the one its own record's org, signers and
// quorum give. So nine signers, signers out of order, a quorum of 0 with
// signers, and a quorum on the no-signer form are all refused here. The
// field signature is checked for strict form only: whose it must be depends
// on the parent (VerifyFieldSig).
func ReadTokenScript(s []byte) (*TokenOutput, error) {
	off, ok := tokenTail(s)
	if !ok {
		return nil, ErrLock
	}
	f, ok := tailFields(s, off)
	if !ok || len(f) != 3 || !bytes.Equal(f[0], TagToken) {
		return nil, ErrLock
	}
	o, err := DecodeOrg(f[1])
	if err != nil {
		return nil, err
	}
	want, err := TokenScript(o, f[1], f[2])
	if err != nil || !bytes.Equal(want, s) {
		return nil, ErrLock
	}
	return &TokenOutput{Org: o, Record: f[1], Sig: f[2]}, nil
}
