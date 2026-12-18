package vectors2

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/util"
)

// Blocks is a stand-in for the chain's headers and blocks: each block holds
// a filler coinbase and the transactions mined in it, so the vectors carry
// real Merkle paths a host checks against Blocks as its headers. It is a
// chaintracker.ChainTracker.
type Blocks struct {
	roots  map[uint32]chainhash.Hash
	leaves map[uint32][]chainhash.Hash
	at     map[chainhash.Hash]uint32
	TipAt  uint32
}

// NewBlocks is a chain with no blocks yet and its tip at tip.
func NewBlocks(tip uint32) *Blocks {
	return &Blocks{roots: map[uint32]chainhash.Hash{}, leaves: map[uint32][]chainhash.Hash{}, at: map[chainhash.Hash]uint32{}, TipAt: tip}
}

// Mine puts txs in one block at height, after a filler coinbase, sets each
// one's MerklePath to its own minimal path, and raises the tip to height.
func (b *Blocks) Mine(height uint32, txs ...*transaction.Transaction) {
	if _, ok := b.roots[height]; ok {
		panic(fmt.Sprintf("vectors2: block %d mined twice", height))
	}
	leaves := []chainhash.Hash{chainhash.Hash(Label("coinbase/%d", height))}
	for _, tx := range txs {
		id := chainhash.Hash(*tx.TxID())
		leaves = append(leaves, id)
		b.at[id] = height
	}
	b.leaves[height] = leaves
	b.roots[height] = root(leaves)
	for _, tx := range txs {
		tx.MerklePath = b.Path(height, chainhash.Hash(*tx.TxID()))
	}
	if height > b.TipAt {
		b.TipAt = height
	}
}

// Height is the block a txid was mined in.
func (b *Blocks) Height(id chainhash.Hash) (uint32, bool) {
	h, ok := b.at[id]
	return h, ok
}

func levels(leaves []chainhash.Hash) [][]chainhash.Hash {
	out := [][]chainhash.Hash{leaves}
	for len(out[len(out)-1]) > 1 {
		cur := out[len(out)-1]
		var up []chainhash.Hash
		for i := 0; i < len(cur); i += 2 {
			r := cur[i]
			if i+1 < len(cur) {
				r = cur[i+1]
			}
			l := cur[i]
			up = append(up, *transaction.MerkleTreeParent(&l, &r))
		}
		out = append(out, up)
	}
	return out
}

func root(leaves []chainhash.Hash) chainhash.Hash {
	l := levels(leaves)
	return l[len(l)-1][0]
}

// Path is the union of the minimal paths of ids in the block at height:
// each id flagged, the siblings each needs, and nothing a path can compute.
func (b *Blocks) Path(height uint32, ids ...chainhash.Hash) *transaction.MerklePath {
	lv := levels(b.leaves[height])
	var offs []uint64
	for _, id := range ids {
		for i, l := range lv[0] {
			if l == id {
				offs = append(offs, uint64(i))
			}
		}
	}
	yes := true
	var path [][]*transaction.PathElement
	for h := 0; h < len(lv)-1; h++ {
		anc := map[uint64]bool{}
		for _, o := range offs {
			anc[o>>uint(h)] = true
		}
		var level []*transaction.PathElement
		add := func(off uint64, txid bool) {
			for _, e := range level {
				if e.Offset == off {
					return
				}
			}
			if off >= uint64(len(lv[h])) {
				level = append(level, &transaction.PathElement{Offset: off, Duplicate: &yes})
				return
			}
			hash := lv[h][off]
			e := &transaction.PathElement{Offset: off, Hash: &hash}
			if txid {
				e.Txid = &yes
			}
			level = append(level, e)
		}
		for x := range anc {
			if h == 0 {
				add(x, true)
			}
			if !anc[x^1] {
				add(x^1, false)
			}
		}
		sort.Slice(level, func(i, j int) bool { return level[i].Offset < level[j].Offset })
		path = append(path, level)
	}
	return transaction.NewMerklePath(height, path)
}

// IsValidRootForHeight implements chaintracker.ChainTracker.
func (b *Blocks) IsValidRootForHeight(_ context.Context, r *chainhash.Hash, height uint32) (bool, error) {
	want, ok := b.roots[height]
	return ok && r != nil && *r == want && height <= b.TipAt, nil
}

// CurrentHeight implements chaintracker.ChainTracker.
func (b *Blocks) CurrentHeight(context.Context) (uint32, error) { return b.TipAt, nil }

// BEEF writes a BEEF V1 of the transactions in order (parents first): each
// mined one proven by one BUMP per block, the union of the paths of the
// transactions of that block; every other one unproven.
func (b *Blocks) BEEF(txs ...*transaction.Transaction) []byte {
	return b.BEEFUnproven(nil, txs...)
}

// BEEFUnproven is BEEF with the transactions in unproven carried without
// their proofs, mined or not.
func (b *Blocks) BEEFUnproven(unproven []*transaction.Transaction, txs ...*transaction.Transaction) []byte {
	skip := map[chainhash.Hash]bool{}
	for _, tx := range unproven {
		skip[chainhash.Hash(*tx.TxID())] = true
	}
	proven := func(id chainhash.Hash) (uint32, bool) {
		h, ok := b.at[id]
		return h, ok && !skip[id]
	}
	var heights []uint32
	byHeight := map[uint32][]chainhash.Hash{}
	for _, tx := range txs {
		id := chainhash.Hash(*tx.TxID())
		if h, ok := proven(id); ok {
			if _, seen := byHeight[h]; !seen {
				heights = append(heights, h)
			}
			byHeight[h] = append(byHeight[h], id)
		}
	}
	index := map[uint32]int{}
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0xEFBE0001))
	buf.Write(util.VarInt(len(heights)).Bytes())
	for i, h := range heights {
		index[h] = i
		buf.Write(b.Path(h, byHeight[h]...).Bytes())
	}
	buf.Write(util.VarInt(len(txs)).Bytes())
	for _, tx := range txs {
		raw := tx.Bytes()
		buf.Write(raw)
		if h, ok := proven(chainhash.Hash(*tx.TxID())); ok {
			buf.WriteByte(1)
			buf.Write(util.VarInt(index[h]).Bytes())
		} else {
			buf.WriteByte(0)
		}
	}
	return buf.Bytes()
}

// Roots are the block roots by height, hexadecimal in display order, for a
// vector to carry the headers a host checks against.
func (b *Blocks) Roots() map[string]string {
	out := map[string]string{}
	for h, r := range b.roots {
		out[fmt.Sprint(h)] = r.String()
	}
	return out
}

// HeadersOf is a chain tracker over roots as Roots writes them, at tip.
func HeadersOf(roots map[string]string, tip uint32) (*Blocks, error) {
	b := NewBlocks(tip)
	for hs, rs := range roots {
		var h uint32
		if _, err := fmt.Sscan(hs, &h); err != nil {
			return nil, err
		}
		r, err := chainhash.NewHashFromHex(rs)
		if err != nil {
			return nil, err
		}
		b.roots[h] = *r
	}
	return b, nil
}

func errorf(format string, a ...any) error { return fmt.Errorf(format, a...) }
