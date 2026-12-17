package main

import (
	"strings"
	"testing"
	"time"

	borgrec "github.com/lightwebinc/borg/internal/borgrec1"
)

// A home whose member key was removed from a group, and whose identity key
// is still a member of it, opens as the member it is. The removed key
// itself opens nothing of the new epoch.
func TestOpenActsAsTheKeyThatIsAMemberNow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	orgKey := h.identity("org", true)
	aliceID := h.identity("alice", false)
	bobID := h.identity("bob", false)
	carol := h.identity("carol", false)
	alice := h.keyFor("alice", orgKey)
	bob := h.keyFor("bob", orgKey)
	h.newHall("org")
	// Alice holds two grants, one a key; bob only his member key.
	h.must("org", "org", "create", "Example Organization", "-member", alice, "-member", aliceID, "-member", bob, "-member", carol)
	r := h.must("org", "group", "create", "engineering", "-member", alice, "-member", aliceID, "-member", bob, "-member", carol)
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

	// Alice's member key leaves; her identity key stays.
	h.must("org", "org", "remove", alice, "-group", group)
	r = h.must("alice", "open", group)
	if !strings.Contains(r.stdout, "epoch   1 OPENED") {
		t.Fatalf("alice is a member under her identity key and did not open the new epoch:\n%s\n%s", r.stdout, r.stderr)
	}

	// Bob has one key. Removed, he opens nothing of the epoch that began
	// without him: the open itself is refused, and no key of it is his.
	h.must("org", "org", "remove", bob, "-group", group)
	r = h.run("bob", "", "open", group)
	h.want(r, exitRefused, "removed at seq 2")
	if !strings.Contains(r.stdout, "epoch   2 CANNOT OPEN") || strings.Contains(r.stdout, "epoch   2 OPENED") || strings.Contains(r.stdout, "epoch   2 held") {
		t.Fatalf("bob after his removal:\n%s\n%s", r.stdout, r.stderr)
	}
	// A revoked member key gains nothing from an identity key that was
	// never granted: bob's identity is no member.
	if r := h.run("bob", "", "member", bobID); r.code == exitOK {
		t.Fatalf("bob's identity key is a member:\n%s", r.stdout)
	}
	if r := h.must("carol", "open", group); !strings.Contains(r.stdout, "epoch   2 OPENED") {
		t.Fatalf("carol after the removals:\n%s\n%s", r.stdout, r.stderr)
	}
}

// In an opaque organization no service sees a grant's role or its expiry.
// The command says so when either is given, lists each expired grant that
// is still in the roll, and takes them out with -apply. A key granted
// again before then stays a member through its newer grant.
func TestAnOpaqueGrantsRoleAndExpiryAreSaid(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.env["BORG_ORG"] = h.identity("org", true)
	h.newHall("org")
	h.must("org", "org", "create", "Example Organization")
	if r := h.must("org", "org", "show"); !strings.Contains(r.stdout, "opaque  true") {
		t.Fatalf("an organization made with no -public is not opaque:\n%s", r.stdout)
	}
	dave := h.identity("dave", false)
	erin := h.identity("erin", false)
	frank := h.identity("frank", false)
	r := h.must("org", "grant", "issue", erin, "-role", "engineer")
	if !strings.Contains(r.stderr, "-role engineer authorizes nothing") || strings.Contains(r.stderr, "cannot see a grant's expiry") {
		t.Fatalf("a role in an opaque organization:\n%s", r.stderr)
	}
	r = h.must("org", "grant", "issue", dave, "-expiry", "20s")
	if !strings.Contains(r.stderr, "cannot see a grant's expiry") || strings.Contains(r.stderr, "authorizes nothing") {
		t.Fatalf("an expiry in an opaque organization:\n%s", r.stderr)
	}
	h.must("org", "grant", "issue", frank, "-expiry", "20s")
	// Neither is in a group, so no removal is owed; the revocations are.
	for deadline := time.Now().Add(90 * time.Second); ; {
		if r = h.run("org", "", "org", "due"); strings.Contains(r.stderr, "2 revocation(s) due") || time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	h.want(r, exitIncomplete, "2 revocation(s) due")
	if strings.Count(r.stdout, "revoke  grant ") != 2 || !strings.Contains(r.stdout, " of "+dave+" expired ") ||
		!strings.Contains(r.stdout, " of "+frank+" expired ") || strings.Contains(r.stdout, erin) {
		t.Fatalf("org due after the expiry:\n%s\n%s", r.stdout, r.stderr)
	}
	// Until then a reader of the roll takes the key for a member.
	if r := h.run("dave", "", "member", dave); r.code != exitOK {
		t.Fatalf("an expired opaque grant still in the roll reads as current to a reader:\n%s\n%s", r.stdout, r.stderr)
	}
	// Dave is granted again before his expired grant leaves the roll.
	h.must("org", "grant", "issue", dave)
	r = h.must("org", "org", "due", "-apply")
	if !strings.Contains(r.stdout, "revokes 2 grant(s) in the roll") {
		t.Fatalf("org due -apply:\n%s\n%s", r.stdout, r.stderr)
	}
	if r := h.run("dave", "", "member", dave); r.code != exitOK {
		t.Fatalf("dave, granted again, is no member after his expired grant left the roll:\n%s\n%s", r.stdout, r.stderr)
	}
	if r := h.run("frank", "", "member", frank); r.code == exitOK {
		t.Fatalf("frank is a member after his grant left the roll:\n%s", r.stdout)
	}
	if r := h.must("org", "org", "due"); strings.Contains(r.stdout, "revoke  ") {
		t.Fatalf("org due after -apply:\n%s", r.stdout)
	}
}

// A revocation larger than one token carries is several transitions, each
// within the limit and in order.
func TestChunksStayWithinTheLimit(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, 1, borgrec.MaxDelta, borgrec.MaxDelta + 1, 3*borgrec.MaxDelta + 5} {
		s := make([]int, n)
		for i := range s {
			s[i] = i
		}
		next := 0
		for _, part := range chunks(s, borgrec.MaxDelta) {
			if len(part) == 0 || len(part) > borgrec.MaxDelta {
				t.Fatalf("%d items: a run of %d", n, len(part))
			}
			for _, v := range part {
				if v != next {
					t.Fatalf("%d items: %d where %d belongs", n, v, next)
				}
				next++
			}
		}
		if next != n {
			t.Fatalf("%d items: %d came back", n, next)
		}
	}
}

// A public organization owes no such revocation: every reader checks the
// expiry itself.
func TestLapsedIsAnOpaqueOrganizationsAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.identity("org", true)
	h.newHall("org")
	dave := h.identity("dave", false)
	r := h.must("org", "org", "create", "Example", "-public", "-member", dave, "-role", "engineer", "-expiry", "20s")
	if strings.Contains(r.stderr, "the organization is opaque") {
		t.Fatalf("a public organization was told it is opaque:\n%s", r.stderr)
	}
	time.Sleep(21 * time.Second)
	if r := h.must("org", "org", "due"); strings.Contains(r.stdout, "revoke  ") {
		t.Fatalf("a public organization owes a revocation:\n%s", r.stdout)
	}
}
