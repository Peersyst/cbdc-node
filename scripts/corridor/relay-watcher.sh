#!/usr/bin/env bash
# Relays corridor packets in both directions without intervention.
#
# qbftproofapi constructs proofs; by DEC-7 it deliberately does not watch, retry
# or keep state. This is the piece that does: it polls both chains, drives every
# leg a packet needs (recv, then the ack that clears the commitment), and keeps a
# durable high-water mark per direction.
#
# It is a corridor operator's tool, not part of the chain. Nothing here signs for
# anyone but the configured relayer key, and a relayer cannot forge a transfer --
# the proofs come from qbftproofapi and the attestations from the attestor
# sidecar, which signs only what it has independently verified against its own
# view of cbdc-node. Deliberately not named here: this script drives whichever
# attestor qbftproofapi is pointed at (upstream cosmos/ibc-attestor on the
# Scenario B leg per DEC-32, cmd/qbftattestor on the retired devnet), and it
# never talks to either one directly.
#
# Usage:
#   scripts/corridor/relay-watcher.sh
# with the environment below; every value has a devnet default.
set -uo pipefail

CBDC_RPC="${CBDC_RPC:-http://127.0.0.1:26657}"
BESU_RPC="${BESU_RPC:-http://127.0.0.1:8845}"
PROOF_API="${PROOF_API:-127.0.0.1:8888}"
ROUTER="${ROUTER:?ICS26Router address required}"
CBDC_CHAIN="${CBDC_CHAIN:-cbdc_1449999-1}"
BESU_CHAIN="${BESU_CHAIN:-1337}"
CBDC_CLIENT="${CBDC_CLIENT:-qbftclient-0}"
BESU_KEY="${BESU_KEY:?Besu private key required}"
CBDC_HOME="${CBDC_HOME:?cbdc-node home required}"
CBDC_FROM="${CBDC_FROM:-alice}"
CBDC_GAS="${CBDC_GAS:-3000000}"
CBDCD="${CBDCD:-bin/cbdcd}"
STATE_DIR="${STATE_DIR:?state directory required}"
INTERVAL="${INTERVAL:-5}"

# SendPacket(bytes32 indexed, uint64 indexed, ...) on ICS26Router.
SEND_PACKET_TOPIC=0xab3a4458a269be61dfa43faa33aa7b1f5d570716f83ad078bc2ba5dab039abae

mkdir -p "$STATE_DIR"
CBDC_MARK="$STATE_DIR/cbdc-height"
BESU_MARK="$STATE_DIR/besu-block"
[ -f "$CBDC_MARK" ] || echo 0 > "$CBDC_MARK"
[ -f "$BESU_MARK" ] || echo 0 > "$BESU_MARK"

log() { echo "$(date -u +%H:%M:%S) $*"; }

# Marks advance ONLY after a leg completes. A mark that ran ahead of a stuck
# packet would hide it forever -- the queries below are strictly "greater than",
# so nothing ever looks backwards. To recover a stuck packet, lower these files.
advance() { echo "$2" > "$1"; }

b64_of_hex() { python3 -c "import base64,binascii,sys;print(base64.b64encode(binascii.unhexlify(sys.argv[1].removeprefix('0x'))).decode())" "$1"; }

relay_by_tx() { # <json body> -> base64 tx on stdout, empty on failure
  grpcurl -plaintext -d "$1" "$PROOF_API" proofapi.ProofApiService/RelayByTx 2>/dev/null | jq -r '.tx // empty'
}

# The outbound response is ICS26Router calldata: submit it as an ordinary EVM tx.
submit_to_besu() { # <base64> -> tx hash on stdout
  local cd; cd=0x$(python3 -c "import base64,sys;print(base64.b64decode(sys.argv[1]).hex())" "$1")
  cast send "$ROUTER" "$cd" --rpc-url "$BESU_RPC" --private-key "$BESU_KEY" --legacy --json 2>/dev/null \
    | jq -r 'select(.status=="0x1") | .transactionHash'
}

