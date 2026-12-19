package borgrec

import (
	"errors"
	"testing"

	"github.com/bsv-blockchain/go-sdk/transaction"
)

// TestReadTokenNil: a peer that holds no token answers nil, and reading
// nil is a shape error, never a panic.
func TestReadTokenNil(t *testing.T) {
	if _, err := ReadToken(nil); !errors.Is(err, ErrShape) {
		t.Fatalf("ReadToken(nil) = %v, want ErrShape", err)
	}
	if _, err := ReadToken(&transaction.Transaction{}); !errors.Is(err, ErrShape) {
		t.Fatalf("ReadToken(empty) = %v, want ErrShape", err)
	}
}
