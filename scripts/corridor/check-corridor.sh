#!/usr/bin/env bash
# Corridor reconciliation: escrow == voucher supply, and nothing left committed.
#
# One number catches stuck packets, double-mints and relayer bugs at once, and it
# was the ground truth through every devnet run. But escrow alone LIES: escrow is
# released by the return packet's recv, while the original packet's commitment
# stays open until its ack is relayed. A monitor watching only escrow reports a
# corridor settled with money moved and commitments outstanding -- so both halves
# are checked here and either one failing is a non-zero exit.
#
# Vouchers are DISCOVERED from the chain, never configured: a configured list can
# only ever disagree with the chain it claims to describe.
#
# Usage:
#   TRANSFER=0x… ROUTER=0x… scripts/corridor/check-corridor.sh [-p]
#     -p   emit Prometheus textfile metrics on stdout instead of a report
set -uo pipefail

CBDC_RPC="${CBDC_RPC:-http://127.0.0.1:26657}"
BESU_RPC="${BESU_RPC:-http://127.0.0.1:8845}"
CBDCD="${CBDCD:-bin/cbdcd}"
TRANSFER="${TRANSFER:?ICS20Transfer address required}"
ROUTER="${ROUTER:?ICS26Router address required}"
CBDC_CLIENT="${CBDC_CLIENT:-qbftclient-0}"
BESU_CLIENT="${BESU_CLIENT:-client-0}"
FROM_BLOCK="${FROM_BLOCK:-0x0}"

PROM=false
[ "${1:-}" = "-p" ] && PROM=true

# keccak256("IBCERC20ContractCreated(address,string)")
CREATED_TOPIC=0x6031fab685dd6d86e4dbac9a69eae347145f332c95b3a0d728d3730fc5233d62
# keccak256("SendPacket(string,uint256,(uint64,string,string,uint64,(string,string,string,string,bytes)[]))")
SEND_TOPIC=0xab3a4458a269be61dfa43faa33aa7b1f5d570716f83ad078bc2ba5dab039abae

fail=0
report=()
metrics=()

rpc() { # rpc <method> <params-json>
  curl -s -m 15 -X POST -H 'Content-Type: application/json' \
    --data "{\"jsonrpc\":\"2.0\",\"method\":\"$1\",\"params\":$2,\"id\":1}" "$BESU_RPC"
}

# ── Vouchers minted on Besu, and the escrow that must back them ───────────────
# The trace a voucher carries is transfer/<the DESTINATION's client id>/<base>,
# so the prefix stripped here is the Besu client, not the Cosmos one. Getting
# that backwards silently produces a denom cbdc-node has never heard of, which
# then reads as "escrow 0" -- a mismatch that looks like lost money and is not.
logs=$(rpc eth_getLogs "[{\"fromBlock\":\"$FROM_BLOCK\",\"toBlock\":\"latest\",\"address\":\"$TRANSFER\",\"topics\":[\"$CREATED_TOPIC\"]}]" \
       | jq -r '.result[]? | "\(.topics[1]) \(.data)"')

# 🔴 An empty discovery must never read as a clean corridor. Log-based discovery
# goes blind whenever the node has no receipts for the range -- observed on this
# hub 2026-08-12, where all three responding peers returned zero logs for both
# corridor contracts while their state was intact. A monitor that reports "ok"
# there is worse than no monitor: it asserts reconciliation it never performed.
# DENOMS is the escape hatch when logs are unavailable but the denoms are known.
if [ -z "${logs//[[:space:]]/}" ] && [ -z "${DENOMS:-}" ]; then
  echo "FAIL discovery found no vouchers on $TRANSFER from block $FROM_BLOCK." >&2
  echo "     Either none have ever been minted, or this node retains no logs for" >&2
  echo "     the range -- check with eth_getLogs before trusting any 'ok' here." >&2
  echo "     Set DENOMS='acbdc ucafe' to reconcile a known list instead." >&2
  exit 2
fi

# Explicit list wins when it is given: it is the only mode that works on a node
# whose receipts are gone.
for base in ${DENOMS:-}; do
  token=$(cast call "$TRANSFER" "ibcERC20Contract(string)(address)" "transfer/$BESU_CLIENT/$base" \
            --rpc-url "$BESU_RPC" 2>/dev/null | awk '{print $1}')
  [ -n "$token" ] && logs="$logs
