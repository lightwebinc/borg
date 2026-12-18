package borgtest_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/borgtest"
)

// TestGroupKeyOpens builds an organization with one group, wraps the
// epoch key to a member, and opens it through borg's reader, as an
// application's tests do.
func TestGroupKeyOpens(t *testing.T) {
	ctx := context.Background()
	w := borgtest.NewWorld()
	dev := borgtest.Devices[0]
	o := borgtest.NewOrg(w, borgtest.Hall, borgtest.Root, "kit")
	id := borgtest.GroupID("kit-team")
	g0 := o.GroupRecord(id, 0, 0, 0, [32]byte{}, nil, [][]byte{borgtest.Bob.Pub()}, nil)
	e0, c0 := o.Group(borgtest.Root, g0)
	o.Mint(borgtest.Signers(borgtest.AllPerms, dev), e0)

	k := o.EpochKey(id, 0)
	wr, err := borgtest.WrapTo(o, borgtest.Root, id, 0, g0.Commitment, k, borgtest.Bob)
	if err != nil {
		t.Fatal(err)
	}
	wc := o.Wrap(borgtest.Root, wr)
	g1 := o.GroupRecord(id, 1, 0, 0, c0, [][]byte{borgtest.Bob.Pub()}, nil, nil)
	g1.Wraps = [][32]byte{wc}
	e1, _ := o.Group(borgtest.Root, g1)
	o.Step(dev, []borgrec.Entry{e1}, nil)

	org, err := w.Reader().Read(ctx, o.Hall, o.Origin)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	bw, err := borgtest.Wallet(borgtest.Bob)
	if err != nil {
		t.Fatal(err)
	}
	got, err := org.OpenCurrent(ctx, bw, borgtest.Bob.Pub(), id)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got.Key != k || got.Epoch != 0 || !bytes.Equal(got.Issuer, borgtest.Root.Pub()) {
		t.Fatalf("opened %+v", got)
	}
	cw, _ := borgtest.Wallet(borgtest.Carol)
	if _, err := org.OpenCurrent(ctx, cw, borgtest.Carol.Pub(), id); err == nil {
		t.Fatal("a non-member opened the key")
	}
}
