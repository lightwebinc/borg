package borgrec_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/vectors2"
)

func str(v any) string { s, _ := v.(string); return s }

func id32(t *testing.T, h string) [32]byte {
	t.Helper()
	b := raw(t, h)
	if len(b) != 32 {
		t.Fatalf("%q is not 32 bytes", h)
	}
	return [32]byte(b)
}

func origin36(t *testing.T, h string) [borgrec.OriginLen]byte {
	t.Helper()
	b := raw(t, h)
	if len(b) != borgrec.OriginLen {
		t.Fatalf("%q is not an origin", h)
	}
	return [borgrec.OriginLen]byte(b)
}

func group16(t *testing.T, h string) [borgrec.GroupIDLen]byte {
	t.Helper()
	b := raw(t, h)
	if len(b) != borgrec.GroupIDLen {
		t.Fatalf("%q is not a group identifier", h)
	}
	return [borgrec.GroupIDLen]byte(b)
}

// Every carrier of the carrier families: the verdict from the two
// transactions, and, when admitted, what a token would commit it by.
func TestCarrierVectors(t *testing.T) {
	admitted := map[borgrec.Kind]int{}
	refused := 0
	for _, family := range []string{"grant-v2", "policy-v2", "group-v2", "page-v2"} {
		for _, c := range load(t, family) {
			if c.Hex["carrier"] == "" {
				continue
			}
			t.Run(family+"/"+c.Name, func(t *testing.T) {
				got, err := borgrec.CheckCarrierTx(txOf(t, c.Hex["carrier"]), txOf(t, c.Hex["tree"]))
				if v := verdict(err); v != c.Expect["verdict"] {
					t.Fatalf("verdict %s (%v), want %v", v, err, c.Expect["verdict"])
				}
				if err != nil {
					refused++
					return
				}
				admitted[got.Kind]++
				if hex.EncodeToString(got.Commitment[:]) != c.Expect["commitment"] || string(got.Kind) != c.Expect["kind"] ||
					hex.EncodeToString(got.Head.Issuer) != c.Expect["issuer"] {
					t.Fatal("commitment, kind or issuer")
				}
				if k, e, ok := got.Entry(); ok {
					if k.String() != c.Expect["set"] || hex.EncodeToString(e.Qualifier) != c.Expect["qualifier"] {
						t.Fatalf("entry %s %x", k, e.Qualifier)
					}
					if borgrec.CheckQualifier(k, e.Qualifier) != nil {
						t.Fatal("the carrier's own qualifier is not its set's")
					}
				} else if got.Kind != borgrec.KindWrap {
					t.Fatal("no entry")
				}
				// The record read alone is the same record, and encodes to
				// itself.
				alone, err := borgrec.ReadCarrierRecord(got.Record, got.Commitment)
				if err != nil || alone.Kind != got.Kind {
					t.Fatalf("read alone: %v", err)
				}
				var again []byte
				switch {
				case alone.Grant != nil:
					again, err = alone.Grant.Encode()
				case alone.Group != nil:
					again, err = alone.Group.Encode()
				case alone.Policy != nil:
					again, err = alone.Policy.Encode()
				case alone.Wrap != nil:
					again, err = alone.Wrap.Encode()
				case alone.Page != nil:
					again, err = alone.Page.Encode()
				}
				if err != nil || !bytes.Equal(again, got.Record) {
					t.Fatalf("the record does not round trip: %v", err)
				}
			})
		}
	}
	for _, k := range []borgrec.Kind{borgrec.KindGrant, borgrec.KindPolicy, borgrec.KindGroup, borgrec.KindWrap, borgrec.KindPage} {
		if admitted[k] == 0 {
			t.Errorf("no %s carrier admitted", k)
		}
	}
	if refused < 5 {
		t.Errorf("only %d carriers refused", refused)
	}
}

