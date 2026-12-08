package main

import (
	"regexp"
	"strings"
	"testing"
)

var memberKeyLine = regexp.MustCompile(`(?m)^member key  ([0-9a-f]{66})$`)

// keyFor is the key the home name joins the organization org under.
func (h *harness) keyFor(name, org string) string {
	h.t.Helper()
	h.env["BORG_ORG"] = org
	r := h.must(name, "key")
	m := memberKeyLine.FindStringSubmatch(r.stdout)
	if m == nil {
		h.t.Fatalf("key printed no member key:\n%s", r.stdout)
	}
	return m[1]
}

// A member joins under a key made for the organization: the organization
// and its hosts never see the member's identity key, a second organization
// sees another key, and the member opens what the organization wrapped to
// the key it was given. A member granted under its identity key, as every
// member was before, still opens.
func TestAMemberJoinsUnderAKeyOfTheOrganizationsOwn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	orgKey := h.identity("org", true)
	otherOrg := h.identity("other", false)
	aliceID := h.identity("alice", false)
	bobID := h.identity("bob", false)

	alice := h.keyFor("alice", orgKey)
	if alice == aliceID || alice == orgKey {
		t.Fatal("the member key is an identity key")
	}
	if again := h.keyFor("alice", orgKey); again != alice {
		t.Fatal("the home does not make the member key again")
	}
	if elsewhere := h.keyFor("alice", otherOrg); elsewhere == alice || elsewhere == aliceID {
		t.Fatal("two organizations see one key")
	}
	// Without an organization the command prints the identity, and an
	// organization does not join itself.
	delete(h.env, "BORG_ORG")
	if r := h.must("alice", "key"); !strings.Contains(r.stdout, "identity    "+aliceID) {
		t.Fatalf("key with no organization:\n%s", r.stdout)
	}
	h.env["BORG_ORG"] = orgKey
	h.want(h.run("org", "", "key"), exitUsage, "does not join itself")

	h.newHall("org")
	// Alice under her key for the organization, bob under his identity.
	r := h.must("org", "org", "create", "Example Organization", "-member", alice, "-member", bobID)
	if !strings.Contains(r.stdout, "seq     0 ") {
		t.Fatalf("org create:\n%s\n%s", r.stdout, r.stderr)
	}
	if r := h.must("org", "org", "show"); !strings.Contains(r.stdout, "opaque  true") {
		t.Fatalf("an organization is opaque unless it says otherwise:\n%s", r.stdout)
	}
	r = h.must("org", "group", "create", "engineering", "-member", alice, "-member", bobID)
	m := groupLine.FindStringSubmatch(r.stdout)
	if m == nil {
		t.Fatalf("group create:\n%s\n%s", r.stdout, r.stderr)
	}
	group := m[1]

	for _, name := range []string{"alice", "bob"} {
		if r := h.must(name, "open", group); !strings.Contains(r.stdout, "epoch   0 OPENED") {
			t.Fatalf("%s open:\n%s\n%s", name, r.stdout, r.stderr)
		}
	}
	// The roll names the member key and not the identity.
	r = h.must("alice", "roll")
	if !strings.Contains(r.stdout, alice) || strings.Contains(r.stdout, aliceID) {
		t.Fatalf("the roll names alice's identity:\n%s", r.stdout)
	}
	// Alice is a current member under that key, and reads her own fields
	// through the keyring, which an opaque organization shows nobody else.
	r = h.must("alice", "member", alice)
	if !strings.Contains(r.stdout, "opened through the keyring") {
		t.Fatalf("alice's own grant:\n%s\n%s", r.stdout, r.stderr)
	}
	if r := h.run("alice", "", "member", aliceID); r.code == exitOK {
		t.Fatalf("alice's identity key is a member:\n%s", r.stdout)
	}
	if r := h.must("bob", "member", bobID); !strings.Contains(r.stdout, "opened through the keyring") {
		t.Fatalf("bob's own grant:\n%s\n%s", r.stdout, r.stderr)
	}
	// Another member does not open alice's fields.
	if r := h.must("bob", "member", alice); strings.Contains(r.stdout, "opened through the keyring") {
		t.Fatalf("bob opened alice's fields:\n%s", r.stdout)
	}

	// Removal reaches the member key as it reaches any key.
	h.must("org", "org", "remove", alice, "-group", group)
	h.want(h.run("alice", "", "open", group), exitRefused, "removed at seq 1")
	if r := h.must("bob", "open", group); !strings.Contains(r.stdout, "epoch   1 OPENED") {
		t.Fatalf("bob after the removal:\n%s\n%s", r.stdout, r.stderr)
	}
}

func TestAnOrganizationIsPublicOnlyWhenItSaysSo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.identity("org", true)
	h.newHall("org")
	h.want(h.run("org", "", "org", "create", "Example", "-opaque", "-public"), exitUsage, "opposites")
	h.must("org", "org", "create", "Example", "-public")
	if r := h.must("org", "org", "show"); !strings.Contains(r.stdout, "opaque  false") {
		t.Fatalf("org show:\n%s", r.stdout)
	}
}
