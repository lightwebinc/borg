package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// deviceHome is a device's own home on the rig's world, with its wallet.
type deviceHome struct {
	r      *rig
	home   string
	wallet string
}

func (r *rig) device(wallet string) *deviceHome {
	d := &deviceHome{r: r, home: filepath.Join(r.t.TempDir(), "device"), wallet: wallet}
	d.want(0, "", "-hall", testHall, "init")
	return d
}

func (d *deviceHome) want(code int, sub string, args ...string) string {
	d.r.t.Helper()
	var o, e strings.Builder
	c := run(context.Background(), append([]string{"-home", d.home, "-wallet", d.wallet}, args...), nil, &o, &e, func(string) string { return "" })
	if c != code || !strings.Contains(o.String()+e.String(), sub) {
		d.r.t.Fatalf("device borg %v: exit %d, want %d with %q\n%s%s", args, c, code, sub, o.String(), e.String())
	}
	return o.String()
}

func (r *rig) origin() string {
	r.t.Helper()
	for _, l := range strings.Split(r.show(), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "origin" {
			return f[1]
		}
	}
	r.t.Fatal("no origin")
	return ""
}

// TestDeviceHaltThenResume: D5 end to end. A paired device halts the chain
// from its own home and wallet; the root's commands refuse with the alert;
// the root resumes, dropping the device, which then can neither halt nor
// step again.
func TestDeviceHaltThenResume(t *testing.T) {
	r := setup(t, true)
	r.must("device", "pair", "-device-wallet", "w:5", "-group", "vault")
	d := r.device("w:5")
	d.want(0, "as signer 1", "org", "use", r.origin())
	d.want(exitRefused, "-confirm HALT", "org", "halt")
	tip := r.tip()
	d.want(0, "halt ", "org", "halt", "-confirm", "HALT")
	r.x.blocks(1)
	has(t, r.show(), "status   halted", "ALERT    halted")
	d.want(0, "status   halted", "org", "show")
	r.want(exitRefused, "halted", "org", "add", key(4), "-group", "vault")
	d.want(exitRefused, "halted already", "org", "halt", "-confirm", "HALT")

	r.must("org", "resume", "-base", tip.String(), "-drop-signer", key(5))
	r.x.blocks(1)
	o := r.show()
	has(t, o, "status   live")
	hasNot(t, o, "signer   "+key(5), "ALERT")
	hasNot(t, r.must("group", "list"), key(5))
	d.want(exitRefused, "not a signer", "org", "halt", "-confirm", "HALT")
	d.want(exitRefused, "not a signer", "org", "step", "-drop-signer", key(5))
	r.must("org", "add", key(4), "-group", "vault")
}

// TestDeviceStepDropsSigner: a device drops another device (a stolen one)
// in a signer's step from its own home; the reader takes the step.
func TestDeviceStepDropsSigner(t *testing.T) {
	r := setup(t, true)
	r.must("device", "pair", "-device-wallet", "w:5")
	r.must("device", "pair", "-device-wallet", "w:6")
	has(t, r.show(), "signer   "+key(5), "signer   "+key(6))
	d := r.device("w:5")
	d.want(0, "as signer", "org", "use", r.origin())
	d.want(exitRefused, "not a signer", "org", "step", "-drop-signer", key(7))
	d.want(0, "dropped  "+key(6), "org", "step", "-drop-signer", key(6))
	r.x.blocks(1)
	o := r.show()
	has(t, o, "status   live", "signer   "+key(5))
	hasNot(t, o, "signer   "+key(6))
	// the root goes on after the signer's step
	r.must("org", "add", key(4), "-group", "vault")
}

// TestNoSignerNoHalt: a home whose wallet is not a signer cannot halt.
func TestNoSignerNoHalt(t *testing.T) {
	r := setup(t, true)
	d := r.device("w:8")
	d.want(0, "not a signer yet", "org", "use", r.origin())
	d.want(exitRefused, "not a signer", "org", "halt", "-confirm", "HALT")
}

// TestOrgUseKeepsOnlyARead: an origin that does not read is not stored, so
// the right one is taken next; one stored that never read is replaced; one
// that reads is not.
func TestOrgUseKeepsOnlyARead(t *testing.T) {
	r := setup(t, true)
	d := r.device("w:5")
	bad := strings.Repeat("ab", 36)
	d.want(exitIncomplete, "", "org", "use", bad)
	d.want(0, "not a signer yet", "org", "use", r.origin())
	d.want(exitRefused, "already uses", "org", "use", bad)

	// a home whose stored origin never read (as an older borg kept it)
	d2 := r.device("w:6")
	s, err := readSettings(d2.home)
	if err != nil {
		t.Fatal(err)
	}
	s.Orgs = map[string]string{testHall: bad}
	if err := writeSettings(d2.home, s); err != nil {
		t.Fatal(err)
	}
	d2.want(0, "not a signer yet", "org", "use", r.origin())
}
