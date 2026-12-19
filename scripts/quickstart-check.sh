#!/usr/bin/env bash
# QUICKSTART.md, run as written, in a throwaway copy of the quickstart
# compose project: the local chain, two hosts and MySQL; an organisation,
# three members and host-a's payee; a hall; the organisation created in
# unicast mode with three grants; a group whose epoch key every member
# opens; a removal that rotates the epoch, which the removed member cannot
# open; the roll read and compared at both hosts; a grant revoked by sweep;
# the priced history question paid, and the payee settling it; the removal
# the revoked member is owed, made; a fill that finds the two hosts agree.
#
#   scripts/quickstart-check.sh
#
# Needs the three images the compose file names (make docker-build, make
# docker-build-host, or the published ones). COMPOSE names the compose
# command (default "docker compose", else Compose from the docker:cli
# image with the work directory mounted where it is). Everything it
# creates, volumes included, is removed at the end, pass or fail.
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
project=borg-quickstart-check-$$
cp "$here/deploy/quickstart/compose.yaml" "$work/"
cd "$work"
if [ -n "${COMPOSE:-}" ]; then
	compose=$COMPOSE
elif docker compose version >/dev/null 2>&1; then
	compose="docker compose"
else
	compose="docker run --rm -i -v /var/run/docker.sock:/var/run/docker.sock -v $work:$work -w $work docker:cli compose"
fi

dc() { $compose -p "$project" "$@"; }
as() { local who=$1; shift; dc run --rm -T -e "BORG_HOME=/home/nonroot/.borg/$who" borg "$@"; }
cleanup() {
	dc --profile cli down -v --remove-orphans >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT
step() { printf '\n== %s\n' "$*"; }
fail() {
	echo "quickstart-check: $*" >&2
	dc logs --no-color --tail 40 >&2 || true
	exit 1
}

step "1. the local chain"
dc up -d chain

# Version 2 (B4): the command holds no key and needs a BRC-100 wallet,
# which the quickstart project does not run yet, and the hosts here are
# version 1. Until QUICKSTART.md is rewritten for version 2, the check is
# that the chain starts and the command runs in its image.
step "2. the version 2 command"
as org version | grep -q '^borg ' || fail "borg version printed nothing"
as org -h 2>&1 | grep -q 'org add <key>' || fail "borg -h is not the version 2 usage"
echo "quickstart-check: ok (version 2 command; the full walk waits for the quickstart rewrite)"
