#!/usr/bin/env bash
# Bring up a single-validator Besu/QBFT chain matching the cbweb3-platform
# Scenario A spoke genesis shape, so anything proven against it transfers.
#
# Genesis constants are copied verbatim from
#   scenario-a/deploy/local/spoke-besu-a/config/configTemplate.json @ origin/develop
# with only chainId varied -- which is the only field the toolkit's
# renderQBFTConfig injects per country.
set -euo pipefail

CHAIN_NAME="${CHAIN_NAME:-brazil}"
CHAIN_ID="${CHAIN_ID:-1337}"          # brazil per scenario-a/samples
RPC_PORT="${RPC_PORT:-8645}"
IMAGE="hyperledger/besu:25.8.0"
DIR="${DIR:-/tmp/cbdc-besu-$CHAIN_NAME}"
CONTAINER="besu-$CHAIN_NAME"

docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
# generate-blockchain-config writes as root, so a plain rm -rf cannot clear a
# previous run's output. Clear it from inside a container instead.
mkdir -p "$DIR"
docker run --rm -v "$DIR:/data" --entrypoint sh "$IMAGE" \
  -c 'rm -rf /data/networkFiles /data/node' >/dev/null 2>&1 || true
rm -f "$DIR"/*.json 2>/dev/null || true

# generate-blockchain-config input: the cbweb3 genesis plus the node-generation
# block the toolkit adds (count 1 -- a freshly founded spoke has one validator).
cat > "$DIR/qbftConfig.json" <<EOF
{
  "genesis": {
    "config": {
      "chainId": $CHAIN_ID,
      "homesteadBlock": 0, "eip150Block": 0, "eip155Block": 0, "eip158Block": 0,
      "byzantiumBlock": 0, "constantinopleBlock": 0, "petersburgBlock": 0,
      "istanbulBlock": 0, "berlinBlock": 0, "londonBlock": 0,
      "preMergeForkBlock": 0, "shanghaiTime": 0, "cancunTime": 0,
      "qbft": {
        "blockperiodseconds": 2,
        "epochlength": 30000,
        "requesttimeoutseconds": 4
      },
      "zeroBaseFee": true
    },
    "nonce": "0x0",
    "timestamp": "0x58ee40ba",
    "gasLimit": "0x1c9c380",
    "difficulty": "0x1",
    "mixHash": "0x63746963616c2062797a616e74696e65206661756c7420746f6c6572616e6365",
    "coinbase": "0x0000000000000000000000000000000000000000",
    "alloc": {
      "C5fdf4076b8F3A5357c5E395ab970B5B54098Fef": { "balance": "10000000000000000000000" },
      "c110089385bad5026E5083443C3b443806DA42Df": { "balance": "10000000000000000000000" },
      "fe3b557e8fb62b89f4916b721be55ceb828dbd73": { "balance": "10000000000000000000000" },
      "627306090abaB3A6e1400e9345bC60c78a8BEf57": { "balance": "10000000000000000000000" },
      "f17f52151EbEF6C7334FAD080c5704D77216b732": { "balance": "10000000000000000000000" },
      "A2ef7fAd3FB7705424b7Cc27d21526828dc08aE8": { "balance": "10000000000000000000000" },
      "17e2FB46C3c8445cF458Fe94b795E32aE50fabA9": { "balance": "10000000000000000000000" },
      "3fCB45E5fED0c339e621bf1C2f87a3d1fB92E399": { "balance": "10000000000000000000000" },
      "ccBa841B4CA824e72609609f79DEe43A99E44b74": { "balance": "10000000000000000000000" },
      "12e28F145001CE04cCb26CBC944c244613d47270": { "balance": "10000000000000000000000" },
      "7834B5AcFd91706b4d11046Ac7F296CA2e9528Ec": { "balance": "10000000000000000000000" },
      "2D5BEc6764271CddE02E6A7273ae1E65D58156Af": { "balance": "10000000000000000000000" }
    }
  },
  "blockchain": { "nodes": { "generate": true, "count": 1 } }
}
EOF

# --to must point INSIDE the container, not at the bind mount: pointed at a
# mounted path Besu creates the directory and then fails its own
# "Output directory already exists" check. Generate to /out, then copy across.
docker run --rm -v "$DIR:/data" --entrypoint sh "$IMAGE" -c '
  /opt/besu/bin/besu operator generate-blockchain-config \
    --config-file=/data/qbftConfig.json --to=/out --private-key-file-name=key >/dev/null &&
  cp -r /out /data/networkFiles
  chmod -R a+rwX /data/networkFiles 2>/dev/null || true'

VALDIR=$(find "$DIR/networkFiles/keys" -mindepth 1 -maxdepth 1 -type d | head -1)
mkdir -p "$DIR/node"
cp "$DIR/networkFiles/genesis.json" "$DIR/node/genesis.json"
cp "$VALDIR/key" "$DIR/node/key"
chmod -R a+rwX "$DIR" 2>/dev/null || true

docker run -d --name "$CONTAINER" \
  -p "$RPC_PORT:8545" \
  -v "$DIR/node:/data" \
  "$IMAGE" \
  --data-path=/data \
  --genesis-file=/data/genesis.json \
  --node-private-key-file=/data/key \
  --rpc-http-enabled \
  --rpc-http-host=0.0.0.0 \
  --rpc-http-port=8545 \
  --rpc-http-api=ETH,NET,WEB3,QBFT,DEBUG,TXPOOL,ADMIN \
  --host-allowlist="*" \
  --rpc-http-cors-origins="*" \
  --min-gas-price=0 \
  --bonsai-historical-block-limit=10000 \
  --bonsai-trie-logs-pruning-window-size=20000 \
  >/dev/null

echo "container: $CONTAINER   rpc: http://127.0.0.1:$RPC_PORT   chainId: $CHAIN_ID"
echo "validator: $(basename "$VALDIR")"
echo "waiting for blocks..."
for i in $(seq 1 45); do
  H=$(curl -s -X POST -H 'Content-Type: application/json' \
      --data '{"jsonrpc":"2.0","method":"eth_blockNumber","params":[],"id":1}' \
      "http://127.0.0.1:$RPC_PORT" 2>/dev/null | jq -r '.result // empty')
  if [ -n "$H" ] && [ "$H" != "0x0" ]; then
    echo "producing blocks: $H ($((16#${H#0x})))"
    exit 0
  fi
  sleep 2
done
echo "TIMED OUT waiting for blocks; last docker logs:"
docker logs --tail 30 "$CONTAINER"
exit 1