func TestEffectiveVectors(t *testing.T) {
	n := 0
	for _, c := range load(t, "policy-v2") {
		in, ok := c.Expect["permissions"]
		if !ok {
			continue
		}
		n++
		t.Run(c.Name, func(t *testing.T) {
			input := c.Input
			sub := input["subject"].(map[string]any)
			s := borgrec.Subject{Key: raw(t, str(sub["key"])), Member: sub["member"] == true}
			for _, g := range anyList(sub["groups"]) {
				s.Groups = append(s.Groups, group16(t, str(g)))
			}
			type membership struct {
				hall   string
				origin [borgrec.OriginLen]byte
				groups [][borgrec.GroupIDLen]byte
			}
			var of []membership
			for _, m := range anyList(sub["memberOf"]) {
				mm := m.(map[string]any)
				x := membership{hall: str(mm["hall"]), origin: origin36(t, str(mm["origin"]))}
				for _, g := range anyList(mm["groups"]) {
					x.groups = append(x.groups, group16(t, str(g)))
				}
				of = append(of, x)
			}
			s.MemberOf = func(r borgrec.OrgRef) bool {
				for _, m := range of {
					if m.hall != r.Hall || m.origin != r.Origin {
						continue
					}
					if r.Group == nil {
						return true
					}
					for _, g := range m.groups {
						if g == *r.Group {
							return true
						}
					}
				}
				return false
			}
			var set []borgrec.PolicyRecord
			for _, e := range anyList(input["entries"]) {
				em := e.(map[string]any)
				r := borgrec.PolicyRecord{Entry: borgrec.Entry{Commitment: id32(t, str(em["commitment"])), Qualifier: raw(t, str(em["qualifier"]))}}
				if h := str(em["record"]); h != "" {
					p, err := borgrec.DecodePolicy(raw(t, h))
					if err != nil {
						t.Fatal(err)
					}
					r.Record = p
				}
				set = append(set, r)
			}
			got := borgrec.Effective(str(input["hall"]), origin36(t, str(input["origin"])), s, set, time.Unix(int64(input["now"].(float64)), 0))
			if fmt.Sprint(got) != fmt.Sprint(anyStrings(in)) {
				t.Fatalf("got %v, want %v", got, in)
			}
		})
	}
	if n < 10 {
		t.Fatalf("only %d effective cases", n)
	}
}

func anyList(v any) []any { a, _ := v.([]any); return a }

func anyStrings(v any) []string {
	out := []string{}
	for _, x := range anyList(v) {
		out = append(out, str(x))
	}
	return out
}

func TestGroupVectors(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range load(t, "group-v2") {
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			switch {
			case c.Name == "epoch-id":
				id := borgrec.EpochID(str(c.Input["hall"]), origin36(t, str(c.Input["origin"])), group16(t, str(c.Input["group"])),
					uint32(c.Input["epoch"].(float64)), id32(t, str(c.Input["commitment"])))
				key := borgrec.ReleaseKeyID(id, uint32(c.Input["epoch"].(float64)))
				if hex.EncodeToString(id[:]) != c.Expect["epochId"] || hex.EncodeToString(key[:]) != c.Expect["releaseKeyId"] ||
					borgrec.ReleaseInvoice(id, 1) != c.Expect["invoice"] {
					t.Fatal("epoch id")
				}
				if borgrec.Commitment(id32(t, str(c.Input["epochKey"]))) != id32(t, str(c.Input["commitment"])) {
					t.Fatal("the commitment is not the epoch key's")
				}
			case c.Input["entries"] != nil:
				var rs []borgrec.GroupRecord
				var es []borgrec.Entry
				for _, r := range anyList(c.Input["entries"]) {
					rm := r.(map[string]any)
					es = append(es, borgrec.Entry{Commitment: id32(t, str(rm["commitment"])), Qualifier: raw(t, str(rm["qualifier"]))})
					if rm["record"] == nil {
						continue
					}
					g, err := borgrec.DecodeGroup(raw(t, str(rm["record"])))
					if err != nil {
						t.Fatal(err)
					}
					rs = append(rs, borgrec.GroupRecord{Commitment: id32(t, str(rm["commitment"])), Record: g})
				}
				st, err := borgrec.ReadGroup(str(c.Input["hall"]), origin36(t, str(c.Input["origin"])), group16(t, str(c.Input["group"])), es, rs)
				if v := verdict(err); v != c.Expect["verdict"] {
					t.Fatalf("verdict %s (%v), want %v", v, err, c.Expect["verdict"])
				}
				if err != nil {
					return
				}
				var ms []string
				for _, m := range st.Members {
					ms = append(ms, hex.EncodeToString(m))
				}
				id := st.Tip.EpochID()
				if fmt.Sprint(ms) != fmt.Sprint(anyStrings(c.Expect["members"])) || float64(st.Tip.Epoch) != c.Expect["epoch"] ||
					hex.EncodeToString(id[:]) != c.Expect["epochId"] {
					t.Fatal("members, epoch or epoch id")
				}
			case c.Name == "receiving-key":
				k, err := borgrec.ReceivingKey(id32(t, str(c.Input["epochKey"])), str(c.Input["hall"]), origin36(t, str(c.Input["origin"])),
					group16(t, str(c.Input["group"])), uint32(c.Input["epoch"].(float64)))
				if err != nil || hex.EncodeToString(k.PubKey().Compressed()) != c.Expect["receive"] {
					t.Fatal("receiving key")
				}
			case strings.HasPrefix(c.Name, "wrap-refused-"):
				_, err := borgrec.DecodeWrap(raw(t, c.Hex["record"]))
				if v := verdict(err); err == nil || v != c.Expect["verdict"] {
					t.Fatalf("verdict %s (%v), want %v", v, err, c.Expect["verdict"])
				}
			case c.Expect["decode"] != nil:
				_, err := borgrec.DecodeGroup(raw(t, c.Hex["record"]))
				if v := verdict(err); v != c.Expect["decode"] {
					t.Fatalf("decode %s (%v), want %v", v, err, c.Expect["decode"])
				}
			case c.Hex["next"] != "":
				prev, err := borgrec.DecodeGroup(raw(t, c.Hex["prev"]))
				if err != nil {
					t.Fatal(err)
				}
				next, err := borgrec.DecodeGroup(raw(t, c.Hex["next"]))
				if err != nil {
					t.Fatal(err)
				}
				if v := verdict(borgrec.CheckGroupTransition(prev, id32(t, c.Hex["prevCommitment"]), next)); v != c.Expect["verdict"] {
					t.Fatalf("verdict %s, want %v", v, c.Expect["verdict"])
				}
			}
		})
	}
	for _, n := range []string{"line", "fork", "line-with-the-rotation-removed", "wraps-named-and-not", "epoch-id", "receiving-key", "transition-epoch-falls", "wrap-refused-key-id"} {
		if !seen[n] {
			t.Errorf("no %s case", n)
		}
	}
}

