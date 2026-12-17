package index

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/pushdrop"

	"github.com/lightwebinc/borg/borgrec"
)

// Line is one line of a host's journal: what the index is rebuilt from at
// start, in the order the host wrote it. A token line carries the token
// and its proof; a carrier line the carrier; a drop line a carrier
// retention or the cap dropped. Lines are JSON, one a line.
type Line struct {
	Kind       string `json:"kind"`
	Tx         string `json:"tx,omitempty"`
	Path       string `json:"path,omitempty"`
	Commitment string `json:"commitment,omitempty"`
	At         int64  `json:"at"`
}

// The line kinds.
const (
	LineToken   = "token"
	LineCarrier = "carrier"
	LineDrop    = "drop"
)

// ErrLine is a journal line the index cannot read.
var ErrLine = errors.New("index: journal line does not read")

// TokenLine is the line of an admitted token.
func TokenLine(tx *transaction.Transaction, at time.Time) Line {
	l := Line{Kind: LineToken, Tx: hex.EncodeToString(tx.Bytes()), At: at.Unix()}
	if tx.MerklePath != nil {
		l.Path = hex.EncodeToString(tx.MerklePath.Bytes())
	}
	return l
}

// CarrierLine is the line of an admitted carrier.
func CarrierLine(tx *transaction.Transaction, at time.Time) Line {
	return Line{Kind: LineCarrier, Tx: hex.EncodeToString(tx.Bytes()), At: at.Unix()}
}

// DropLine is the line of a dropped carrier.
func DropLine(id [32]byte, at time.Time) Line {
	return Line{Kind: LineDrop, Commitment: hex.EncodeToString(id[:]), At: at.Unix()}
}

// Encode is the line as written, without its newline.
func (l Line) Encode() ([]byte, error) { return json.Marshal(l) }

// DecodeLine reads one line.
func DecodeLine(b []byte) (Line, error) {
	var l Line
	if err := json.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("%w: %v", ErrLine, err)
	}
	return l, nil
}

// ReadCarrier reads a carrier transaction the host admitted: its record by
// its magic, its commitment, and the outpoint it spends.
func ReadCarrier(tx *transaction.Transaction) (*borgrec.Carrier, error) {
	if len(tx.Inputs) != 1 || len(tx.Outputs) != 1 || tx.Outputs[0].LockingScript == nil {
		return nil, fmt.Errorf("%w: not a carrier", ErrLine)
	}
	rec, ok := pushdrop.FirstPush(*tx.Outputs[0].LockingScript)
	if !ok {
		return nil, fmt.Errorf("%w: no record", ErrLine)
	}
	c, err := borgrec.ReadCarrierRecord(rec, borgrec.Txid(tx))
	if err != nil {
		return nil, err
	}
	var src [32]byte
	copy(src[:], tx.Inputs[0].SourceTXID[:])
	c.Funding = borgrec.Outpoint(src, tx.Inputs[0].SourceTxOutIndex)
	return c, nil
}

// Apply rebuilds the index from one journal line, without admitting
// again: the host wrote the line after it admitted the object. A carrier
// is indexed without the cap, which held when it was admitted; the drops
// the cap and retention made follow as their own lines.
func (ix *Index) Apply(l Line) error {
	at := time.Unix(l.At, 0)
	switch l.Kind {
	case LineToken:
		b, err := hex.DecodeString(l.Tx)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrLine, err)
		}
		tx, err := transaction.NewTransactionFromBytes(b)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrLine, err)
		}
		if l.Path != "" {
			pb, err := hex.DecodeString(l.Path)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrLine, err)
			}
			if tx.MerklePath, err = transaction.NewMerklePathFromBinary(pb); err != nil {
				return fmt.Errorf("%w: %v", ErrLine, err)
			}
		}
		if _, err := borgrec.ReadToken(tx); err != nil {
			return err
		}
		ix.AddToken(tx, at)
	case LineCarrier:
		b, err := hex.DecodeString(l.Tx)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrLine, err)
		}
		tx, err := transaction.NewTransactionFromBytes(b)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrLine, err)
		}
		c, err := ReadCarrier(tx)
		if err != nil {
			return err
		}
		ix.restoreCarrier(tx, c, at)
	case LineDrop:
		b, ok := lowerHex(l.Commitment, 32)
		if !ok {
			return fmt.Errorf("%w: commitment", ErrLine)
		}
		ix.Drop([32]byte(b))
	default:
		return fmt.Errorf("%w: kind %q", ErrLine, l.Kind)
	}
	return nil
}

func (ix *Index) restoreCarrier(tx *transaction.Transaction, c *borgrec.Carrier, at time.Time) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.carriers[c.Commitment] != nil {
		return
	}
	ix.carriers[c.Commitment] = &carrier{c: c, tx: tx, admitted: at, current: at}
	ix.funding[c.Funding] = append(ix.funding[c.Funding], c.Commitment)
	ix.views = map[Org]*View{}
}

// Restarted moves the retention clock of every committed carrier to now:
// when a carrier was last current is not journaled, and a later clock only
// keeps it longer.
func (ix *Index) Restarted() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	now := ix.now()
	for _, c := range ix.carriers {
		if c.current.Before(now) {
			c.current = now
		}
	}
}

// Tx is a transaction the index holds, token or carrier, for a host that
// answers from the index.
func (ix *Index) Tx(id [32]byte) (*transaction.Transaction, bool) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if t := ix.tokens[id]; t != nil {
		return t.tx, true
	}
	if c := ix.carriers[id]; c != nil {
		return c.tx, true
	}
	return nil, false
}
