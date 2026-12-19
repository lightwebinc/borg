package module

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	bmodule "github.com/lightwebinc/bcommon/module"
	"github.com/lightwebinc/bcommon/replay"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
)

// Ordered replay (bcommon module.Replayer): how this host fills a hall's
// topic from a sibling host, never by an unordered synchronization of
// unspent outputs. Everything answered is admitted here through the
// host's ordinary path, so every admission rule holds. A walk is four
// phases, each finished before the next reads the index:
//
//  1. tokens: for each organization the host knows in the hall (it holds
//     a token or a carrier of it), the peer's canonical path from the
//     first token (path), page by page. Each token is answered in the
//     submission its rule reads, assembled from the path: its parent, a
//     root step's anchor transaction (the latest root token before it),
//     and a first token's chain tree from the host's chain source
//     (BORG_ASSET_URL or BORG_CHAIN; without one, a gap);
//  2. voided: the tokens the held ones name as prev or base that the host
//     lacks, asked by txid (token), each after its parent: a resume or a
//     recovery may fold on a voided token;
//  3. carriers: for each such organization, every entry of the state after
//     the tip whose carrier the host lacks, asked by commitment (carrier),
//     group records in gseq order, each past gseq 0 with its predecessor;
//  4. wraps: the wraps the group records of each organization name that
//     the host lacks (carrier).
//
// What no class leads to is not replayed: an organization the host knows
// nothing of, a voided token no held token names as prev or base, a carrier
// no current entry commits, and an uncommitted carrier.

// KindsReplayed are the kinds a walk answers objects as.
var KindsReplayed = []string{replay.KindToken, "carrier"}

var _ bmodule.Replayer = (*Service)(nil)

// Replay implements bcommon module.Replayer for tm_borg_ topics.
func (s *Service) Replay(ctx context.Context, r *bmodule.ReplayRequest) (*bmodule.ReplayAnswer, error) {
	hall, ok := s.hallOf(r.Topic)
	if !ok {
		return nil, bmodule.ErrNoReplay
	}
	if !s.Restored() {
		return nil, errors.New("ls_borg: the index is not restored yet")
	}
	w := replay.New(r)
	w.MaxBEEF = s.o.MaxBEEF
	return w.Run(ctx, s.replayTokens(hall), s.replayVoided(hall), s.replayCarriers(hall, false), s.replayCarriers(hall, true))
}

