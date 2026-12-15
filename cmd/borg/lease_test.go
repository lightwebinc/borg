package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lightwebinc/bcommon/homelock"
)

// A second command on a held home is refused before it reads anything.
func TestHomeInUse(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.identity("org", false)
	unlock, err := homelock.Lock(context.Background(), filepath.Join(h.dir, "org"), homelock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	h.want(h.run("org", "", "init"), exitUsage, "another borg command is using the home")
}

// A home leased to another host is refused, naming that host and
// -take-lease; -take-lease moves the lease here; a lease taken under
// -host-id is that identity's alone.
func TestHomeLease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.identity("org", false)
	home := filepath.Join(h.dir, "org")
	other := `{"v":1,"host":"other.example","since":"2026-01-01T00:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(home, homelock.LeaseFile), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	h.want(h.run("org", "", "init"), exitUsage, `leased to the host "other.example"`)
	h.want(h.run("org", "", "init"), exitUsage, "-take-lease")
	h.must("org", "-take-lease", "init")
	if l, err := homelock.ReadLease(home); err != nil || l.Host == "other.example" {
		t.Fatalf("lease after -take-lease: %+v %v", l, err)
	}
	h.must("org", "init")

	h.must("org", "-take-lease", "-host-id", "instance-a", "init")
	h.must("org", "-host-id", "instance-a", "init")
	h.want(h.run("org", "", "init"), exitUsage, "-take-lease")
	h.want(h.run("org", "", "-host-id", "instance-b", "init"), exitUsage, "-take-lease")
	h.env["BORG_HOST_ID"] = "instance-a"
	h.must("org", "init")
}

// host_id in the home's own config file is refused when it is the value
// used: the file moves with the home. BORG_HOST_ID or -host-id over it is
// used instead. In a config file outside the home it is read.
func TestHostIDInTheHomeConfigRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.identity("org", false)
	home := filepath.Join(h.dir, "org")
	if err := os.WriteFile(filepath.Join(home, "config"), []byte("host_id = instance-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := h.run("org", "", "init")
	h.want(r, exitUsage, "inside the home")
	h.want(r, exitUsage, "BORG_HOST_ID")
	h.want(r, exitUsage, "-host-id")
	// The file's value overridden is not the one used, and not refused:
	// by the flag, then by the environment.
	h.must("org", "-take-lease", "-host-id", "instance-b", "init")
	h.env["BORG_HOST_ID"] = "instance-b"
	h.must("org", "init")
	delete(h.env, "BORG_HOST_ID")
	h.want(h.run("org", "", "init"), exitUsage, "inside the home")
	if err := os.Remove(filepath.Join(home, "config")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(h.dir, "outside.conf")
	if err := os.WriteFile(outside, []byte("host_id = instance-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.must("org", "-config", outside, "-take-lease", "init")
	h.must("org", "-host-id", "instance-a", "init")
}

// init -from on a home another command holds, or on a home leased to
// another host, is refused before it writes the identity.
func TestInitFromRefusedOnAHeldOrLeasedHome(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.identity("src", false)
	from := filepath.Join(h.dir, "src", "identity.json")
	home := filepath.Join(h.dir, "dst")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	noIdentity := func() {
		t.Helper()
		if _, err := os.Stat(filepath.Join(home, "identity.json")); !os.IsNotExist(err) {
			t.Fatalf("identity.json written: %v", err)
		}
	}

	unlock, err := homelock.Lock(context.Background(), home, homelock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h.want(h.run("dst", "", "init", "-from", from), exitUsage, "another borg command is using the home")
	noIdentity()
	unlock()

	other := `{"v":1,"host":"other.example","since":"2026-01-01T00:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(home, homelock.LeaseFile), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	h.want(h.run("dst", "", "init", "-from", from), exitUsage, `leased to the host "other.example"`)
	noIdentity()

	h.must("dst", "-take-lease", "init", "-from", from)
	if _, err := os.Stat(filepath.Join(home, "identity.json")); err != nil {
		t.Fatal(err)
	}
}
