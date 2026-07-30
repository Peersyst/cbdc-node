#!/usr/bin/env bash
# Bring up the full IBC v2 devnet from scratch:
#   chain-a, chain-b  cbdc-node        (EVM, eth_secp256k1 accounts)
#   chain-c           ibc-go simapp    (plain SDK, cross-implementation counterparty)
#   postgres + proof-api + cosmos/ibc-relayer, with all three paths wired.
#
# Required:
#   RELAYER_BIN       path to the cosmos/ibc-relayer binary
#   PROOF_API_IMAGE   docker image of solidity-ibc-eureka programs/proof-api
# Optional:
#   REPO              cbdc-node checkout (default: ../../ from this script)
set -euo pipefail

DEVNET="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="${REPO:-$(cd "$DEVNET/../.." && pwd)}"
CBDCD="$REPO/bin/cbdcd"
RELAYER_BIN="${RELAYER_BIN:-$DEVNET/bin/relayer}"
PROOF_API_IMAGE="${PROOF_API_IMAGE:-proof-api:local}"
SIMD_IMAGE="${SIMD_IMAGE:-ghcr.io/cosmos/ibc-go-simd:main}"
MKCLIENT="${MKCLIENT:-$DEVNET/bin/mkclient}"

RELAYER_API="127.0.0.1:9001"   # NOT 9000: proof-api also binds 9000 (undocumented)
PROOF_API_PORT=3000
PG_PORT=42500

log() { printf '\n\033[1m== %s\033[0m\n' "$*"; }

require() {
	[ -x "$CBDCD" ] || { echo "missing $CBDCD — run 'make build' in $REPO" >&2; exit 1; }
	[ -x "$RELAYER_BIN" ] || { echo "set RELAYER_BIN to the cosmos/ibc-relayer binary" >&2; exit 1; }
	[ -x "$MKCLIENT" ] || { echo "missing $MKCLIENT — build it from ./mkclient" >&2; exit 1; }
	docker image inspect "$PROOF_API_IMAGE" >/dev/null 2>&1 || { echo "missing image $PROOF_API_IMAGE" >&2; exit 1; }
}

down() {
	log "tearing down"
	"$DEVNET/two-chains.sh" stop >/dev/null 2>&1 || true
	SIMD_IMAGE="$SIMD_IMAGE" "$DEVNET/chain-c.sh" stop >/dev/null 2>&1 || true
	pkill -x relayer 2>/dev/null || true
	{ true; } && docker rm -f proof-api ibcv2-postgres ibc-relayer-postgres-1 >/dev/null 2>&1 || true
	sleep 2
}

wait_height() { # wait_height <rpc> <name>
	for _ in $(seq 1 60); do
		h=$(curl -s --max-time 2 "$1/status" 2>/dev/null | jq -r '.result.sync_info.latest_block_height // 0')
		[ "${h:-0}" -ge 2 ] 2>/dev/null && { echo "  $2 at height $h"; return 0; }
		sleep 2
	done
	echo "  $2 never produced blocks" >&2; return 1
}