# The inbound response is a bare cosmos.tx.v1beta1.TxBody -- not a signable
# transaction. It has to be wrapped in a TxRaw, decoded, given a fee, then signed.
# Nothing upstream does this step.
submit_to_cbdc() { # <base64 TxBody> -> tx hash on stdout
  local raw tmp; tmp=$(mktemp -d)
  raw=$(python3 - "$1" <<'PY'
import base64, sys
body = base64.b64decode(sys.argv[1])
def varint(n):
    out = bytearray()
    while True:
        b = n & 0x7f; n >>= 7
        out.append(b | (0x80 if n else 0))
        if not n: return bytes(out)
print(base64.b64encode(b'\x0a'+varint(len(body))+body+b'\x12'+varint(0)).decode())
PY
)
  "$CBDCD" tx decode "$raw" --output json 2>/dev/null \
    | jq --arg g "$CBDC_GAS" '.auth_info.fee={amount:[],gas_limit:$g,payer:"",granter:""}' > "$tmp/tx.json" || { rm -rf "$tmp"; return 1; }
  "$CBDCD" tx sign "$tmp/tx.json" --from "$CBDC_FROM" --keyring-backend test --home "$CBDC_HOME" \
    --chain-id "$CBDC_CHAIN" --node "$CBDC_RPC" --output-document "$tmp/signed.json" >/dev/null 2>&1 || { rm -rf "$tmp"; return 1; }
  local hash
  hash=$("$CBDCD" tx broadcast "$tmp/signed.json" --home "$CBDC_HOME" --node "$CBDC_RPC" --output json 2>/dev/null \
    | jq -r 'select(.code==0) | .txhash')
  rm -rf "$tmp"
  [ -z "$hash" ] && return 1

  # Broadcast in sync mode returns after CheckTx -- accepted into the mempool,
  # NOT committed. The ack proof that follows needs the recv COMMITTED and its
  # events indexed, so asking straight away loses a race the Besu side never has
  # (cast send waits for a receipt). Wait for the block before returning.
  wait_for_cbdc_tx "$hash" || return 1
  echo "$hash"
}

wait_for_cbdc_tx() { # <hash> -- returns non-zero if it never commits
  local i
  for i in $(seq 1 30); do
    if curl -s "$CBDC_RPC/tx?hash=0x$1" 2>/dev/null | jq -e '.result.height' >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  return 1
}

# Honduras -> Brazil. Deliver the packet, then relay the ack back so the
# commitment (and the escrow behind it) does not sit open. Escrow release and
# commitment clearing are separate events; only the ack does the second.
poll_cbdc_to_besu() {
  local mark q res height hash seq recv ack
  mark=$(cat "$CBDC_MARK")
  q=$(printf "send_packet.packet_source_client='%s' AND tx.height>%s" "$CBDC_CLIENT" "$mark")
  res=$(curl -s -G "$CBDC_RPC/tx_search" --data-urlencode "query=\"$q\"" \
        --data-urlencode 'order_by="asc"' --data-urlencode 'per_page=20' 2>/dev/null)
  [ -z "$res" ] && return

  while read -r height hash seq; do
    [ -z "$hash" ] && continue
    log "HN->BR packet seq=$seq at height $height ($hash)"

    recv=$(relay_by_tx "{\"src_chain\":\"$CBDC_CHAIN\",\"dst_chain\":\"$BESU_CHAIN\",\"source_tx_ids\":[\"$(b64_of_hex "$hash")\"],\"src_packet_sequences\":[$seq]}")
    [ -z "$recv" ] && { log "  recv proof unavailable, leaving the mark for a retry"; return; }
    recv=$(submit_to_besu "$recv")
    [ -z "$recv" ] && { log "  recv did not land on Besu, leaving the mark for a retry"; return; }
    log "  delivered on Besu: $recv"

    # Ack: (src,dst) FLIPPED -- src is where the ack was WRITTEN, and the ack
    # always delivers on the chain that sent the packet.
    ack=$(relay_by_tx "{\"src_chain\":\"$BESU_CHAIN\",\"dst_chain\":\"$CBDC_CHAIN\",\"source_tx_ids\":[\"$(b64_of_hex "$recv")\"],\"dst_packet_sequences\":[$seq]}")
    if [ -n "$ack" ] && ack=$(submit_to_cbdc "$ack") && [ -n "$ack" ]; then
      log "  ack cleared the commitment: $ack"
    else
      log "  WARNING delivered but the ack did not land; commitment still open for seq=$seq"
    fi

    advance "$CBDC_MARK" "$height"
  done < <(echo "$res" | jq -r '.result.txs[]? | . as $t | ($t.tx_result.events[]? | select(.type=="send_packet") | .attributes[]? | select(.key=="packet_sequence") | .value) as $s | "\($t.height) \($t.hash) \($s)"' 2>/dev/null)
}