// A member opens its wrap through a wallet and checks the key against the
// group record's commitment; a wrap to another member does not open.
func TestUnwrap(t *testing.T) {
	var wrapC, groupC *borgrec.Carrier
	for _, c := range load(t, "group-v2") {
		if c.Name != "wrap-epoch-0" && c.Name != "record-gseq-0" {
			continue
		}
		got, err := borgrec.CheckCarrierTx(txOf(t, c.Hex["carrier"]), txOf(t, c.Hex["tree"]))
		if err != nil {
			t.Fatal(err)
		}
		if got.Wrap != nil {
			wrapC = got
		} else {
			groupC = got
		}
	}
	if err := borgrec.CheckEpochRecord(groupC.Group, wrapC.Wrap); err != nil {
		t.Fatal(err)
	}
	issuer, _ := ec.PublicKeyFromBytes(wrapC.Head.Issuer)
	open := func(who vectors2.Party, commitment [32]byte) ([32]byte, error) {
		w, err := wallet.NewCompletedProtoWallet(who.Priv)
		if err != nil {
			t.Fatal(err)
		}
		for i, r := range wrapC.Wrap.Recipients() {
			if bytes.Equal(r, who.Pub()) {
				return borgrec.Unwrap(context.Background(), w, wrapC.Wrap.Entries[i], issuer, wrapC.Wrap.EpochID, uint32(wrapC.Wrap.Epoch), commitment)
			}
		}
		return borgrec.Unwrap(context.Background(), w, wrapC.Wrap.Entries[0], issuer, wrapC.Wrap.EpochID, uint32(wrapC.Wrap.Epoch), commitment)
	}
	k, err := open(vectors2.Alice, groupC.Group.Commitment)
	if err != nil || borgrec.Commitment(k) != groupC.Group.Commitment {
		t.Fatalf("the member does not open its wrap: %v", err)
	}
	if _, err := open(vectors2.Alice, [32]byte{1}); err == nil {
		t.Fatal("a key that is not the commitment's was taken")
	}
	if _, err := open(vectors2.Bob, groupC.Group.Commitment); err == nil {
		t.Fatal("a key that is not a recipient opened a wrap")
	}
	other := *wrapC.Wrap
	other.Epoch = 1
	if borgrec.CheckEpochRecord(groupC.Group, &other) == nil {
		t.Fatal("a wrap of another epoch passed the record's check")
	}
}