// known are the organizations the host knows in hall, by origin hex.
func (s *Service) known(hall string) []string {
	seen := map[string]bool{}
	for _, k := range s.Index.KnownOrgs(hall) {
		seen[hex.EncodeToString(k.Origin[:])] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func orgOf(hall, origin string) (index.Org, bool) {
	b, err := hex.DecodeString(origin)
	if err != nil || len(b) != borgrec.OriginLen {
		return index.Org{}, false
	}
	k := index.Org{Hall: hall}
	copy(k.Origin[:], b)
	return k, true
}

func (s *Service) replayTokens(hall string) replay.Phase {
	return replay.Phase{
		Name:  "tokens",
		Items: func(context.Context, *replay.Walk) ([]string, error) { return s.known(hall), nil },
		Do: func(ctx context.Context, w *replay.Walk, origin string, page *string) (bool, error) {
			q := map[string]string{"class": index.ClassPath, "hall": hall, "origin": origin}
			if *page != "" {
				q["token"] = *page
			}
			outs, err := w.Ask(ctx, borgrec.LookupService, q)
			if err != nil {
				return false, err
			}
			// The path's transactions by txid, this page's, and the host's
			// own for what an earlier page answered.
			byID := map[[32]byte]*transaction.Transaction{}
			var order [][32]byte
			for _, o := range outs {
				if o.Vout != borgrec.VoutToken {
					continue
				}
				id := [32]byte(o.Txid)
				byID[id] = o.Tx
				order = append(order, id)
			}
			txOf := func(id [32]byte) *transaction.Transaction {
				if t := byID[id]; t != nil {
					return t
				}
				t, _ := s.Index.Tx(id)
				return t
			}
			var lastRoot [32]byte
			for i, id := range order {
				tx := byID[id]
				tok, err := borgrec.ReadToken(tx)
				if err != nil {
					w.Gap(fmt.Sprintf("path %s answered %x, not a token", origin[:12], id[:6]))
					return true, nil
				}
				o := tok.Org
				if i == 0 && *page != "" {
					// The page starts where the last one ended: answered.
					lastRoot = s.lastRootBefore(txOf, id)
					continue
				}
				want, err := w.Wanted(ctx, chainhash.Hash(id))
				if err != nil {
					return false, err
				}
				if want {
					read, after, gap := s.reads(ctx, tx, o, txOf, lastRoot)
					if gap != "" {
						w.Gap(gap)
						return true, nil
					}
					beef, err := index.SubmissionBEEF(append(read, tx)...)
					if err != nil {
						w.Gap(err.Error())
						return true, nil
					}
					obj := bmodule.ReplayObject{Txid: chainhash.Hash(id), BEEF: beef, Kind: replay.KindToken}
					for _, a := range after {
						if w.SentNow(a) {
							obj.After = append(obj.After, a)
						}
					}
					if err := w.Emit(obj); err != nil {
						return false, err
					}
				}
				if o.IsRoot() {
					lastRoot = id
				}
				*page = hex.EncodeToString(id[:])
			}
			more := len(outs) > 0 && bytes.Contains(outs[len(outs)-1].Context, []byte(`"more":true`))
			if !more {
				*page = ""
			}
			return !more, nil
		},
	}
}

// lastRootBefore is the latest root token at or before id on its prev
// chain, from the transactions given.
func (s *Service) lastRootBefore(txOf func([32]byte) *transaction.Transaction, id [32]byte) [32]byte {
	for n := 0; n < borgrec.MaxSafe; n++ {
		tx := txOf(id)
		if tx == nil {
			return [32]byte{}
		}
		tok, err := borgrec.ReadToken(tx)
		if err != nil {
			return [32]byte{}
		}
		if tok.Org.IsRoot() {
			return id
		}
		id = tok.Org.Prev
	}
	return [32]byte{}
}

// reads are the transactions a token's rule reads, parents first, and the
// txids of those a walk may have answered (its After); gap says why there
// are none.
func (s *Service) reads(ctx context.Context, tx *transaction.Transaction, o *borgrec.Org, txOf func([32]byte) *transaction.Transaction, lastRoot [32]byte) ([]*transaction.Transaction, []chainhash.Hash, string) {
	if o.Seq == 0 {
		if s.trees == nil {
			return nil, nil, "a first token, and no chain source for its chain tree"
		}
		in := tx.Inputs[0]
		raw, err := s.trees.TxRaw(ctx, in.SourceTXID.String())
		if err != nil {
			return nil, nil, fmt.Sprintf("the chain tree %s: %v", in.SourceTXID, err)
		}
		tree, err := transaction.NewTransactionFromBytes(raw)
		if err != nil {
			return nil, nil, fmt.Sprintf("the chain tree %s: %v", in.SourceTXID, err)
		}
		if tree.MerklePath, _, err = s.trees.Proof(ctx, in.SourceTXID.String()); err != nil || tree.MerklePath == nil {
			return nil, nil, fmt.Sprintf("the chain tree %s has no proof", in.SourceTXID)
		}
		return []*transaction.Transaction{tree}, nil, ""
	}
	parent := txOf(o.Prev)
	if parent == nil {
		return nil, nil, fmt.Sprintf("the parent of %x is not held", o.Prev[:6])
	}
	read := []*transaction.Transaction{parent}
	after := []chainhash.Hash{chainhash.Hash(o.Prev)}
	if o.IsRoot() && !o.IsRecovery() && index.KindOf(tx, o) == index.TokRootStep && lastRoot != o.Prev {
		anchor := txOf(lastRoot)
		if anchor == nil {
			return nil, nil, fmt.Sprintf("the anchor transaction of %x is not held", borgrec.Txid(tx))
		}
		read = append([]*transaction.Transaction{anchor}, read...)
		after = append(after, chainhash.Hash(lastRoot))
	}
	return read, after, ""
}

// replayVoided is phase 2: the tokens the held ones name as prev or base
// that the host lacks, voided tokens no path answers, asked by txid
// (token), each answered after its parent. Without them a fold on a voided
// base leaves every set unresolved.
func (s *Service) replayVoided(hall string) replay.Phase {
	return replay.Phase{
		Name:  "voided",
		Items: func(context.Context, *replay.Walk) ([]string, error) { return s.known(hall), nil },
		Do: func(ctx context.Context, w *replay.Walk, origin string, _ *string) (bool, error) {
			k, ok := orgOf(hall, origin)
			if !ok {
				return true, nil
			}
			fetched := map[[32]byte]*transaction.Transaction{}
			txOf := func(id [32]byte) *transaction.Transaction {
				if t := fetched[id]; t != nil {
					return t
				}
				t, _ := s.Index.Tx(id)
				return t
			}
			var visit func(id [32]byte, depth int) error
			visit = func(id [32]byte, depth int) error {
				if depth > borgrec.MaxSafe || fetched[id] != nil || s.Index.HasToken(id) || w.Sent(chainhash.Hash(id)) {
					return nil
				}
				tx, err := s.askToken(ctx, w, hall, id)
				if err != nil {
					return err
				}
				if tx == nil {
					w.Gap(fmt.Sprintf("token %x: the peer has none of this organization", id[:6]))
					return nil
				}
				tok, rerr := borgrec.ReadToken(tx)
				if rerr != nil || tok.Org.Hall != hall || tok.Org.Origin != k.Origin {
					w.Gap(fmt.Sprintf("token %x: the peer has none of this organization", id[:6]))
					return nil
				}
				fetched[id] = tx
				o := tok.Org
				if o.Seq > 0 && txOf(o.Prev) == nil {
					if err := visit(o.Prev, depth+1); err != nil {
						return err
					}
				}
				read, after, gap := s.reads(ctx, tx, o, txOf, s.lastRootBefore(txOf, o.Prev))
				if gap != "" {
					w.Gap(gap)
					return nil
				}
				beef, err := index.SubmissionBEEF(append(read, tx)...)
				if err != nil {
					w.Gap(err.Error())
					return nil
				}
				obj := bmodule.ReplayObject{Txid: chainhash.Hash(id), BEEF: beef, Kind: replay.KindToken}
				for _, a := range after {
					if w.SentNow(a) {
						obj.After = append(obj.After, a)
					}
				}
				return w.Emit(obj)
			}
			for _, id := range s.Index.MissingRefs(k) {
				if err := visit(id, 0); err != nil {
					return false, err
				}
			}
			return true, nil
		},
	}
}

// askToken asks the peer for a token by txid.
func (s *Service) askToken(ctx context.Context, w *replay.Walk, hall string, id [32]byte) (*transaction.Transaction, error) {
	outs, err := w.Ask(ctx, borgrec.LookupService, map[string]string{"class": index.ClassToken, "hall": hall, "token": hex.EncodeToString(id[:])})
	if err != nil {
		return nil, err
	}
	for _, o := range outs {
		if [32]byte(o.Txid) == id && o.Vout == borgrec.VoutToken && o.Tx != nil {
			return o.Tx, nil
		}
	}
	return nil, nil
}

// replayCarriers is phase 3 (the state's entries) or, with wraps, phase 4
// (the wraps the group records name).
func (s *Service) replayCarriers(hall string, wraps bool) replay.Phase {
	name := "carriers"
	if wraps {
		name = "wraps"
	}
	return replay.Phase{
		Name:  name,
		Items: func(context.Context, *replay.Walk) ([]string, error) { return s.known(hall), nil },
		Do: func(ctx context.Context, w *replay.Walk, origin string, _ *string) (bool, error) {
			k, ok := orgOf(hall, origin)
			if !ok {
				return true, nil
			}
			for _, id := range s.Index.Lacking(ctx, k, wraps) {
				if s.Index.HasCarrier(id) || w.Sent(chainhash.Hash(id)) {
					continue
				}
				if err := s.replayCarrier(ctx, w, hall, origin, id); err != nil {
					return false, err
				}
			}
			return true, nil
		},
	}
}

// replayCarrier asks for one carrier and answers it in its submission:
// its funding tree, and a group record's predecessor with its tree.
func (s *Service) replayCarrier(ctx context.Context, w *replay.Walk, hall, origin string, id [32]byte) error {
	c, tree, err := s.askCarrier(ctx, w, hall, origin, id)
	if err != nil || c == nil {
		return err
	}
	txs := []*transaction.Transaction{tree}
	var after []chainhash.Hash
	if rec, err := index.ReadCarrier(c); err == nil && rec.Kind == borgrec.KindGroup && rec.Group.Seq > 0 {
		pred, predTree, err := s.askCarrier(ctx, w, hall, origin, rec.Group.Prev)
		if err != nil || pred == nil {
			return err
		}
		txs = []*transaction.Transaction{predTree, pred}
		if borgrec.Txid(predTree) != borgrec.Txid(tree) {
			txs = append(txs, tree)
		}
		after = append(after, chainhash.Hash(rec.Group.Prev))
	}
	beef, err := index.SubmissionBEEF(append(txs, c)...)
	if err != nil {
		w.Gap(err.Error())
		return nil
	}
	obj := bmodule.ReplayObject{Txid: chainhash.Hash(id), BEEF: beef, Kind: "carrier"}
	for _, a := range after {
		if w.SentNow(a) {
			obj.After = append(obj.After, a)
		}
	}
	return w.Emit(obj)
}

// askCarrier asks the peer for a carrier by commitment and reads its
// funding tree from the BEEF answered.
func (s *Service) askCarrier(ctx context.Context, w *replay.Walk, hall, origin string, id [32]byte) (*transaction.Transaction, *transaction.Transaction, error) {
	outs, err := w.Ask(ctx, borgrec.LookupService, map[string]string{"class": index.ClassCarrier, "hall": hall, "origin": origin, "commitment": hex.EncodeToString(id[:])})
	if err != nil {
		return nil, nil, err
	}
	for _, o := range outs {
		if [32]byte(o.Txid) != id || len(o.Tx.Inputs) != 1 {
			continue
		}
		tree := o.Tx.Inputs[0].SourceTransaction
		if tree == nil || tree.MerklePath == nil {
			w.Gap(fmt.Sprintf("carrier %x answered without its proven funding tree", id[:6]))
			return nil, nil, nil
		}
		return o.Tx, tree, nil
	}
	w.Gap(fmt.Sprintf("carrier %x: the peer has none", id[:6]))
	return nil, nil, nil
}
