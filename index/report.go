package index

import (
	"bytes"
	"encoding/hex"
	"sort"
)

// Report is the view as the index-v2 vectors pin it: plain JSON values,
// hexadecimal lowercase, every list in a fixed order.
func (v *View) Report() map[string]any {
	ids := func(a [][32]byte) []string {
		out := make([]string, len(a))
		for i, id := range a {
			out[i] = hex.EncodeToString(id[:])
		}
		return out
	}
	r := map[string]any{"status": v.Walk.Status, "have": v.Have}
	if len(v.Path) == 0 {
		return r
	}
	r["tip"] = hex.EncodeToString(v.Walk.Tip[:])
	root := v.Walk.Root()
	r["root"] = hex.EncodeToString(root[:])
	r["rootHeight"] = v.Walk.RootHeight
	r["path"] = ids(v.Path)
	var voided [][32]byte
	for id, st := range v.Tokens {
		if st == TokenVoided {
			voided = append(voided, id)
		}
	}
	sort.Slice(voided, func(i, j int) bool { return bytes.Compare(voided[i][:], voided[j][:]) < 0 })
	r["voided"] = ids(voided)
	if v.Sets == nil {
		return r
	}
	sets := map[string]any{}
	for k, name := range SetNames {
		s := map[string]any{"status": SetResolved, "inconsistent": ids(v.Inconsistent[k])}
		if !v.Sets.Resolved[k] {
			s["status"] = SetUnresolved
		}
		entries := []any{}
		for _, e := range v.State[k] {
			entries = append(entries, map[string]any{"commitment": hex.EncodeToString(e.Commitment[:]), "qualifier": hex.EncodeToString(e.Qualifier), "status": e.Status})
		}
		s["entries"] = entries
		sets[name] = s
	}
	r["sets"] = sets
	groups := []any{}
	for _, g := range v.Groups {
		reports := g.Reports
		if reports == nil {
			reports = []string{}
		}
		groups = append(groups, map[string]any{"group": hex.EncodeToString(g.Group[:]), "status": g.Status, "epoch": g.Epoch, "gseq": g.Seq,
			"members": g.Members, "records": ids(g.Records), "wraps": ids(g.Wraps), "reports": reports})
	}
	r["groups"] = groups
	return r
}
