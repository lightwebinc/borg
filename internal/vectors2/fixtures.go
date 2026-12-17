package vectors2

import (
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
)

// Builders the reader and enforce tests use beyond exports.go.

// Clone is a deep enough copy of o to change its lists and signers.
func Clone(o *borgrec.Org) *borgrec.Org { return clone(o) }

// Junk spends output vout of tx to an output that is no token.
func Junk(tx *transaction.Transaction, vout uint32, key *ec.PrivateKey, unlock Unlock) *transaction.Transaction {
	out := transaction.NewTransaction()
	out.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript([]byte{0x6a}, nil)})
	return finish(out, []In{{Tx: tx, Vout: vout, Keys: []*ec.PrivateKey{key}, Unlock: unlock}})
}
