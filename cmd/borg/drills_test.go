package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
)

func (r *rig) show() string { return r.must("org", "show") }

func (r *rig) tip() chainhash.Hash {
	r.t.Helper()
	for _, l := range strings.Split(r.show(), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "tip" {
			h, err := chainhash.NewHashFromHex(f[1])
			if err != nil {
				r.t.Fatal(err)
			}
			return *h
		}
	}
	r.t.Fatal("no tip")
	return chainhash.Hash{}
}

func has(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Fatalf("want %q in:\n%s", s, out)
		}
	}
}

func hasNot(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(out, s) {
			t.Fatalf("do not want %q in:\n%s", s, out)
		}
	}
}

func setup(t *testing.T, recovery bool) *rig {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	args := []string{"org", "create", "acme"}
	if recovery {
		args = append(args, "-recovery", key(2))
	}
	r.must(args...)
	r.must("group", "create", "vault", "-member", key(3))
	return r
}

// TestDevicePairAndOut: D3, a device by its own wallet is paired (granted,
// a signer, in a group), then put out.
func TestDevicePairAndOut(t *testing.T) {
	r := setup(t, true)
	r.must("device", "pair", "-device-wallet", "w:5", "-group", "vault")
	has(t, r.show(), "signer   "+key(5), "quorum   1", "roll     2 grants")
	has(t, r.must("group", "list"), key(5))
	r.want(exitRefused, "already", "device", "pair", key(5))
	r.must("device", "out", key(5))
	o := r.show()
	has(t, o, "roll     1 grants", "quorum   0")
	hasNot(t, o, "signer   ")
	hasNot(t, r.must("group", "list"), key(5))

	nr := setup(t, false)
	nr.want(exitRefused, "no recovery key", "device", "pair", key(5))
}

// TestHaltAndResume: D5, a spend of the tip's token output that is not a
// step halts the chain; commands refuse with an alert; the root resumes.
func TestHaltAndResume(t *testing.T) {
	r := setup(t, true)
	tip := r.tip()
	thief := transaction.NewTransaction()
	u := script.Script{script.Op0}
	thief.AddInput(&transaction.TransactionInput{SourceTXID: &tip, SourceTxOutIndex: borgrec.VoutToken, SequenceNumber: 0xffffffff, UnlockingScript: &u})
	thief.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: &u})
	if err := r.x.Broadcast(context.Background(), thief); err != nil {
		t.Fatal(err)
	}
	r.x.blocks(1)
	has(t, r.show(), "status   halted", "ALERT    halted")
	r.want(exitRefused, "halted", "org", "add", key(4), "-group", "vault")
	r.must("org", "resume", "-base", tip.String())
	has(t, r.show(), "status   live")
	r.must("org", "add", key(4), "-group", "vault")
	hasNot(t, r.show(), "ALERT")
}

// TestRecoverToSelf: D7, an exposed recovery key is replaced by a
// recovery token that keeps the root.
func TestRecoverToSelf(t *testing.T) {
	r := setup(t, true)
	r.want(exitRefused, "not the recovery key", "org", "recover", "-recovery-wallet", "w:6")
	r.want(0, "the root goes back to this wallet's key", "org", "recover", "-recovery-wallet", "w:2", "-new-recovery", key(6))
	r.x.blocks(borgrec.RecoveryConfirmations)
	o := r.show()
	has(t, o, "recovery "+key(6), "root     "+key(1))
	hasNot(t, o, "ALERT")
	r.must("org", "add", key(4), "-group", "vault")
}

// TestRecoverToNewRoot: D6, the recovery key names a new root; the home
// moves to its wallet, and every group is rotated by it.
func TestRecoverToNewRoot(t *testing.T) {
	r := setup(t, true)
	r.must("org", "recover", "-recovery-wallet", "w:2", "-to-wallet", "w:7")
	r.want(exitIncomplete, "unverified", "org", "show")
	r.x.blocks(borgrec.RecoveryConfirmations)
	has(t, r.show(), "root     "+key(7), "ALERT    rotation due")
	r.must("group", "rotate", "-all")
	hasNot(t, r.show(), "ALERT")
}

// TestHandoverRotate: D8, the root moves to another wallet's key; the old
// root's epochs are reported until every group is rotated.
func TestHandoverRotate(t *testing.T) {
	r := setup(t, true)
	r.want(exitRefused, "root already", "org", "handover", "-to-wallet", "w:1")
	r.must("org", "handover", "-to-wallet", "w:8")
	has(t, r.show(), "root     "+key(8), "ALERT    rotation due")
	r.must("group", "rotate", "-all")
	o := r.show()
	hasNot(t, o, "ALERT")
	has(t, o, "vault epoch 1")
}

// TestGroupReplace: D10, a group's tip record is replaced; the epoch rises
// above the removed one, two records when the removed one rotated.
func TestGroupReplace(t *testing.T) {
	r := setup(t, false)
	r.want(exitRefused, "one record", "group", "replace", "vault")
	r.must("org", "add", key(4), "-group", "vault")
	r.must("group", "replace", "vault", "-member", key(3))
	o := r.must("group", "list")
	has(t, o, "vault epoch 2", key(3))
	hasNot(t, o, key(4))
	_ = hex.EncodeToString
}

