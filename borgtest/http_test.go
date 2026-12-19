package borgtest_test

import (
	"context"
	"testing"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/borgtest"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/reader"
)

// TestHTTPHost reads an organization and opens its group key through two
// HTTP hosts and hostclient, as an application does.
func TestHTTPHost(t *testing.T) {
	ctx := context.Background()
	w := borgtest.NewWorld()
	dev := borgtest.Devices[0]
	o := borgtest.NewOrg(w, borgtest.Hall, borgtest.Root, "http")
	id := borgtest.GroupID("http-team")
	g0 := o.GroupRecord(id, 0, 0, 0, [32]byte{}, nil, [][]byte{borgtest.Bob.Pub()}, nil)
	e0, c0 := o.Group(borgtest.Root, g0)
	mint := o.Mint(borgtest.Signers(borgtest.AllPerms, dev), e0)
	k := o.EpochKey(id, 0)
	wr, err := borgtest.WrapTo(o, borgtest.Root, id, 0, g0.Commitment, k, borgtest.Bob)
	if err != nil {
		t.Fatal(err)
	}
	g1 := o.GroupRecord(id, 1, 0, 0, c0, [][]byte{borgtest.Bob.Pub()}, nil, nil)
	g1.Wraps = [][32]byte{o.Wrap(borgtest.Root, wr)}
	e1, _ := o.Group(borgtest.Root, g1)
	o.Step(dev, []borgrec.Entry{e1}, nil)

	a, b := borgtest.NewHTTPHost(w), borgtest.NewHTTPHost(w)
	defer a.Close()
	defer b.Close()
	hosts, err := hostclient.Hosts(o.Hall, []string{a.URL, b.URL}, hostclient.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rd := &reader.Reader{Hosts: hosts, Spends: w.Spends(), Headers: w.Headers()}
	org, err := rd.Read(ctx, o.Hall, o.Origin)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	bw, _ := borgtest.Wallet(borgtest.Bob)
	got, err := org.OpenCurrent(ctx, bw, borgtest.Bob.Pub(), id)
	if err != nil || got.Key != k {
		t.Fatalf("open: %v", err)
	}
	if h, ok := org.Began(id, 0); !ok || h != w.Height(borgrec.Txid(mint)) {
		t.Fatalf("began epoch 0 at %d (%v), minted at %d", h, ok, w.Height(borgrec.Txid(mint)))
	}
	if _, ok := org.Began(id, 1); ok {
		t.Fatal("began an epoch never begun")
	}
	cs, err := hostclient.Clients([]string{a.URL, b.URL}, hostclient.Options{})
	if err != nil {
		t.Fatal(err)
	}
	origins, err := hostclient.OriginsOf(ctx, cs, o.Hall, borgtest.Root.Pub(), hostclient.Options{})
	if err != nil || len(origins) != 1 || origins[0] != o.Origin {
		t.Fatalf("origins %x: %v", origins, err)
	}
}