// The subject and the issuer each open an opaque grant's fields through a
// wallet; nobody else reads them from the record.
func TestGrantFields(t *testing.T) {
	for _, c := range load(t, "grant-v2") {
		if c.Name != "grant-opaque" && c.Name != "grant-by-root" {
			continue
		}
		got, err := borgrec.CheckCarrierTx(txOf(t, c.Hex["carrier"]), txOf(t, c.Hex["tree"]))
		if err != nil {
			t.Fatal(err)
		}
		g := got.Grant
		subject := vectors2.Carol
		if c.Name == "grant-by-root" {
			subject = vectors2.Alice
			if vals, err := g.CheckReveal(); err != nil || vals["scope"] != "member" || len(vals) != 2 {
				t.Fatalf("reveal: %v %v", vals, err)
			}
		} else if g.Reveal != nil {
			t.Fatal("an opaque grant reveals")
		}
		sw, _ := wallet.NewCompletedProtoWallet(subject.Priv)
		iw, _ := wallet.NewCompletedProtoWallet(vectors2.Root.Priv)
		for who, f := range map[string]func() (map[string]string, error){
			"subject": func() (map[string]string, error) { return g.OpenFields(context.Background(), sw) },
			"issuer":  func() (map[string]string, error) { return g.OpenFieldsAsIssuer(context.Background(), iw) },
		} {
			vals, err := f()
			if err != nil || vals["expiry"] != "2031-01-01T00:00:00Z" || vals["scope"] != "member" || len(vals) != 2 {
				t.Fatalf("%s %s: %v %v", c.Name, who, vals, err)
			}
		}
		if !borgrec.IsMembership("member") {
			t.Fatal("scope")
		}
	}
	for _, c := range load(t, "grant-v2") {
		if c.Name == "certificate-type" {
			if borgrec.GrantTypeBase64() != c.Expect["type"] {
				t.Fatal("certificate type")
			}
		}
	}
}

func TestPageVectors(t *testing.T) {
	for _, c := range load(t, "page-v2") {
		t.Run(c.Name, func(t *testing.T) {
			switch {
			case c.Name == "sealing-and-packing":
				key := id32(t, str(c.Input["epochKey"]))
				group := group16(t, str(c.Input["group"]))
				epoch := uint32(c.Input["epoch"].(float64))
				var entries []borgrec.IndexEntry
				for _, e := range anyList(c.Input["entries"]) {
					m := e.(map[string]any)
					entries = append(entries, borgrec.IndexEntry{App: str(m["app"]), Unit: str(m["unit"]), Key: raw(t, str(m["key"])),
						Label: str(m["label"]), Added: uint64(m["added"].(float64))})
				}
				sk, err := borgrec.SealingKey(key, group, epoch)
				if err != nil || hex.EncodeToString(sk[:]) != c.Expect["sealingKey"] {
					t.Fatalf("sealing key: %v", err)
				}
				pages, err := borgrec.Pack(entries)
				want := anyList(c.Expect["pages"])
				if err != nil || len(pages) != len(want) {
					t.Fatalf("%d pages, want %d: %v", len(pages), len(want), err)
				}
				for i, pe := range pages {
					w := want[i].(map[string]any)
					var units []string
					for _, e := range pe {
						units = append(units, e.App+"/"+e.Unit)
					}
					if fmt.Sprint(units) != fmt.Sprint(anyStrings(w["entries"])) {
						t.Fatalf("page %d holds %v", i, units)
					}
					plain, err := borgrec.PagePlain(pe)
					if err != nil || hex.EncodeToString(plain) != w["plaintext"] {
						t.Fatalf("page %d plaintext: %v", i, err)
					}
					back, err := borgrec.ParsePlain(plain)
					if err != nil || len(back) != len(pe) {
						t.Fatalf("page %d does not parse: %v", i, err)
					}
					p := &borgrec.Page{Group: group, Epoch: uint64(epoch)}
					p.Hall, p.Origin = str(c.Input["hall"]), origin36(t, str(c.Input["origin"]))
					copy(p.Nonce[:], raw(t, str(w["nonce"])))
					if err := p.Seal(key, pe); err != nil || hex.EncodeToString(p.Sealed) != w["sealed"] || len(p.Sealed) != borgrec.PageSealedLen {
						t.Fatalf("page %d sealed: %v", i, err)
					}
					if _, err := p.Open(key); err != nil {
						t.Fatal(err)
					}
					p.Epoch++
					if _, err := p.Open(key); verdict(err) != "page" {
						t.Fatal("a page opened under another epoch's sealing key")
					}
				}
			case c.Hex["plaintext"] != "":
				_, err := borgrec.ParsePlain(raw(t, c.Hex["plaintext"]))
				if verdict(err) != c.Expect["verdict"] {
					t.Fatalf("%v", err)
				}
			}
		})
	}
	// An entry whose added ends in zero bytes still parses: the padding
	// begins after the item, not after its last non-zero byte.
	for _, added := range []uint64{0, 256, 1 << 32, 1 << 40} {
		e := []borgrec.IndexEntry{{App: "bweb", Unit: "u", Key: vectors2.Root.Pub(), Label: "l", Added: added}}
		plain, err := borgrec.PagePlain(e)
		if err != nil {
			t.Fatal(err)
		}
		back, err := borgrec.ParsePlain(plain)
		if err != nil || len(back) != 1 || back[0].Added != added {
			t.Fatalf("added %d: %v", added, err)
		}
	}
	if pages, err := borgrec.Pack(nil); err != nil || len(pages) != 0 {
		t.Fatal("no entries is no page")
	}
	dup := []borgrec.IndexEntry{{App: "a", Unit: "u", Key: vectors2.Root.Pub(), Label: "l"}, {App: "a", Unit: "u", Key: vectors2.Root.Pub(), Label: "m"}}
	if _, err := borgrec.Pack(dup); verdict(err) != "page" {
		t.Fatal("two entries of one unit packed")
	}
}