0x000000000000000000000000${token#0x} manual:$base"
done

while read -r topic1 data; do
  [ -z "${topic1:-}" ] && continue
  token="0x${topic1: -40}"
  case "$data" in
    manual:*) trace="transfer/$BESU_CLIENT/${data#manual:}" ;;
    *)        trace=$(cast abi-decode "f()(string)" "$data" 2>/dev/null | tr -d '"') ;;
  esac
  [ -z "$trace" ] && continue

  case "$trace" in
    "transfer/$BESU_CLIENT/"*) base="${trace#transfer/$BESU_CLIENT/}" ;;
    # A trace that is not prefixed by this corridor's client belongs to another
    # corridor (or another hop). Escrow for it lives elsewhere; comparing it
    # against this chain's escrow would invent a mismatch.
    *) continue ;;
  esac

  supply=$(cast call "$token" "totalSupply()(uint256)" --rpc-url "$BESU_RPC" 2>/dev/null | awk '{print $1}')
  escrow=$("$CBDCD" query ibc-transfer total-escrow "$base" --node "$CBDC_RPC" -o json 2>/dev/null \
           | jq -r '.amount.amount // empty')
  supply="${supply:-unreadable}"
  escrow="${escrow:-unreadable}"

  if [ "$supply" = "$escrow" ]; then
    report+=("  ok   $base  escrow=$escrow == supply=$supply")
    metrics+=("corridor_escrow_matches_supply{denom=\"$base\",client=\"$BESU_CLIENT\"} 1")
  else
    report+=("  FAIL $base  escrow=$escrow != supply=$supply  ($token)")
    metrics+=("corridor_escrow_matches_supply{denom=\"$base\",client=\"$BESU_CLIENT\"} 0")
    fail=1
  fi
  # Emitted even when equal: the pair is what a human reconciles against, and a
  # gauge that only appears on failure cannot be alerted on for staleness.
  [ "$escrow" = "unreadable" ] || metrics+=("corridor_escrow{denom=\"$base\"} $escrow")
  [ "$supply" = "unreadable" ] || metrics+=("corridor_voucher_supply{denom=\"$base\"} $supply")
done <<< "$logs"

# ── Open commitments, both directions ────────────────────────────────────────
cosmos_open=$("$CBDCD" query ibc channelv2 packet-commitments "$CBDC_CLIENT" \
                --node "$CBDC_RPC" -o json 2>/dev/null | jq -r '.commitments | length // 0')
cosmos_open="${cosmos_open:-0}"

# Besu has no enumerable commitment list, so replay SendPacket and ask the store
# which of those sequences still holds a commitment. Path is
# clientId || 0x01 || be64(sequence), the same ICS-24 layout the attestor hashes.
client_hex=$(printf '%s' "$BESU_CLIENT" | od -An -tx1 | tr -d ' \n')
besu_open=0
seqs=$(rpc eth_getLogs "[{\"fromBlock\":\"$FROM_BLOCK\",\"toBlock\":\"latest\",\"address\":\"$ROUTER\",\"topics\":[\"$SEND_TOPIC\",null]}]" \
       | jq -r '.result[]? | .topics[2]')
while read -r seqhex; do
  [ -z "${seqhex:-}" ] && continue
  seq=$((seqhex))
  path="0x${client_hex}01$(printf '%016x' "$seq")"
  c=$(cast call "$ROUTER" "getCommitment(bytes32)(bytes32)" "$(cast keccak "$path")" \
        --rpc-url "$BESU_RPC" 2>/dev/null)
  case "$c" in
    0x0000000000000000000000000000000000000000000000000000000000000000|"") ;;
    *) besu_open=$((besu_open + 1)) ;;
  esac
done <<< "$seqs"

metrics+=("corridor_open_commitments{chain=\"cosmos\",client=\"$CBDC_CLIENT\"} $cosmos_open")
metrics+=("corridor_open_commitments{chain=\"besu\",client=\"$BESU_CLIENT\"} $besu_open")
if [ "$cosmos_open" -gt 0 ] || [ "$besu_open" -gt 0 ]; then
  report+=("  OPEN commitments: cosmos=$cosmos_open besu=$besu_open (in flight, or an ack never relayed)")
  fail=1
fi

if $PROM; then
  printf '%s\n' "${metrics[@]}"
else
  echo "corridor reconciliation  $CBDC_CLIENT <-> $BESU_CLIENT"
  printf '%s\n' "${report[@]}"
  [ "$fail" -eq 0 ] && echo "  ok   nothing outstanding"
fi
exit "$fail"
