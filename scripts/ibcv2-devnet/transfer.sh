#!/usr/bin/env bash
# Send an IBC v2 transfer between any two devnet chains and drive the relayer
# to completion.
#
#   ./transfer.sh a b 1000000000000000axrp
#   ./transfer.sh b c 1000000000000000ibc/<hash>
set -euo pipefail

DEVNET="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="${REPO:-$(cd "$DEVNET/../.." && pwd)}"
CBDCD="$REPO/bin/cbdcd"
SIMD_IMAGE="${SIMD_IMAGE:-ghcr.io/cosmos/ibc-go-simd:main}"

# shellcheck disable=SC1091
source "$DEVNET/paths.env"

SRC="${1:?usage: transfer.sh <a|b|c> <a|b|c> <coin>}"
DST="${2:?usage: transfer.sh <a|b|c> <a|b|c> <coin>}"
COIN="${3:?usage: transfer.sh <a|b|c> <a|b|c> <coin>}"

client_var="$(echo "${SRC}_TO_${DST}" | tr '[:lower:]' '[:upper:]')"
CLIENT="${!client_var:?no path from $SRC to $DST}"

case "$SRC" in
a) SRC_ID=$A_ID SRC_RPC=http://127.0.0.1:26657 SRC_HOME=$DEVNET/chain-a ;;
b) SRC_ID=$B_ID SRC_RPC=http://127.0.0.1:26757 SRC_HOME=$DEVNET/chain-b ;;
c) SRC_ID=$C_ID SRC_RPC=http://127.0.0.1:26857 SRC_HOME=simd ;;
*) echo "bad source $SRC" >&2; exit 1 ;;
esac
case "$DST" in
a) RECEIVER=$A_ALICE ;;
b) RECEIVER=$B_ALICE ;;
c) RECEIVER=$C_ALICE ;;
*) echo "bad destination $DST" >&2; exit 1 ;;
esac

# IBC v2 timeouts are unix *seconds*, capped at now + 24h (MaxTimeoutDelta).
# The transfer CLI's relative default is nanoseconds, which the v2 path reads
# as seconds and rejects, so always pass an absolute timeout.
TIMEOUT=$(( $(date +%s) + 3600 ))

if [ "$SRC_HOME" = "simd" ]; then
	TX=$(docker run --rm --network host --user "$(id -u):$(id -g)" -e HOME=/data \
		-v "$DEVNET/chain-c:/data" "$SIMD_IMAGE" \
		tx ibc-transfer transfer transfer "$CLIENT" "$RECEIVER" "$COIN" \
		--absolute-timeouts --packet-timeout-height 0-0 --packet-timeout-timestamp "$TIMEOUT" \
		--from alice --home /data --node "$SRC_RPC" --chain-id "$SRC_ID" \
		--keyring-backend test --gas 800000 --fees 0stake -y -o json 2>/dev/null | tail -1 | jq -r .txhash)
else
	TX=$($CBDCD tx ibc-transfer transfer transfer "$CLIENT" "$RECEIVER" "$COIN" \
		--absolute-timeouts --packet-timeout-height 0-0 --packet-timeout-timestamp "$TIMEOUT" \
		--from alice --home "$SRC_HOME" --chain-id "$SRC_ID" --node "$SRC_RPC" \
		--keyring-backend test --gas 800000 --fees 0axrp -y -o json | jq -r .txhash)
fi

echo "$SRC -> $DST  client=$CLIENT  tx=$TX"
sleep 6

grpcurl -plaintext -d "{\"tx_hash\":\"$TX\",\"chain_id\":\"$SRC_ID\"}" "$RELAYER_API" \
	skip.relayer.RelayerApiService/Relay >/dev/null

for _ in $(seq 1 30); do
	sleep 5
	STATE=$(grpcurl -plaintext -d "{\"tx_hash\":\"$TX\",\"chain_id\":\"$SRC_ID\"}" "$RELAYER_API" \
		skip.relayer.RelayerApiService/Status 2>/dev/null | jq -r '.packetStatuses[0].state')
	[ "$STATE" = "TRANSFER_STATE_COMPLETE" ] && break
	[ "$STATE" = "TRANSFER_STATE_FAILED" ] && { echo "FAILED"; exit 1; }
done
echo "  $STATE"

# COMPLETE means the packet lifecycle finished, NOT that value moved: a rejected
# receive also ends COMPLETE, with a refund instead of a delivery.
grpcurl -plaintext -d "{\"tx_hash\":\"$TX\",\"chain_id\":\"$SRC_ID\"}" "$RELAYER_API" \
	skip.relayer.RelayerApiService/Status 2>/dev/null |
	jq -c '.packetStatuses[0]|{state,seq:.sequenceNumber,recv:.recvTx.chainId,ack:.ackTx.chainId,timeout:.timeoutTx.chainId}'