# Brazil -> Honduras. Same shape, mirrored: the recv is a Cosmos tx and the ack
# is router calldata.
poll_besu_to_cbdc() {
  local mark tip logs hash seq recv ack blk
  mark=$(cat "$BESU_MARK")
  tip=$(cast block-number --rpc-url "$BESU_RPC" 2>/dev/null) || return
  [ -z "$tip" ] && return
  [ "$mark" -ge "$tip" ] && return

  logs=$(cast rpc eth_getLogs "{\"fromBlock\":\"$(printf '0x%x' $((mark+1)))\",\"toBlock\":\"$(printf '0x%x' "$tip")\",\"address\":\"$ROUTER\",\"topics\":[\"$SEND_PACKET_TOPIC\"]}" --rpc-url "$BESU_RPC" 2>/dev/null)
  [ -z "$logs" ] && return

  while read -r blk hash seq; do
    [ -z "$hash" ] && continue
    log "BR->HN packet seq=$seq in block $blk ($hash)"

    recv=$(relay_by_tx "{\"src_chain\":\"$BESU_CHAIN\",\"dst_chain\":\"$CBDC_CHAIN\",\"source_tx_ids\":[\"$(b64_of_hex "$hash")\"],\"src_packet_sequences\":[$seq]}")
    [ -z "$recv" ] && { log "  recv proof unavailable, leaving the mark for a retry"; return; }
    recv=$(submit_to_cbdc "$recv")
    [ -z "$recv" ] && { log "  recv did not land on cbdc-node, leaving the mark for a retry"; return; }
    log "  delivered on cbdc-node: $recv"

    ack=$(relay_by_tx "{\"src_chain\":\"$CBDC_CHAIN\",\"dst_chain\":\"$BESU_CHAIN\",\"source_tx_ids\":[\"$(b64_of_hex "$recv")\"],\"dst_packet_sequences\":[$seq]}")
    if [ -n "$ack" ] && ack=$(submit_to_besu "$ack") && [ -n "$ack" ]; then
      log "  ack cleared the commitment: $ack"
    else
      log "  WARNING delivered but the ack did not land; commitment still open for seq=$seq"
    fi

    advance "$BESU_MARK" "$blk"
  done < <(echo "$logs" | jq -r '.[]? | "\(.blockNumber|ltrimstr("0x")|ascii_downcase) \(.transactionHash) \(.topics[2]|ltrimstr("0x"))"' 2>/dev/null \
           | while read -r b h s; do
               # Skip rather than let $((16#)) abort the loop: one malformed log
               # entry must not stop the other packets in the batch from being
               # relayed.
               [ -n "$b" ] && [ -n "$s" ] || continue
               echo "$((16#$b)) $h $((16#$s))"
             done)
}

log "watching $CBDC_CHAIN <-> $BESU_CHAIN via $PROOF_API"
log "  router $ROUTER, client $CBDC_CLIENT, marks in $STATE_DIR"
while true; do
  poll_cbdc_to_besu
  poll_besu_to_cbdc
  sleep "$INTERVAL"
done
