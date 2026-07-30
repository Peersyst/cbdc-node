#!/usr/bin/env bash
# Chain C: stock ibc-go simd v10.3.0, as a cross-implementation counterparty.
# Deliberately NOT cbdc-node: no EVM, no erc20/cbdc/poa modules, plain secp256k1.
set -euo pipefail

DEVNET="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HOME_DIR="$DEVNET/chain-c"
IMG="${SIMD_IMAGE:-ghcr.io/cosmos/ibc-go-simd:main}"
CHAINID="simd-1"
# ports offset +200 from chain A
RPC_PORT=26857
GRPC_PORT=9290
P2P_PORT=26856
API_PORT=1517

simd() { docker run --rm --user "$(id -u):$(id -g)" -e HOME=/data -v "$HOME_DIR:/data" "$IMG" "$@" --home /data; }

case "${1:-all}" in
init)
	rm -rf "$HOME_DIR"; mkdir -p "$HOME_DIR"
	simd init chain-c --chain-id "$CHAINID" >/dev/null 2>&1
	simd keys add alice --keyring-backend test >/dev/null 2>&1
	simd keys add relayer --keyring-backend test >/dev/null 2>&1
	ALICE=$(simd keys show alice -a --keyring-backend test)
	RELAYER=$(simd keys show relayer -a --keyring-backend test)

	G="$HOME_DIR/config/genesis.json"
	# stake is the bond denom; give both accounts plenty
	simd genesis add-genesis-account "$ALICE" 100000000000000stake --keyring-backend test
	simd genesis add-genesis-account "$RELAYER" 100000000000000stake --keyring-backend test
	simd genesis gentx alice 1000000000stake --chain-id "$CHAINID" --keyring-backend test >/dev/null 2>&1
	simd genesis collect-gentxs >/dev/null 2>&1

	# short voting period so gov steps are scriptable; long unbonding so clients live
	tmp=$(mktemp)
	jq '.app_state.gov.params.voting_period="30s"
	    | .app_state.gov.params.expedited_voting_period="15s"
	    | .app_state.gov.params.min_deposit[0].denom="stake"
	    | .app_state.gov.params.min_deposit[0].amount="1"
	    | .app_state.staking.params.unbonding_time="1814400s"' "$G" >"$tmp" && mv "$tmp" "$G"

	sed -i "s|laddr = \"tcp://127.0.0.1:26657\"|laddr = \"tcp://0.0.0.0:$RPC_PORT\"|" "$HOME_DIR/config/config.toml"
	sed -i "s|laddr = \"tcp://0.0.0.0:26656\"|laddr = \"tcp://0.0.0.0:$P2P_PORT\"|" "$HOME_DIR/config/config.toml"
	sed -i "s|prometheus_listen_addr = \":26660\"|prometheus_listen_addr = \":26860\"|" "$HOME_DIR/config/config.toml"
	sed -i "s|pprof_laddr = \"localhost:6060\"|pprof_laddr = \"localhost:6260\"|" "$HOME_DIR/config/config.toml"
	sed -i "s|^indexer = .*|indexer = \"kv\"|" "$HOME_DIR/config/config.toml"
	sed -i "s|address = \"tcp://localhost:1317\"|address = \"tcp://0.0.0.0:$API_PORT\"|" "$HOME_DIR/config/app.toml"
	sed -i "s|address = \"localhost:9090\"|address = \"0.0.0.0:$GRPC_PORT\"|" "$HOME_DIR/config/app.toml"
	sed -i 's/^enable = false/enable = true/' "$HOME_DIR/config/app.toml"
	sed -i 's/minimum-gas-prices = ".*"/minimum-gas-prices = "0stake"/' "$HOME_DIR/config/app.toml"

	cat >"$DEVNET/chain-c.env" <<EOF
CHAIN_NAME=chain-c
CHAIN_ID=$CHAINID
HOME_DIR=$HOME_DIR
RPC=http://127.0.0.1:$RPC_PORT
GRPC=127.0.0.1:$GRPC_PORT
ALICE=$ALICE
RELAYER=$RELAYER
EOF
	echo "  chain-c $CHAINID rpc=$RPC_PORT grpc=$GRPC_PORT alice=$ALICE relayer=$RELAYER"
	;;
start)
	docker rm -f chain-c >/dev/null 2>&1 || true
	docker run -d --name chain-c --network host --user "$(id -u):$(id -g)" -e HOME=/data -v "$HOME_DIR:/data" "$IMG" \
		start --home /data --grpc.address "0.0.0.0:$GRPC_PORT" >/dev/null
	echo "  chain-c started"
	;;
stop)
	docker rm -f chain-c >/dev/null 2>&1 || true
	;;
all)
	"$0" stop; "$0" init; "$0" start
	;;
esac
