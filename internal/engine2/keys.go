// Package engine2 builds, signs and sends borg version 2 transactions: the
// chain and funding trees, every token shape (first, step, root step,
// resume, recovery, close) and carriers. It holds no keys: every signature
// is a wallet call (CreateSignature on a BRC-42 child under
// [1, "borg organisation"], counterparty anyone), and fees come from a
// Funder through bcommon mint. What it builds it journals (state2) before
// it sends, so a crash between building and sending resends the same bytes.
//
// It asks hosts through reader.Host only (B3b's host client fills that);
// it sends through Net.
package engine2

import (
	"context"
	"errors"
	"fmt"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
)

// Signer is the part of a BRC-100 wallet the engine uses.
type Signer interface {
	GetPublicKey(ctx context.Context, args wallet.GetPublicKeyArgs, originator string) (*wallet.GetPublicKeyResult, error)
	CreateSignature(ctx context.Context, args wallet.CreateSignatureArgs, originator string) (*wallet.CreateSignatureResult, error)
}

// Keys is one identity, signing through its wallet.
type Keys struct {
	W          Signer
	Originator string
	Identity   *ec.PublicKey
}

var anyone = wallet.Counterparty{Type: wallet.CounterpartyTypeAnyone}

// NewKeys reads the wallet's identity key.
func NewKeys(ctx context.Context, w Signer, originator string) (*Keys, error) {
	if w == nil {
		return nil, errors.New("engine2: no wallet")
	}
	r, err := w.GetPublicKey(ctx, wallet.GetPublicKeyArgs{IdentityKey: true}, originator)
	if err != nil {
		return nil, fmt.Errorf("engine2: identity key: %w", err)
	}
	return &Keys{W: w, Originator: originator, Identity: r.PublicKey}, nil
}

// FromPrivate is Keys over an in-process wallet of k: a device key, or a
// context key whose Private the caller holds.
func FromPrivate(k *ec.PrivateKey) (*Keys, error) {
	w, err := wallet.NewCompletedProtoWallet(k)
	if err != nil {
		return nil, err
	}
	return &Keys{W: w, Originator: "borg", Identity: k.PubKey()}, nil
}

// Pub is the identity key, compressed.
func (k *Keys) Pub() []byte { return k.Identity.Compressed() }

// Sign signs digest with the child under keyID, DER without a sighash byte.
func (k *Keys) Sign(ctx context.Context, keyID string, digest []byte) ([]byte, error) {
	r, err := k.W.CreateSignature(ctx, wallet.CreateSignatureArgs{
		EncryptionArgs:     wallet.EncryptionArgs{ProtocolID: borgrec.Protocol, KeyID: keyID, Counterparty: anyone},
		HashToDirectlySign: digest,
	}, k.Originator)
	if err != nil {
		return nil, fmt.Errorf("engine2: signature under %q: %w", keyID, err)
	}
	if r == nil || r.Signature == nil {
		return nil, fmt.Errorf("engine2: the wallet gave no signature under %q", keyID)
	}
	return r.Signature.Serialize(), nil
}
