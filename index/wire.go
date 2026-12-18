package index

import (
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/chaintoken"
)

// The submission shapes (docs/host.md, "Admission"). A host reads the BEEF
// exactly as declared on the wire (bcommon chaintoken.ReadWire) and holds it
// to exactly what the object needs, so two hosts given the same bytes decide
// the same and nobody can attach anything to a submission:
//
//   - a token: a BEEF V1 or V2, never Atomic, of the token and each
//     transaction its rule reads (its parent; a root token's anchor
//     transaction; a first token's chain tree), each carried whole and once,
//     each proven, one BUMP per block flagging exactly the transactions of
//     the submission in that block and holding only the leaves their paths
//     need;
//   - a carrier: the carrier unproven and its funding tree proven; a group
//     record at gseq above 0 also its predecessor's carrier, unproven, and
//     that carrier's funding tree, proven (once when it is the same tree).

// exact holds w to the transactions want (the subject included), each
// whole and once, with proven those that carry a proof and every other one
// without, and every BUMP the exact union of the minimal paths of the
// proven transactions in its block.
func exact(w *chaintoken.Wire, want map[chainhash.Hash]bool) error {
	if w.Atomic || w.AnyTxidOnly() {
		return fmt.Errorf("%w: an Atomic BEEF or a txid-only entry", chaintoken.ErrBEEF)
	}
	if len(w.Entries) != len(want) {
		return fmt.Errorf("%w: %d transactions, the object needs %d", chaintoken.ErrBEEF, len(w.Entries), len(want))
	}
	byBump := map[int][]chainhash.Hash{}
	seen := map[chainhash.Hash]bool{}
	for _, e := range w.Entries {
		proven, ok := want[e.Txid]
		if !ok || seen[e.Txid] || e.Tx == nil {
			return fmt.Errorf("%w: a transaction the object does not need, or one twice", chaintoken.ErrBEEF)
		}
		seen[e.Txid] = true
		if proven != (e.Bump >= 0) {
			return fmt.Errorf("%w: a transaction proven that must not be, or unproven that must be", chaintoken.ErrBEEF)
		}
		if proven {
			byBump[e.Bump] = append(byBump[e.Bump], e.Txid)
		}
	}
	heights := map[uint32]bool{}
	for i, mp := range w.Bumps {
		ids := byBump[i]
		if len(ids) == 0 {
			return fmt.Errorf("%w: a BUMP no transaction names", chaintoken.ErrBEEF)
		}
		if heights[mp.BlockHeight] {
			return fmt.Errorf("%w: two paths of one block, which BEEF writers merge", chaintoken.ErrBEEF)
		}
		heights[mp.BlockHeight] = true
		if !UnionPath(mp, ids) {
			return fmt.Errorf("%w: a path that is not exactly the union of the minimal paths of its transactions", chaintoken.ErrBEEF)
		}
	}
	return nil
}

// UnionPath reports whether mp is exactly the union of the minimal paths of
// the txids ids in one block: at the lowest level each of them, flagged as
// a txid and no other leaf flagged, and their siblings; above that only the
// siblings of their ancestors. A sibling that is itself an ancestor of
// another of them can be computed and MAY be left out; every other sibling
// MUST be there, and nothing else may be. For one txid it is bcommon
// chaintoken.MinimalPath, for two MergedPath.
func UnionPath(mp *transaction.MerklePath, ids []chainhash.Hash) bool {
	if mp == nil || len(mp.Path) == 0 || len(ids) == 0 {
		return false
	}
	set := make([]map[uint64]bool, len(mp.Path))
	for h, level := range mp.Path {
		set[h] = map[uint64]bool{}
		for _, e := range level {
			if _, dup := set[h][e.Offset]; dup {
				return false
			}
			set[h][e.Offset] = e.Txid != nil && *e.Txid
		}
	}
	var offs []uint64
	for _, id := range ids {
		found := false
		for _, e := range mp.Path[0] {
			if e.Hash != nil && *e.Hash == id && e.Txid != nil && *e.Txid {
				offs = append(offs, e.Offset)
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	flagged := 0
	for _, isTxid := range set[0] {
		if isTxid {
			flagged++
		}
	}
	if flagged != len(ids) {
		return false
	}
	sort.Slice(offs, func(i, j int) bool { return offs[i] < offs[j] })
	for h := range set {
		ancestors := map[uint64]bool{}
		for _, o := range offs {
			ancestors[o>>uint(h)] = true
		}
		allowed := map[uint64]bool{}
		for x := range ancestors {
			allowed[x^1] = true
			if h == 0 {
				allowed[x] = true
			}
		}
		for off := range set[h] {
			if !allowed[off] {
				return false
			}
		}
		for x := range ancestors {
			if h == 0 && !set[0][x] {
				return false
			}
			if _, have := set[h][x^1]; !have && !ancestors[x^1] {
				return false
			}
		}
	}
	return true
}
