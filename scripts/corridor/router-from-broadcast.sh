#!/usr/bin/env bash
# Recovers the ICS26Router address from a `forge script` broadcast file, so the
# last value in the deployment does not have to move by hand.
#
# WHY IT PROBES INSTEAD OF PARSING BY NAME
#
# The obvious approach -- pick the entry whose contractName is "ICS26Router" --
# gets the WRONG address. That entry is the implementation; the router the
# corridor uses is the ERC1967Proxy in front of it. And DeployCorridorHub
# deploys THREE proxies (router, transfer app, GMP), all recorded under the same
# contractName, so nothing in the file distinguishes them.
#
# Position would distinguish them, but only until someone reorders the script.
# So each candidate is asked a question only the router can answer:
#
#   getIBCApp("transfer") -> non-zero   AND   getClient(<besu client>) -> non-zero
#
# That is positive identification against the chain, not inference from a file,
# and it is the same discipline the runbook already applies to reading contract
# state back rather than trusting the deploy log.
#
# Usage:
#   scripts/corridor/router-from-broadcast.sh [-q]
#     -q  print only the address (for command substitution)
#
# Honours BESU_RPC, BESU_CHAIN, BESU_CLIENT and EUREKA_DIR from corridor-env.sh.
set -uo pipefail

QUIET=0
[ "${1:-}" = "-q" ] && QUIET=1
say() { [ "$QUIET" = 1 ] || echo "$@" >&2; }
die() { echo "router-from-broadcast: $*" >&2; exit 1; }

BESU_RPC="${BESU_RPC:-http://127.0.0.1:8845}"
BESU_CLIENT="${BESU_CLIENT:-client-0}"
SCRIPT_NAME="${SCRIPT_NAME:-DeployCorridorHub.s.sol}"

command -v cast >/dev/null 2>&1 || die "cast (foundry) is required"
command -v jq   >/dev/null 2>&1 || die "jq is required"

# Chain id from the node rather than from configuration: the broadcast files are
# filed under the chain they were sent to, so asking the node is what guarantees
# we read the directory that matches the RPC we are about to probe.
BESU_CHAIN="${BESU_CHAIN:-}"
if [ -z "$BESU_CHAIN" ]; then
  hex=$(curl -s -m 5 -X POST -H 'content-type: application/json' \
    --data '{"jsonrpc":"2.0","method":"eth_chainId","params":[],"id":1}' "$BESU_RPC" 2>/dev/null \
    | sed -nE 's/.*"result":"0x([0-9a-fA-F]+)".*/\1/p')
  [ -n "$hex" ] || die "cannot reach $BESU_RPC to determine the chain id"
  BESU_CHAIN=$((16#$hex))
fi

# ── Find the broadcast file ──────────────────────────────────────────────────
# EUREKA_DIR is the writable checkout the script was run from. Searching a few
# likely roots beats requiring it, because that directory is a build artefact
# people place wherever there was room.
#
# 🔴 ALL matching files are read, not the first one found. Taking the first is
# how this silently pointed a live corridor at a second, unrelated deployment:
# re-running the deploy from a different checkout leaves two broadcast files,
# both valid, and "first found" depends on directory order. Two deployments is
# an ambiguity to report, never one to resolve by luck.
BROADCASTS=""
if [ -n "${BROADCAST:-}" ]; then
  BROADCASTS="$BROADCAST"
else
  for root in "${EUREKA_DIR:-}" "$PWD" "$PWD/.." "$HOME"; do
    [ -n "$root" ] && [ -d "$root" ] || continue
    found=$(find "$root" -maxdepth 6 -path "*/broadcast/$SCRIPT_NAME/$BESU_CHAIN/run-latest.json" \
              -type f 2>/dev/null)
    BROADCASTS="$BROADCASTS $found"
  done
  # Same file reachable from several roots is not two deployments.
  BROADCASTS=$(printf '%s\n' $BROADCASTS | sed '/^$/d' | xargs -r -n1 readlink -f 2>/dev/null | sort -u)
fi
[ -n "$BROADCASTS" ] \
  || die "no broadcast file found for $SCRIPT_NAME on chain $BESU_CHAIN.
  Set BROADCAST=/path/to/run-latest.json, or EUREKA_DIR to the checkout you ran
  forge from. Without it, set ROUTER by hand from the deploy log."

# ── Candidates: every contract every matching run created ───────────────────
candidates=""
for b in $BROADCASTS; do
  [ -r "$b" ] || continue
  say "broadcast  $b"
  candidates="$candidates $(jq -r '[.transactions[]? | select(.transactionType=="CREATE")
                                    | .contractAddress // empty] | unique[]' "$b" 2>/dev/null)"
done
candidates=$(printf '%s\n' $candidates | sed '/^$/d' | sort -u)
[ -n "$candidates" ] || die "no CREATE transactions in: $BROADCASTS"

# ── Identify by behaviour ────────────────────────────────────────────────────
zero=0x0000000000000000000000000000000000000000
matches=""
for addr in $candidates; do
  app=$(cast call "$addr" "getIBCApp(string)(address)" transfer --rpc-url "$BESU_RPC" 2>/dev/null | tr -d '[:space:]')
  [ -n "$app" ] && [ "$app" != "$zero" ] || continue
  cli=$(cast call "$addr" "getClient(string)(address)" "$BESU_CLIENT" --rpc-url "$BESU_RPC" 2>/dev/null | tr -d '[:space:]')
  [ -n "$cli" ] && [ "$cli" != "$zero" ] || continue
  say "  candidate $addr -> transfer $app, client $BESU_CLIENT $cli"
  matches="$matches $addr"
done

set -- $matches
case $# in
  0) die "no address in the broadcast answers as an ICS26Router with an app at
  port 'transfer' and a client '$BESU_CLIENT' on $BESU_RPC.
  Either the deploy did not complete, or the chain was re-genesised since --
  Besu regenerates genesis on every startBesu.sh, taking the contracts with it." ;;
  1) ;;
  *) die "$# addresses answer as ICS26Routers on chain $BESU_CHAIN:$matches
  More than one corridor is deployed. Set ROUTER explicitly to the one you mean
  -- guessing here would point the proof api and relayer at the wrong contract
  set, and they would fail in ways that look like a broken corridor rather than
  a misconfigured one." ;;
esac

[ "$QUIET" = 1 ] && echo "$1" || echo "ROUTER=$1"
