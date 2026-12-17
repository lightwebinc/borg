package vectors2

import (
	"github.com/bsv-blockchain/go-sdk/transaction"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"

	"github.com/lightwebinc/borg/borgrec"
)

// The chain builders, for the host's and the reader's tests.

// First is a seq 0 record under root spending output vout of tree, with
// the recovery key Recovery.
func First(root Party, tree *transaction.Transaction, vout uint32, signers []borgrec.Signer, quorum uint64) *borgrec.Org {
	return first(root, tree, vout, signers, quorum)
}

// FirstTx is the seq 0 token of o, spending output vout of tree.
func FirstTx(root Party, tree *transaction.Transaction, vout uint32, o *borgrec.Org) *transaction.Transaction {
	return firstTx(root, tree, vout, o)
}

// Next is the record of a step on parentTx by the signers named, changing
// nothing yet.
func Next(parentTx *transaction.Transaction, parent *borgrec.Org, by ...Party) *borgrec.Org {
	return next(parentTx, parent, by...)
}

// StepTx is the step o on parentTx signed by the signers named.
func StepTx(parentTx *transaction.Transaction, parent, o *borgrec.Org, signedBy ...Party) *transaction.Transaction {
	return stepTx(parentTx, parent, o, UnlockSigners, 0, signedBy...)
}

// RootNext is the record of a root token on parentTx, its lists applying
// to the state after base; by is ByRoot or ByRecovery.
func RootNext(parentTx *transaction.Transaction, parent *borgrec.Org, base *transaction.Transaction, by uint64) *borgrec.Org {
	return rootNext(parentTx, parent, base, by)
}

// RootStep is a root step by signer (the parent's root) to o, field signed
// by field: it spends parentTx's token output and anchorTx's anchor.
func RootStep(signer Party, field *ec.PrivateKey, parentTx *transaction.Transaction, parent *borgrec.Org, anchorTx *transaction.Transaction, o *borgrec.Org) *transaction.Transaction {
	return rootStep(signer, field, parentTx, parent, anchorTx, o)
}

// Resume is a resume by signer: it spends anchorTx's anchor only.
func Resume(signer Party, field *ec.PrivateKey, anchorTx *transaction.Transaction, o *borgrec.Org) *transaction.Transaction {
	return resume(signer, field, anchorTx, o)
}

// RecoveryTx is a recovery token by key on pTx's recovery anchor.
func RecoveryTx(key Party, pTx *transaction.Transaction, o *borgrec.Org) *transaction.Transaction {
	return recoveryTx(key, pTx, o)
}

func ecPub(b []byte) (*ec.PublicKey, error) { return ec.PublicKeyFromBytes(b) }
