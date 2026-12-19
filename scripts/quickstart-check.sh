#!/usr/bin/env bash
# QUICKSTART.md, run as written, in a throwaway compose project of
# deploy/quickstart/compose.yaml: the local chain, two hosts on the
# overlay-engine image, and one wallet per person (org, alice, bob). The
# organization's wallet is paid by `devchain fund`; each person makes a
# home; the organization is created, a group with alice, bob added (a new
# epoch), bob removed from the group and the roll (a new epoch without
# him), and the home lost and found again from the wallet alone.
#
#   scripts/quickstart-check.sh
#
# Needs Docker with Compose. It builds the member image and the chain from
# this checkout and pulls the host image. Everything it creates (containers,
# network, volumes, the images it built) is removed at the end, pass or fail.
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
project=borg-quickstart-check-$$
compose_file=$here/deploy/quickstart/compose.yaml

dc() { docker compose -p "$project" -f "$compose_file" "$@"; }
as() { local who=$1; shift; dc exec -T "$who" "$@"; }
cleanup() { dc down -v --rmi local --remove-orphans >/dev/null 2>&1 || true; }
step() { printf '\n== %s\n' "$*"; }
fail() {
	echo "quickstart-check: $*" >&2
	dc logs --no-color --tail 40 >&2 || true
	exit 1
}
work=$(mktemp -d)
trap 'cleanup; rm -rf "$work"' EXIT
cd "$work"

# The flags each home keeps (QUICKSTART.md, step 3).
FLAGS=(-hall example_qzxkvbmwtr -wallet http://127.0.0.1:3301
	-hosts http://host-a:8280,http://host-b:8280
	-chain asset:http://chain:8080 -header-url http://chain:8080
	-settle rpc:http://chain:8080/rpc -devchain)

step "1. start everything"
dc up -d --build --wait --quiet-pull || fail "the project did not come up healthy"

step "2. pay the organization's wallet"
as org devchain fund -chain http://chain:8080 -wallet http://127.0.0.1:3301 -sats 1000000 | tee fund.txt
grep -q '^paid 1000000 sat to the wallet of [0-9a-f]\{66\} .*the wallet took it$' fund.txt || fail "fund"

step "3. a home for each person"
for m in org alice bob; do as $m borg "${FLAGS[@]}" init | tee init-$m.txt; done
root() { sed -n 's/^root *\([0-9a-f]\{66\}\) .*/\1/p' "init-$1.txt"; }
ORG=$(root org) ALICE=$(root alice) BOB=$(root bob)
[ -n "$ORG" ] && [ -n "$ALICE" ] && [ -n "$BOB" ] || fail "init printed no root key"
[ "$ORG" != "$ALICE" ] && [ "$ALICE" != "$BOB" ] || fail "two people share a wallet"

step "4. the organization"
as org borg org create 'Example Organization' | tee create.txt
grep -q '^origin *[0-9a-f]\{72\}$' create.txt && grep -q '^token .*(seq 0)$' create.txt || fail "org create"
as org borg org show | tee show.txt
grep -q "^root *$ORG$" show.txt && grep -q '^status *live$' show.txt && grep -q '^name *Example Organization$' show.txt ||
	fail "org show does not read the organization back"

step "5. a group with alice, then bob added"
as org borg group create engineering -member "$ALICE" | tee group.txt
grep -q "^grant *$ALICE$" group.txt && grep -q 'engineering epoch 0, 1 members$' group.txt || fail "group create"
as org borg org add "$BOB" -group engineering | tee add.txt
grep -q "^grant *$BOB$" add.txt && grep -q 'engineering epoch 1, 2 members$' add.txt || fail "org add"
as org borg group list | tee list1.txt
grep -q ' engineering epoch 1$' list1.txt && grep -q "^  $ALICE$" list1.txt && grep -q "^  $BOB$" list1.txt || fail "group list"

step "6. bob removed: a new epoch without him"
as org borg org remove "$BOB" | tee remove.txt
grep -q "^revoke *$BOB$" remove.txt && grep -q 'engineering epoch 2, 1 members$' remove.txt || fail "org remove"
as org borg group list | tee list2.txt
grep -q ' engineering epoch 2$' list2.txt && grep -q "^  $ALICE$" list2.txt || fail "alice left the group"
grep -q "$BOB" list2.txt && fail "bob is still in the group"
as org borg org show | tee show2.txt
grep -q '^roll *1 grants$' show2.txt || fail "the roll still holds bob"

step "7. the home lost, the organization found from the wallet"
as org mv /home/nonroot/.borg /home/nonroot/lost-home
as org borg "${FLAGS[@]}" init >/dev/null
as org borg org show 2>&1 | tee found.txt
grep -q 'found the organization .* through the hosts' found.txt && grep -q '^tip .*(seq 3)$' found.txt || fail "the organization was not found again"
as org borg group list | tee list3.txt
cmp -s list2.txt list3.txt || fail "the found organization's groups differ"

echo
echo "quickstart-check: ok"