// TestStolenRootRecovered: D6, a thief with the root's wallet hands the
// root to itself; the recovery key, inside the window, spends the
// recovery anchor of the root token before the thief's and names a new
// root, which wins once it is deep enough.
func TestStolenRootRecovered(t *testing.T) {
	r := setup(t, true)
	before := r.tip()
	r.must("org", "handover", "-to-wallet", "w:9") // the thief
	has(t, r.show(), "root     "+key(9))
	r.must("-wallet", "w:7", "org", "recover", "-recovery-wallet", "w:2", "-from", before.String(), "-to-wallet", "w:7")
	r.x.blocks(borgrec.RecoveryConfirmations)
	o := r.show()
	has(t, o, "root     "+key(7))
	r.want(exitRefused, "not a root token on the spine", "org", "recover", "-recovery-wallet", "w:2", "-from", chainhash.Hash{1}.String())
	r.must("group", "rotate", "-all")
	hasNot(t, r.show(), "ALERT")
}

// TestRecoveryOutsideWindow: D6, a recovery mined more than the window
// above the thief's root token loses: the thief's root stands, and the
// home's wallet sees a foreign root token.
func TestRecoveryOutsideWindow(t *testing.T) {
	r := setup(t, true)
	before := r.tip()
	r.must("org", "handover", "-to-wallet", "w:9")
	r.x.blocks(borgrec.RecoveryWindow + 1)
	r.must("-wallet", "w:7", "org", "recover", "-recovery-wallet", "w:2", "-from", before.String(), "-to-wallet", "w:7")
	r.x.blocks(borgrec.RecoveryConfirmations)
	has(t, r.show(), "root     "+key(9), "ALERT    foreign root token")
}

// TestBindings: D9, a role defined, bound to a group of the organization
// and, kind 2, to another organization in another hall; then unbound.
func TestBindings(t *testing.T) {
	r := setup(t, false)
	const other = "beta_zxcvbnmasd"
	out := r.must("-hall", other, "org", "create", "beta")
	var originB string
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "origin" {
			originB = f[1]
		}
	}
	r.must("role", "define", "reader", "-permission", "bsecret/release/*")
	r.must("bind", "reader", "-to", "vault", "-expiry", "720h")
	r.must("bind", "reader", "-to-org", other+":"+originB)
	r.want(exitUsage, "HALL:ORIGIN", "bind", "reader", "-to-org", "nope")
	o := r.must("policy", "list")
	has(t, o, "kind 0 role reader", "kind 1 role reader", "kind 2 role reader to "+other+":"+originB)
	var kind2 string
	for _, l := range strings.Split(o, "\n") {
		if strings.Contains(l, "kind 2") {
			kind2 = strings.Fields(l)[0]
		}
	}
	r.must("unbind", kind2)
	hasNot(t, r.must("policy", "list"), "kind 2")
}

// TestResumeDropsSignerEverywhere: the device that halted the chain is
// dropped by the resume, and with it from every group (a new epoch, no
// wrap to it) and the roll.
func TestResumeDropsSignerEverywhere(t *testing.T) {
	ctx := context.Background()
	r := setup(t, true)
	r.must("device", "pair", "-device-wallet", "w:5", "-group", "vault")
	tip := r.tip()
	thief := transaction.NewTransaction()
	u := script.Script{script.Op0}
	thief.AddInput(&transaction.TransactionInput{SourceTXID: &tip, SourceTxOutIndex: borgrec.VoutToken, SequenceNumber: 0xffffffff, UnlockingScript: &u})
	thief.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: &u})
	if err := r.x.Broadcast(ctx, thief); err != nil {
		t.Fatal(err)
	}
	r.x.blocks(1)
	r.must("org", "resume", "-base", tip.String(), "-drop-signer", key(5))
	r.x.blocks(1)
	o := r.show()
	has(t, o, "status   live", "roll     1 grants")
	hasNot(t, o, "signer   "+key(5))
	hasNot(t, r.must("group", "list"), key(5))

	var origin string
	for _, l := range strings.Split(o, "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "origin" {
			origin = f[1]
		}
	}
	raw, err := hex.DecodeString(origin)
	if err != nil || len(raw) != borgrec.OriginLen {
		t.Fatalf("origin %q in:\n%s", origin, o)
	}
	org, err := r.x.w.Reader().Read(ctx, testHall, [borgrec.OriginLen]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := org.GroupIDs()
	if err != nil || len(ids) != 1 {
		t.Fatalf("groups %v %v", ids, err)
	}
	st, err := org.Group(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if st.Tip.Epoch < 2 {
		t.Fatalf("epoch %d: the drop began no epoch", st.Tip.Epoch)
	}
	ws, err := org.Wraps(ctx, ids[0], st.Tip.Epoch)
	if err != nil || len(ws) == 0 {
		t.Fatalf("wraps %v %v", ws, err)
	}
	five, _ := hex.DecodeString(key(5))
	for _, w := range ws {
		for _, k := range w.Record.Recipients() {
			if bytes.Equal(k, five) {
				t.Fatal("the dropped signer has a wrap of the new epoch")
			}
		}
	}
}
