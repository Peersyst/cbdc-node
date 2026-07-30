#!/usr/bin/env bash
# Bring up two independent single-node cbdc chains for IBC v2 work.
# Derived from cbdc-node/local-node.sh, parameterised by chain id + port offset.
set -euo pipefail

REPO="${REPO:-/home/alvaro-laptop/work/cbdc/cbdc-node}"
DEVNET="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CBDCD="$REPO/bin/cbdcd"

KEYRING="test"
KEYALGO="eth_secp256k1"
# A tendermint light client's trusting period must be shorter than the unbonding
# period. The 60s default in local-node.sh expires a client immediately.
UNBONDING_TIME="1814400s"

mkdir -p "$DEVNET/logs"

setup_chain() {
	local NAME="$1" CHAINID="$2" OFFSET="$3"
	local HOMEDIR="$DEVNET/$NAME"
	local CONFIG="$HOMEDIR/config/config.toml"
	local APP_TOML="$HOMEDIR/config/app.toml"
	local GENESIS="$HOMEDIR/config/genesis.json"
	local TMP="$HOMEDIR/config/tmp_genesis.json"

	rm -rf "$HOMEDIR"

	$CBDCD --home "$HOMEDIR" config set client chain-id "$CHAINID" --chain-id "$CHAINID"
	$CBDCD --home "$HOMEDIR" config set client keyring-backend "$KEYRING"

	$CBDCD --home "$HOMEDIR" keys add alice --keyring-backend "$KEYRING" --algo "$KEYALGO" >/dev/null 2>&1
	$CBDCD --home "$HOMEDIR" keys add relayer --keyring-backend "$KEYRING" --algo "$KEYALGO" >/dev/null 2>&1

	$CBDCD --home "$HOMEDIR" init "$NAME" -o --chain-id "$CHAINID" >/dev/null 2>&1

	local ALICE RELAYER
	ALICE=$($CBDCD --home "$HOMEDIR" keys show alice -a --keyring-backend "$KEYRING")
	RELAYER=$($CBDCD --home "$HOMEDIR" keys show relayer -a --keyring-backend "$KEYRING")

	jq '.consensus.params["block"]["max_gas"]="10500000"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["crisis"]["constant_fee"]["denom"]="axrp"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["evm"]["params"]["evm_denom"]="axrp"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["gov"]["params"]["min_deposit"][0]["denom"]="axrp"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["gov"]["params"]["min_deposit"][0]["amount"]="1"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["gov"]["params"]["voting_period"]="10s"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["gov"]["params"]["expedited_voting_period"]="5s"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["staking"]["params"]["bond_denom"]="apoa"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["staking"]["params"]["unbonding_time"]="'"$UNBONDING_TIME"'"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["feemarket"]["params"]["base_fee"]="0"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["feemarket"]["params"]["no_base_fee"]=true' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["feemarket"]["params"]["min_gas_price"]="0.000000000000000000"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state.bank.denom_metadata=[{"description":"XRP is the gas token","denom_units":[{"denom":"axrp"},{"denom":"xrp","exponent":18}],"base":"axrp","display":"xrp","name":"XRP","symbol":"XRP"}]' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state.erc20.native_precompiles=["0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"]' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state.erc20.token_pairs=[{contract_owner:1,erc20_address:"0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",denom:"axrp",enabled:true,"owner_address":"'"$ALICE"'"}]' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["slashing"]["params"]["slash_fraction_double_sign"]="0"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["slashing"]["params"]["slash_fraction_downtime"]="0"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"
	jq '.app_state["cbdc"]["params"]["owner"]="'"$ALICE"'"' "$GENESIS" >"$TMP" && mv "$TMP" "$GENESIS"

	$CBDCD --home "$HOMEDIR" genesis add-genesis-account "$ALICE" 1000000apoa,1000000000000000000000000000axrp --keyring-backend "$KEYRING"
	$CBDCD --home "$HOMEDIR" genesis add-genesis-account "$RELAYER" 1000000000000000000000000000axrp --keyring-backend "$KEYRING"

	$CBDCD --home "$HOMEDIR" genesis gentx alice 1000000apoa --fees 0axrp --gas 1000000 --keyring-backend "$KEYRING" --chain-id "$CHAINID" >/dev/null 2>&1
	$CBDCD --home "$HOMEDIR" genesis collect-gentxs >/dev/null 2>&1
	$CBDCD --home "$HOMEDIR" genesis validate >/dev/null

	# ports
	sed -i "s|laddr = \"tcp://127.0.0.1:26657\"|laddr = \"tcp://0.0.0.0:$((26657 + OFFSET))\"|" "$CONFIG"
	sed -i "s|laddr = \"tcp://0.0.0.0:26656\"|laddr = \"tcp://0.0.0.0:$((26656 + OFFSET))\"|" "$CONFIG"
	sed -i "s|pprof_laddr = \"localhost:6060\"|pprof_laddr = \"localhost:$((6060 + OFFSET))\"|" "$CONFIG"
	sed -i "s|prometheus_listen_addr = \":26660\"|prometheus_listen_addr = \":$((26660 + OFFSET))\"|" "$CONFIG"
	sed -i "s|address = \"tcp://localhost:1317\"|address = \"tcp://0.0.0.0:$((1317 + OFFSET))\"|" "$APP_TOML"
	sed -i "s|address = \"localhost:9090\"|address = \"0.0.0.0:$((9090 + OFFSET))\"|" "$APP_TOML"
	sed -i "s|address = \"127.0.0.1:8545\"|address = \"127.0.0.1:$((8545 + OFFSET))\"|" "$APP_TOML"
	sed -i "s|ws-address = \"127.0.0.1:8546\"|ws-address = \"127.0.0.1:$((8546 + OFFSET))\"|" "$APP_TOML"
	sed -i "s|geth-metrics-address = \"127.0.0.1:8100\"|geth-metrics-address = \"127.0.0.1:$((8100 + OFFSET))\"|" "$APP_TOML"
	sed -i "s|metrics-address = \"127.0.0.1:6065\"|metrics-address = \"127.0.0.1:$((6065 + OFFSET))\"|" "$APP_TOML"

	# enable APIs, keep memiavl off
	sed -i 's/prometheus = false/prometheus = true/' "$CONFIG"
	sed -i 's/enabled = false/enabled = true/g' "$APP_TOML"
	sed -i 's/enable = false/enable = true/g' "$APP_TOML"
	grep -q -F '[memiavl]' "$APP_TOML" && sed -i '/\[memiavl\]/,/^\[/ s/enable = true/enable = false/' "$APP_TOML"

	# tx indexing is required: the relayer and proof API look packets up by tx hash
	sed -i 's/^indexer = .*/indexer = "kv"/' "$CONFIG"

	cat >"$DEVNET/$NAME.env" <<EOF
CHAIN_NAME=$NAME
CHAIN_ID=$CHAINID
HOME_DIR=$HOMEDIR
RPC=http://127.0.0.1:$((26657 + OFFSET))
GRPC=127.0.0.1:$((9090 + OFFSET))
API=http://127.0.0.1:$((1317 + OFFSET))
ALICE=$ALICE
RELAYER=$RELAYER
EOF
	echo "  $NAME  $CHAINID  rpc=$((26657 + OFFSET)) grpc=$((9090 + OFFSET))  alice=$ALICE relayer=$RELAYER"
}

start_chain() {
	local NAME="$1"
	local HOMEDIR="$DEVNET/$NAME"
	# shellcheck disable=SC1090
	source "$DEVNET/$NAME.env"
	nohup "$CBDCD" start --home "$HOMEDIR" --chain-id "$CHAIN_ID" \
		--log_level info --metrics \
		--json-rpc.api eth,txpool,personal,net,debug,web3 \
		>"$DEVNET/logs/$NAME.log" 2>&1 &
	echo $! >"$DEVNET/logs/$NAME.pid"
	echo "  started $NAME pid=$(cat "$DEVNET/logs/$NAME.pid")"
}

case "${1:-all}" in
init)
	echo "initialising chains:"
	setup_chain chain-a cbdc_1449999-1 0
	setup_chain chain-b cbdc_1449998-1 100
	;;
start)
	echo "starting chains:"
	start_chain chain-a
	start_chain chain-b
	;;
stop)
	for p in "$DEVNET"/logs/*.pid; do
		[ -f "$p" ] && kill "$(cat "$p")" 2>/dev/null && echo "  stopped $(basename "$p" .pid)"
		rm -f "$p"
	done
	;;
all)
	"$0" stop || true
	"$0" init
	"$0" start
	;;
esac