txa() { $CBDCD tx "$@" --keyring-backend test --gas 500000 --fees 0axrp -y -o json | jq -r .txhash; }
simd() { docker run --rm --network host --user "$(id -u):$(id -g)" -e HOME=/data \
	-v "$DEVNET/chain-c:/data" "$SIMD_IMAGE" "$@" --home /data --node http://127.0.0.1:26857; }

# create_path <homeA> <chainA> <rpcA> <homeB|simd> <chainB> <rpcB>
# Returns "<clientOnA> <clientOnB>" and registers counterparties both ways.
create_path() {
	local ha="$1" ca="$2" ra="$3" hb="$4" cb="$5" rb="$6"
	"$MKCLIENT" "$rb" "$DEVNET/cs/$cb" >/dev/null
	"$MKCLIENT" "$ra" "$DEVNET/cs/$ca" >/dev/null

	if [ "$ha" = "simd" ]; then :; else
		txa ibc client create "$DEVNET/cs/$cb/client_state.json" "$DEVNET/cs/$cb/consensus_state.json" \
			--from alice --home "$ha" --chain-id "$ca" --node "$ra" >/dev/null
	fi
	if [ "$hb" = "simd" ]; then
		cp "$DEVNET/cs/$ca"/*.json "$DEVNET/chain-c/"
		simd tx ibc client create /data/client_state.json /data/consensus_state.json \
			--from alice --chain-id "$cb" --keyring-backend test --gas 500000 --fees 0stake -y >/dev/null 2>&1
	else
		txa ibc client create "$DEVNET/cs/$ca/client_state.json" "$DEVNET/cs/$ca/consensus_state.json" \
			--from alice --home "$hb" --chain-id "$cb" --node "$rb" >/dev/null
	fi
	sleep 6

	local ida idb
	ida=$($CBDCD q ibc client states --node "$ra" -o json | jq -r '.client_states[-1].client_id')
	if [ "$hb" = "simd" ]; then
		idb=$(simd q ibc client states -o json 2>/dev/null | jq -r '.client_states[-1].client_id')
	else
		idb=$($CBDCD q ibc client states --node "$rb" -o json | jq -r '.client_states[-1].client_id')
	fi

	# "aWJj" is base64("ibc"); the trailing empty element matches ibc-go's
	# MerklePath = NewMerklePath([]byte("ibc"), []byte("")). A one-element
	# prefix fails silently at send time and is unrecoverable.
	txa ibc client add-counterparty "$ida" "$idb" "aWJj" "" --from alice --home "$ha" --chain-id "$ca" --node "$ra" >/dev/null
	if [ "$hb" = "simd" ]; then
		simd tx ibc client add-counterparty "$idb" "$ida" "aWJj" "" --from alice --chain-id "$cb" --keyring-backend test --gas 500000 --fees 0stake -y >/dev/null 2>&1
	else
		txa ibc client add-counterparty "$idb" "$ida" "aWJj" "" --from alice --home "$hb" --chain-id "$cb" --node "$rb" >/dev/null
	fi
	sleep 6
	echo "$ida $idb"
}

require
down
mkdir -p "$DEVNET/cs" "$DEVNET/logs"

log "starting chain-a and chain-b (cbdc-node)"
"$DEVNET/two-chains.sh" init
"$DEVNET/two-chains.sh" start
log "starting chain-c (ibc-go simapp)"
SIMD_IMAGE="$SIMD_IMAGE" "$DEVNET/chain-c.sh" init
SIMD_IMAGE="$SIMD_IMAGE" "$DEVNET/chain-c.sh" start

log "waiting for blocks"
wait_height http://127.0.0.1:26657 chain-a
wait_height http://127.0.0.1:26757 chain-b
wait_height http://127.0.0.1:26857 chain-c

# shellcheck disable=SC1091
source "$DEVNET/chain-a.env"; A_ID=$CHAIN_ID A_RPC=$RPC A_HOME=$HOME_DIR A_ALICE=$ALICE
# shellcheck disable=SC1091
source "$DEVNET/chain-b.env"; B_ID=$CHAIN_ID B_RPC=$RPC B_HOME=$HOME_DIR B_ALICE=$ALICE
# shellcheck disable=SC1091
source "$DEVNET/chain-c.env"; C_ID=$CHAIN_ID C_ALICE=$ALICE

log "creating relayer keys"
# The relayer signs with plain cosmos secp256k1. cbdc-node's ante uses the
# stock SDK decorators, so such accounts are accepted even though the chain's
# own keys are eth_secp256k1.
for h in "$A_HOME" "$B_HOME"; do
	$CBDCD keys add rly --algo secp256k1 --keyring-backend test --home "$h" >/dev/null 2>&1
done
RLY_A=$($CBDCD keys show rly -a --keyring-backend test --home "$A_HOME")
RLY_B=$($CBDCD keys show rly -a --keyring-backend test --home "$B_HOME")
KEY_A=$( printf 'y\ny\n' | $CBDCD keys export rly --unarmored-hex --unsafe --keyring-backend test --home "$A_HOME" 2>/dev/null | tail -1)
KEY_B=$( printf 'y\ny\n' | $CBDCD keys export rly --unarmored-hex --unsafe --keyring-backend test --home "$B_HOME" 2>/dev/null | tail -1)
RLY_C=$(docker run --rm -i --user "$(id -u):$(id -g)" -e HOME=/data -v "$DEVNET/chain-c:/data" "$SIMD_IMAGE" keys show relayer -a --keyring-backend test --home /data | tr -d '\r')
KEY_C=$( printf 'y\ny\n' | docker run --rm -i --user "$(id -u):$(id -g)" -e HOME=/data -v "$DEVNET/chain-c:/data" "$SIMD_IMAGE" keys export relayer --unarmored-hex --unsafe --keyring-backend test --home /data 2>/dev/null | tail -1 | tr -d '\r')

$CBDCD tx bank send alice "$RLY_A" 1000000000000000000000axrp --from alice --home "$A_HOME" --chain-id "$A_ID" --node "$A_RPC" --keyring-backend test --gas 300000 --fees 0axrp -y >/dev/null
$CBDCD tx bank send alice "$RLY_B" 1000000000000000000000axrp --from alice --home "$B_HOME" --chain-id "$B_ID" --node "$B_RPC" --keyring-backend test --gas 300000 --fees 0axrp -y >/dev/null
sleep 6

log "creating IBC v2 paths"
read -r A_TO_B B_TO_A <<<"$(create_path "$A_HOME" "$A_ID" "$A_RPC" "$B_HOME" "$B_ID" "$B_RPC")"
echo "  a<->b  $A_TO_B / $B_TO_A"
read -r A_TO_C C_TO_A <<<"$(create_path "$A_HOME" "$A_ID" "$A_RPC" simd "$C_ID" http://127.0.0.1:26857)"
echo "  a<->c  $A_TO_C / $C_TO_A"
read -r B_TO_C C_TO_B <<<"$(create_path "$B_HOME" "$B_ID" "$B_RPC" simd "$C_ID" http://127.0.0.1:26857)"
echo "  b<->c  $B_TO_C / $C_TO_B"

log "writing relayer + proof-api config"
cat >"$DEVNET/ibcv2keys.json" <<EOF
{
  "$A_ID": {"name":"chain-a","address":"$RLY_A","private_key":"$KEY_A"},
  "$B_ID": {"name":"chain-b","address":"$RLY_B","private_key":"$KEY_B"},
  "$C_ID": {"name":"chain-c","address":"$RLY_C","private_key":"$KEY_C"}
}
EOF

emit_chain() { # name chainid prefix rpc grpc symbol decimals counterparties...
	local name=$1 id=$2 prefix=$3 rpc=$4 grpc=$5 sym=$6 dec=$7; shift 7
	cat <<EOF
  $name:
    chain_name: '$name'
    chain_id: '$id'
    type: 'cosmos'
    environment: 'testnet'
    gas_token_symbol: '$sym'
    gas_token_coingecko_id: null
    gas_token_decimals: $dec
    supported_bridges:
      - ibcv2
    ibcv2:
      finality_offset: 0
      ack_batch_size: 10
      ack_batch_timeout: 3s
      ack_batch_concurrency: 1
      recv_batch_size: 10
      recv_batch_timeout: 3s
      recv_batch_concurrency: 1
      timeout_batch_size: 10
      timeout_batch_timeout: 3s
      timeout_batch_concurrency: 1
      should_relay_success_acks: true
      should_relay_error_acks: true
      counterparty_chains:
$(for m in "$@"; do echo "        ${m%%=*}: '${m##*=}'"; done)
    cosmos:
      rpc: '$rpc'
      grpc: '$grpc'
      grpc_tls_enabled: false
      address_prefix: '$prefix'
      tx_submission_delay: 0s
EOF
}

{
	cat <<EOF
postgres:
  hostname: 'localhost'
  port: '$PG_PORT'
  database: 'relayer'
metrics:
  prometheus_address: '0.0.0.0:48001'
relayer_api:
  address: '0.0.0.0:${RELAYER_API##*:}'
ibcv2_proof_api:
  grpc_address: '127.0.0.1:$PROOF_API_PORT'
  grpc_tls_enabled: false
signing:
  keys_path: '$DEVNET/ibcv2keys.json'
chains:
EOF
	emit_chain chain-a "$A_ID" ethm "$A_RPC" 127.0.0.1:9090 XRP 18 "$A_TO_B=$B_ID" "$A_TO_C=$C_ID"
	emit_chain chain-b "$B_ID" ethm "$B_RPC" 127.0.0.1:9190 XRP 18 "$B_TO_A=$A_ID" "$B_TO_C=$C_ID"
	emit_chain chain-c "$C_ID" cosmos http://127.0.0.1:26857 127.0.0.1:9290 STAKE 6 "$C_TO_A=$A_ID" "$C_TO_B=$B_ID"
} >"$DEVNET/relayer-config.yml"

python3 - "$DEVNET" "$A_ID" "$B_ID" "$C_ID" "$RLY_A" "$RLY_B" "$RLY_C" <<'PY'
import json,sys
d,a,b,c,ra,rb,rc = sys.argv[1:8]
rpc={a:"http://127.0.0.1:26657", b:"http://127.0.0.1:26757", c:"http://127.0.0.1:26857"}
signer={a:ra, b:rb, c:rc}
mods=[{"name":"cosmos_to_cosmos","src_chain":s,"dst_chain":t,
       "config":{"src_rpc_url":rpc[s],"target_rpc_url":rpc[t],"signer_address":signer[t]}}
      for s in (a,b,c) for t in (a,b,c) if s!=t]
json.dump({"server":{"address":"0.0.0.0","port":3000,"grpc_web_port":8081},
           "observability":{"level":"info","use_otel":False,"service_name":"ibc-proof-api","otel_endpoint":None},
           "modules":mods}, open(d+"/proof-api.json","w"), indent=2)
PY

log "starting postgres, proof-api, relayer"
docker run -d --name ibcv2-postgres -e POSTGRES_USER=relayer -e POSTGRES_PASSWORD=relayer \
	-e POSTGRES_DB=relayer -p $PG_PORT:5432 postgres:18 >/dev/null
for _ in $(seq 1 30); do docker exec ibcv2-postgres pg_isready -U relayer -d relayer >/dev/null 2>&1 && break; sleep 1; done
"$RELAYER_BIN" migrate --config "$DEVNET/relayer-config.yml"
docker run -d --name proof-api --network host -v "$DEVNET/proof-api.json:/config.json:ro" \
	"$PROOF_API_IMAGE" start --config /config.json >/dev/null
# TZ=UTC is required: the relayer stores packet deadlines as local wall-clock in
# a `timestamp without time zone` column, so any non-UTC host skews every timeout.
TZ=UTC nohup "$RELAYER_BIN" --config "$DEVNET/relayer-config.yml" >"$DEVNET/logs/relayer.log" 2>&1 &
sleep 10

cat >"$DEVNET/paths.env" <<EOF
A_ID=$A_ID
B_ID=$B_ID
C_ID=$C_ID
A_TO_B=$A_TO_B
B_TO_A=$B_TO_A
A_TO_C=$A_TO_C
C_TO_A=$C_TO_A
B_TO_C=$B_TO_C
C_TO_B=$C_TO_B
A_ALICE=$A_ALICE
B_ALICE=$B_ALICE
C_ALICE=$C_ALICE
RELAYER_API=$RELAYER_API
EOF

log "up"
grep -c '"level":"fatal"' "$DEVNET/logs/relayer.log" | sed 's/^/  relayer fatals: /'
echo "  relayer api  $RELAYER_API"
echo "  paths written to $DEVNET/paths.env"
echo "  smoke test:  $DEVNET/transfer.sh a2b 1000000000000000axrp"
