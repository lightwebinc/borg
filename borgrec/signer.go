package borgrec

import (
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/pushdrop"
)

var anyone = wallet.Counterparty{Type: wallet.CounterpartyTypeAnyone}

// derive is the BRC-42 child of identity under d with counterparty anyone:
// the key a lock holds for that identity. Anyone derives it from the public
// key; only the identity's holder derives its private key.
func derive(d pushdrop.Derivation, identity []byte) (*ec.PublicKey, error) {
	if checkOrgKey(identity) != nil {
		return nil, ErrIdentity
	}
	pub, err := ec.PublicKeyFromBytes(identity)
	if err != nil {
		return nil, ErrIdentity
	}
	k, err := d.ExpectedLockingKey(pub)
	if err != nil {
		return nil, ErrIdentity
	}
	return k, nil
}

// CustodyKey is the custody key of the root key org, compressed: the BRC-42
// child of org under [1, "borg organisation"], key id custody, counterparty
// anyone. The tooling keeps it a member of every group, so the root's wallet
// opens every epoch whoever began it. No signer is the custody key.
func CustodyKey(org []byte) ([]byte, error) {
	k, err := derive(pushdrop.Derivation{Protocol: Protocol, KeyID: KeyCustody}, org)
	if err != nil {
		return nil, err
	}
	return k.Compressed(), nil
}

// CustodyPrivate is the private key of the custody key, derived from the
// root key.
func CustodyPrivate(root *ec.PrivateKey) (*ec.PrivateKey, error) {
	return wallet.NewKeyDeriver(root).DerivePrivateKey(Protocol, KeyCustody, anyone)
}