func TestQualifierVectors(t *testing.T) {
	yes, no := 0, 0
	for _, c := range load(t, "qualifier-v2") {
		t.Run(c.Name, func(t *testing.T) {
			got, err := borgrec.ReadCarrierRecord(raw(t, c.Hex["record"]), id32(t, c.Hex["commitment"]))
			if err != nil {
				t.Fatal(err)
			}
			var set borgrec.SetKind
			for k := borgrec.SetRoll; k <= borgrec.SetIndex; k++ {
				if k.String() == c.Input["set"] {
					set = k
				}
			}
			counts := got.Counts(set, borgrec.Entry{Commitment: got.Commitment, Qualifier: raw(t, c.Hex["qualifier"])}, str(c.Input["hall"]), origin36(t, c.Hex["origin"]))
			if counts != c.Expect["counts"] {
				t.Fatalf("counts %v, want %v", counts, c.Expect["counts"])
			}
			if counts {
				yes++
			} else {
				no++
			}
		})
	}
	if yes < 4 || no < 8 {
		t.Fatalf("%d count and %d do not", yes, no)
	}
}

// Records of the carriers refuse what their own rules refuse.
func TestCarrierRecordRefusals(t *testing.T) {
	head := borgrec.Head{Hall: vectors2.Hall, Issuer: vectors2.Root.Pub()}
	alice := vectors2.Alice.Pub()
	group := func(mut func(g *borgrec.Group)) error {
		g := &borgrec.Group{Head: head, Name: "Team", Add: [][]byte{alice}, Count: 1, Members: borgrec.MembersRoot([][]byte{alice}), Created: 1, Receive: alice}
		if _, err := g.Encode(); err != nil {
			t.Fatalf("the base group record: %v", err)
		}
		mut(g)
		_, err := g.Encode()
		return err
	}
	for name, c := range map[string]struct {
		err    error
		reason string
	}{
		"group gseq 0 with a prev":       {group(func(g *borgrec.Group) { g.Prev = [32]byte{1} }), "chain"},
		"group gseq 0 at epoch 1":        {group(func(g *borgrec.Group) { g.Epoch = 1 }), "chain"},
		"group gseq 0 that removes":      {group(func(g *borgrec.Group) { g.Remove = [][]byte{vectors2.Bob.Pub()} }), "count"},
		"group epochSeq after gseq":      {group(func(g *borgrec.Group) { g.EpochSeq = 1 }), "chain"},
		"group adds the anyone key":      {group(func(g *borgrec.Group) { g.Add = [][]byte{borgrec.AnyoneKey()} }), "members"},
		"group 1,025 members":            {group(func(g *borgrec.Group) { g.Count = 1025 }), "range"},
		"group 65 wraps":                 {group(func(g *borgrec.Group) { g.Wraps = make([][32]byte, 65) }), "list"},
		"group wraps descending":         {group(func(g *borgrec.Group) { g.Wraps = [][32]byte{{2}, {1}} }), "list"},
		"group empty name":               {group(func(g *borgrec.Group) { g.Name = "" }), "name"},
		"group issuer is the anyone key": {group(func(g *borgrec.Group) { g.Issuer = borgrec.AnyoneKey() }), "identity"},
		"group hall":                     {group(func(g *borgrec.Group) { g.Hall = "x" }), "hall"},
	} {
		if got := verdict(c.err); got != c.reason {
			t.Errorf("%s: got %s (%v), want %s", name, got, c.err, c.reason)
		}
	}
	// A lone record above gseq 0 that folds on its own is still no line.
	lone := &borgrec.Group{Head: head, Seq: 1, Prev: [32]byte{1}, Name: "Team", Add: [][]byte{alice}, Count: 1, Members: borgrec.MembersRoot([][]byte{alice}), Created: 1, Receive: alice}
	if _, err := lone.Encode(); err != nil {
		t.Fatal(err)
	}
	loneEntry := []borgrec.Entry{{Qualifier: borgrec.GroupQualifier(lone.Group, 0)}}
	if _, err := borgrec.ReadGroup(head.Hall, head.Origin, lone.Group, loneEntry, []borgrec.GroupRecord{{Record: lone}}); verdict(err) != "group-line" {
		t.Fatalf("a group with no first record was read: %v", err)
	}
	if _, err := borgrec.ReadGroup(head.Hall, head.Origin, lone.Group, nil, nil); verdict(err) != "group-line" {
		t.Fatal("a group with no entry was read")
	}
	// A record no entry of the set names is not part of the group.
	if _, err := borgrec.ReadGroup(head.Hall, head.Origin, lone.Group, nil, []borgrec.GroupRecord{{Record: lone}}); verdict(err) != "group-line" {
		t.Fatal("a record outside the set was read")
	}
	// Wrap entries.
	eid := borgrec.EpochID(vectors2.Hall, head.Origin, [16]byte{}, 0, [32]byte{7})
	k := [32]byte{31: 9}
	entry := func(to *ec.PublicKey, id [32]byte, epoch uint32) []byte {
		b, err := borgrec.WrapWithIV(vectors2.Root.Priv, to, id, epoch, k, [32]byte{})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	a, b := vectors2.Alice.Priv.PubKey(), vectors2.Bob.Priv.PubKey()
	lo, hi := entry(a, eid, 0), entry(b, eid, 0)
	if bytes.Compare(a.Compressed(), b.Compressed()) > 0 {
		lo, hi = hi, lo
	}
	wrap := func(issuer []byte, entries ...[]byte) error {
		w := &borgrec.WrapRecord{Head: borgrec.Head{Hall: vectors2.Hall, Issuer: issuer}, EpochID: eid, Entries: entries}
		_, err := w.Encode()
		return err
	}
	seventeen := make([][]byte, 17)
	for i := range seventeen {
		seventeen[i] = lo
	}
	for name, c := range map[string]struct {
		err    error
		reason string
	}{
		"wrap ok":                       {wrap(vectors2.Root.Pub(), lo, hi), "ok"},
		"wrap no entries":               {wrap(vectors2.Root.Pub()), "list"},
		"wrap 17 entries":               {wrap(vectors2.Root.Pub(), seventeen...), "list"},
		"wrap recipients descending":    {wrap(vectors2.Root.Pub(), hi, lo), "entry"},
		"wrap recipient twice":          {wrap(vectors2.Root.Pub(), lo, lo), "entry"},
		"wrap sender is not the issuer": {wrap(vectors2.Devices[0].Pub(), lo), "entry"},
		"wrap of another epoch id":      {wrap(vectors2.Root.Pub(), entry(a, [32]byte{1}, 0)), "entry"},
		"wrap of another epoch":         {wrap(vectors2.Root.Pub(), entry(a, eid, 1)), "entry"},
		"wrap entry short":              {wrap(vectors2.Root.Pub(), lo[:len(lo)-1]), "entry"},
	} {
		if got := verdict(c.err); got != c.reason {
			t.Errorf("%s: got %s (%v), want %s", name, got, c.err, c.reason)
		}
	}
	// A version 1 magic is refused by every decoder, and no decoder reads
	// another record's magic.
	for _, c := range load(t, "qualifier-v2") {
		rec := raw(t, c.Hex["record"])
		v1 := bytes.Replace(rec, []byte{'b', 'o', rec[bytes.Index(rec, []byte("bo"))+2], 0x02}, []byte{'b', 'o', rec[bytes.Index(rec, []byte("bo"))+2], 0x01}, 1)
		if _, err := borgrec.ReadCarrierRecord(v1, [32]byte{}); err == nil {
			t.Fatalf("%s: a version 1 magic was read", c.Name)
		}
		if _, err := borgrec.DecodeOrg(rec); verdict(err) != "magic" {
			t.Fatalf("%s: read as an organization record: %v", c.Name, err)
		}
	}
}
