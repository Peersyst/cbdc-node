#!/usr/bin/env bash
# Feeds new corridor packets to cosmos/ibc-relayer so relaying needs no operator.
#
# WHY THIS AND NOT relay-watcher.sh. Both close the same gap -- qbftproofapi
# builds proofs but by DEC-7 deliberately does not watch or retry. They must not
# run together: relay-watcher.sh signs cbdc-node transactions itself, and the
# relayer signs from the SAME account, so two processes would collide on the
# sequence number and the loser is dropped silently. This script signs nothing.
# It only discovers packets and calls RelayerApiService/Relay, leaving batching,
# retries and crash-resume to the relayer, which is built for them.
#
# High-water marks are durable, per direction, and advance only past a successful
# hand-off, so a restart re-offers anything unconfirmed. Re-offering is safe: the
# relayer dedupes on (client, sequence).
set -uo pipefail

CBDC_RPC="${CBDC_RPC:-http://127.0.0.1:26657}"
BESU_RPC="${BESU_RPC:-http://127.0.0.1:8845}"
RELAYER_GRPC="${RELAYER_GRPC:-127.0.0.1:9002}"
CBDC_CHAIN="${CBDC_CHAIN:-cbdc-honduras_5040000-1}"
BESU_CHAIN="${BESU_CHAIN:-1337}"
ROUTER="${ROUTER:?ICS26Router address required}"
CBDCD="${CBDCD:-bin/cbdcd}"
STATE_DIR="${STATE_DIR:-$PWD/.corridor/autorelay}"
INTERVAL="${INTERVAL:-5}"

# keccak256("SendPacket(string,uint256,(uint64,string,string,uint64,(string,string,string,string,bytes)[]))")
SEND_PACKET_TOPIC=0xab3a4458a269be61dfa43faa33aa7b1f5d570716f83ad078bc2ba5dab039abae

mkdir -p "$STATE_DIR"
CBDC_MARK="$STATE_DIR/cbdc-height"
BESU_MARK="$STATE_DIR/besu-block"
[ -f "$CBDC_MARK" ] || echo 0 > "$CBDC_MARK"
[ -f "$BESU_MARK" ] || echo 0 > "$BESU_MARK"

relay() { # relay <tx_hash> <chain_id>
  grpcurl -plaintext -max-time 60 -d "{\"tx_hash\":\"$1\",\"chain_id\":\"$2\"}" \
    "$RELAYER_GRPC" skip.relayer.RelayerApiService.Relay >/dev/null 2>&1
}

echo "autorelay: $CBDC_CHAIN <-> $BESU_CHAIN via $RELAYER_GRPC (state $STATE_DIR)"

while true; do
  # ── Honduras -> Besu ──────────────────────────────────────────────────────
  # Query by event rather than scanning blocks: the MsgTransfer may be wrapped in
  # a group MsgExec, in which case the proposal tx carries no packet at all and
  # only the execution tx does. Searching send_packet finds the right one either
  # way.
  mark=$(cat "$CBDC_MARK")
  tip=$(curl -s -m 5 "$CBDC_RPC/status" | jq -r '.result.sync_info.latest_block_height // empty')
  if [ -n "$tip" ] && [ "$tip" -gt "$mark" ]; then
    rows=$("$CBDCD" query txs --query "send_packet.packet_sequence EXISTS AND tx.height>$mark" \
             --node "$CBDC_RPC" --output json 2>/dev/null \
           | jq -r '.txs[]? | select(.code == 0) | "\(.height) \(.txhash)"' 2>/dev/null)
    highest=$mark
    while read -r height hash; do
      [ -z "${hash:-}" ] && continue
      echo "  -> besu   height=$height tx=$hash"
      if relay "$hash" "$CBDC_CHAIN"; then
        [ "$height" -gt "$highest" ] && highest=$height
      fi
    done <<< "$rows"
    # Advance only to what was handed off, never blindly to the tip: a packet in
    # a block we skipped past would never be re-offered.
    [ "$highest" -gt "$mark" ] && echo "$highest" > "$CBDC_MARK"
  fi

  # ── Besu -> Honduras ──────────────────────────────────────────────────────
  bmark=$(cat "$BESU_MARK")
  btip_hex=$(curl -s -m 5 -X POST --data '{"jsonrpc":"2.0","method":"eth_blockNumber","params":[],"id":1}' \
              -H 'Content-Type: application/json' "$BESU_RPC" | jq -r '.result // empty')
  if [ -n "$btip_hex" ]; then
    btip=$((btip_hex))
    if [ "$btip" -gt "$bmark" ]; then
      from=$(printf '0x%x' $((bmark + 1)))
      logs=$(curl -s -m 10 -X POST --data \
        "{\"jsonrpc\":\"2.0\",\"method\":\"eth_getLogs\",\"params\":[{\"fromBlock\":\"$from\",\"toBlock\":\"$btip_hex\",\"address\":\"$ROUTER\",\"topics\":[\"$SEND_PACKET_TOPIC\"]}],\"id\":1}" \
        -H 'Content-Type: application/json' "$BESU_RPC" | jq -r '.result[]? | "\(.blockNumber) \(.transactionHash)"' 2>/dev/null)
      ok=true
      while read -r bh hash; do
        [ -z "${hash:-}" ] && continue
        echo "  -> cbdc   block=$((bh)) tx=$hash"
        relay "$hash" "$BESU_CHAIN" || ok=false
      done <<< "$logs"
      $ok && echo "$btip" > "$BESU_MARK"
    fi
  fi

  sleep "$INTERVAL"
done
