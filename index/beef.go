package index

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/util"
)

// SubmissionBEEF writes a submission in the shape admission takes: a BEEF
// V1 of txs in the order given (parents first), each carried whole once;
// those with a MerklePath proven, by one BUMP per block that is the union
// of their paths in that block. A replayer and a publisher assemble a
// token's or a carrier's submission with it from transactions they hold
// with their proofs.
func SubmissionBEEF(txs ...*transaction.Transaction) ([]byte, error) {
	var heights []uint32
	paths := map[uint32]*transaction.MerklePath{}
	for _, tx := range txs {
		mp := tx.MerklePath
		if mp == nil {
			continue
		}
		have, ok := paths[mp.BlockHeight]
		if !ok {
			heights = append(heights, mp.BlockHeight)
			paths[mp.BlockHeight] = clonePath(mp)
			continue
		}
		if len(have.Path) != len(mp.Path) {
			return nil, fmt.Errorf("index: two paths of block %d of different depths", mp.BlockHeight)
		}
		for h := range mp.Path {
			for _, e := range mp.Path[h] {
				merged := false
				for _, x := range have.Path[h] {
					if x.Offset == e.Offset {
						if e.Txid != nil && *e.Txid {
							x.Txid = e.Txid
						}
						merged = true
						break
					}
				}
				if !merged {
					c := *e
					have.Path[h] = append(have.Path[h], &c)
				}
			}
			sort.Slice(have.Path[h], func(i, j int) bool { return have.Path[h][i].Offset < have.Path[h][j].Offset })
		}
	}
	index := map[uint32]int{}
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0xEFBE0001))
	buf.Write(util.VarInt(len(heights)).Bytes())
	for i, h := range heights {
		index[h] = i
		buf.Write(paths[h].Bytes())
	}
	buf.Write(util.VarInt(len(txs)).Bytes())
	seen := map[chainhash.Hash]bool{}
	for _, tx := range txs {
		id := chainhash.Hash(*tx.TxID())
		if seen[id] {
			return nil, fmt.Errorf("index: %s twice", id)
		}
		seen[id] = true
		buf.Write(tx.Bytes())
		if tx.MerklePath != nil {
			buf.WriteByte(1)
			buf.Write(util.VarInt(index[tx.MerklePath.BlockHeight]).Bytes())
		} else {
			buf.WriteByte(0)
		}
	}
	return buf.Bytes(), nil
}

func clonePath(mp *transaction.MerklePath) *transaction.MerklePath {
	out := &transaction.MerklePath{BlockHeight: mp.BlockHeight, Path: make([][]*transaction.PathElement, len(mp.Path))}
	for h, level := range mp.Path {
		for _, e := range level {
			c := *e
			out.Path[h] = append(out.Path[h], &c)
		}
	}
	return out
}
