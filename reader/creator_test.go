package reader_test

import (
	"bytes"
	"testing"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/reader"
)

// checkCreator holds Creator to the org key of the vector's seq 0 token
// (the spine's first txid), and reports whether it differs from the tip's
// root key: a handover or a recovery moved the root, never the creator.
func checkCreator(t *testing.T, o *reader.Org, hexes map[string]string) (moved bool) {
	t.Helper()
	c, ok := o.Creator()
	if !ok {
		t.Fatal("Creator not shown on a verified read")
	}
	var want []byte
	for _, h := range hexes {
		tx := txOf(t, h)
		if borgrec.Txid(tx) != o.Walk.Spine[0] {
			continue
		}
		tok, err := borgrec.ReadToken(tx)
		if err != nil || tok.Org == nil {
			t.Fatalf("seq 0 token: %v", err)
		}
		want = tok.Org.Org
	}
	if want == nil || !bytes.Equal(c, want) {
		t.Fatalf("Creator %x, the seq 0 token's key %x", c, want)
	}
	return !bytes.Equal(c, o.Walk.TipOrg.Org)
}

// A created organization's creator is its root; a read that lacks the seq
// 0 token shows none.
func TestCreator(t *testing.T) {
	f := newFixture(t)
	o := f.read(t, f.reader())
	c, ok := o.Creator()
	if !ok || !bytes.Equal(c, o.Walk.TipOrg.Org) || !bytes.Equal(c, o.Roots()[0]) {
		t.Fatalf("created: %x %v, root %x", c, ok, o.Walk.TipOrg.Org)
	}
	reader.DropPath(o)
	if c, ok := o.Creator(); ok || c != nil {
		t.Fatalf("no seq 0 token: %x %v", c, ok)
	}
	if c, ok := (&reader.Org{}).Creator(); ok || c != nil {
		t.Fatalf("no walk: %x %v", c, ok)
	}
}
