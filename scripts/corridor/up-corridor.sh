#!/usr/bin/env bash
# Bring up one corridor leg: cbdc-node <-> a Besu/QBFT chain.
#
# Every step below has an irreversible or silent-failure trap behind it, and all
# of them were hit at least once getting here. The point of this script is that
# they are hit zero times again -- it refuses to proceed rather than producing a
# corridor that looks fine and is not.
#
# What it does NOT do: deploy the contracts. That is
# contracts/spoke/DeployCorridorHub.s.sol, run from a writable eureka checkout --
# see docs/corridor-deploy-inputs.md for the build recipe, which is not obvious.
# Pass the addresses it printed in via env.
#
# Usage:
#   ROUTER=0x… TRANSFER=0x… LIGHT_CLIENT=0x… BESU_RPC=… BESU_CHAIN=… \
#   CBDC_CLIENT=qbftclient-0 BESU_CLIENT=client-0 \
#   ATTESTOR_KEY=<hex> RELAYER_KEY_NAME=relayer0 \
#   scripts/corridor/up-corridor.sh
set -uo pipefail

CBDC_RPC="${CBDC_RPC:-http://127.0.0.1:26657}"
CBDC_CHAIN="${CBDC_CHAIN:-cbdc_1449999-1}"
CBDC_HOME="${CBDC_HOME:?cbdc-node home required}"
CBDCD="${CBDCD:-bin/cbdcd}"
BESU_RPC="${BESU_RPC:?Besu JSON-RPC required}"
BESU_CHAIN="${BESU_CHAIN:?Besu EVM chain id required}"
ROUTER="${ROUTER:?ICS26Router address required}"
LIGHT_CLIENT="${LIGHT_CLIENT:?AttestationLightClient address required}"
CBDC_CLIENT="${CBDC_CLIENT:?cbdc-node client id required}"
BESU_CLIENT="${BESU_CLIENT:?Besu client id required}"
ATTESTOR_KEY="${ATTESTOR_KEY:?attestor secp256k1 key required, hex without 0x}"
RELAYER_KEY_NAME="${RELAYER_KEY_NAME:?cbdc-node keyring name of the relayer for THIS leg}"
STATE_ROOT="${STATE_ROOT:-$PWD/.corridor}"

ATTESTOR_HTTP="${ATTESTOR_HTTP:-127.0.0.1:8090}"
ATTESTOR_GRPC="${ATTESTOR_GRPC:-127.0.0.1:8091}"
PROOF_API="${PROOF_API:-127.0.0.1:8888}"

LEG="$BESU_CHAIN-$BESU_CLIENT"
LEG_DIR="$STATE_ROOT/$LEG"
REGISTRY="$STATE_ROOT/attestor-keys.tsv"
mkdir -p "$LEG_DIR" && touch "$REGISTRY"

die() { echo "ERROR: $*" >&2; exit 1; }
ok()  { echo "  ok   $*"; }

# ── Guard 1: attestor key uniqueness ──────────────────────────────────────────
# The signed attestation payload carries NO domain separation -- no chain id, no
# client id, no verifying contract (x/qbftclient/attestor/attestation.go:23-40).
# A signature is therefore valid against ANY AttestationLightClient whose set
# holds the key. Reusing a key across corridors makes attestations cross-replay,
# and because two chains disagree on the timestamp at a given height, a
# cross-replayed state attestation is a PERMANENT FREEZE with no unfreeze.
#
# The attestor's own freeze guard cannot save you here: it is a durable log under
# -state-dir, so two processes sharing a key have no shared guard at all.
KEY_FP=$(printf '%s' "$ATTESTOR_KEY" | sha256sum | cut -c1-16)
# Match on grep's own status, not a pipeline's. `grep ... | head` reports HEAD's
# status, which is 0 even when grep matched nothing, so the branch would be taken
# on an empty registry and this guard would block every first deployment. It
# happens to work above only because `pipefail` is set 40 lines up -- too subtle
# to leave load-bearing.
prior=$(awk -F'\t' -v fp="$KEY_FP" '$1 == fp { print; exit }' "$REGISTRY" 2>/dev/null)
if [ -n "$prior" ]; then
  prior_leg=$(printf '%s' "$prior" | cut -f2)
  [ "$prior_leg" = "$LEG" ] || die "attestor key already bound to leg '$prior_leg'.
  Every (key, client) pair must be unique per corridor AND per deployment.
  Generate a fresh key:  cast wallet new
  Then redeploy this leg's AttestationLightClient with it -- the attestor set is
  fixed in the constructor, so re-keying means a new client id, and a new client
  id means new voucher denoms on this leg. Cheap now; a migration later."
fi

# ── Guard 2: the relayer needs its OWN account, per leg ───────────────────────
# Two processes signing cbdc-node txs from one account collide on the sequence
# number, and the loser is silently dropped. Observed twice: once between the
# sender and the relayer, once between two legs' relayers. Both times a packet
# was DELIVERED and its acknowledgement lost, leaving the commitment open behind
# money that had already moved -- the exact state an escrow-only monitor calls
# settled.
RELAYER_ADDR=$("$CBDCD" keys show "$RELAYER_KEY_NAME" -a --keyring-backend test --home "$CBDC_HOME" 2>/dev/null) \
  || die "no key '$RELAYER_KEY_NAME' in the keyring. Create one PER LEG:
  $CBDCD keys add $RELAYER_KEY_NAME --algo secp256k1 --keyring-backend test --home $CBDC_HOME"
# awk rather than grep -P: PCRE is a GNU extension, absent on macOS and busybox,
# and a guard that silently stops working off-Linux is worse than none.
used_leg=$(awk -F'\t' -v addr="$RELAYER_ADDR" -v leg="$LEG" \
  '$3 == addr && $2 != leg { print $2; exit }' "$REGISTRY" 2>/dev/null)
if [ -n "$used_leg" ]; then
  die "relayer account $RELAYER_ADDR is already used by leg '$used_leg'.
  Each leg needs its own account, or their transactions collide on the sequence
  number and the loser is dropped without an error."
fi

# ── Guard 3: the relayer's key algorithm, and the signer address it implies ───
# cbdc-node accepts plain secp256k1 alongside its own eth_secp256k1
# (docs/ibc-v2-devnet-findings.md §3.6), so cosmos/ibc-relayer needs no port.
# But qbftproofapi stamps -signer into Msg.Signer, and the SDK requires
# msg-signer == tx-signer. Give it an eth-derived address while the relayer
# signs from a cosmos-derived one and every ack fails, looking like a curve
# incompatibility. It is not.
case "$("$CBDCD" keys show "$RELAYER_KEY_NAME" --keyring-backend test --home "$CBDC_HOME" --output json 2>/dev/null | grep -o '"[a-z_0-9]*secp256k1"' | head -1)" in
  *eth_secp256k1*) echo "  warn attestor/relayer key '$RELAYER_KEY_NAME' is eth_secp256k1.
       That is fine for the watcher, but cosmos/ibc-relayer derives its address
       with cosmos rules, so -signer below must be the address IT derives, not
       this one. Prefer --algo secp256k1 for a relayer account." ;;
esac
ok "relayer account for this leg: $RELAYER_ADDR"

# ── Counterparty registration, with the asymmetry spelled out ────────────────
if "$CBDCD" query ibc client counterparty-info "$CBDC_CLIENT" --node "$CBDC_RPC" >/dev/null 2>&1; then
  ok "counterparty already registered on $CBDC_CLIENT"
else
  # 🔴 The two sides take DIFFERENT prefixes and both are irreversible.
  #    Besu:   a single EMPTY element [0x]        (set by DeployCorridorHub)
  #    Cosmos: two elements ["aWJj", ""]          (below)
  #    Registering ["ibc",""] on Besu yields InvalidPathLength(1,2) and the
  #    client is unrecoverable.
  "$CBDCD" tx ibc client add-counterparty "$CBDC_CLIENT" "$BESU_CLIENT" "aWJj" "" \
    --from "$RELAYER_KEY_NAME" --keyring-backend test --home "$CBDC_HOME" \
    --chain-id "$CBDC_CHAIN" --node "$CBDC_RPC" --gas 400000 --yes >/dev/null 2>&1 \
    || die "add-counterparty failed"
  sleep 6
  "$CBDCD" query ibc client counterparty-info "$CBDC_CLIENT" --node "$CBDC_RPC" >/dev/null 2>&1 \
    || die "add-counterparty did not take"
  ok "counterparty registered: $CBDC_CLIENT -> $BESU_CLIENT"
fi

# ── Processes ─────────────────────────────────────────────────────────────────
mkdir -p "$LEG_DIR/attestor-state"
nohup bin/qbftattestor \
  -cbdc-rpc "$CBDC_RPC" -listen "$ATTESTOR_HTTP" -grpc "$ATTESTOR_GRPC" \
  -client-id "$CBDC_CLIENT" -key "$ATTESTOR_KEY" -cbdc-chain-id "$CBDC_CHAIN" \
  -light-client "$LIGHT_CLIENT" -besu-chain-id "$BESU_CHAIN" \
  -state-dir "$LEG_DIR/attestor-state" > "$LEG_DIR/attestor.log" 2>&1 &
sleep 4
# Probe the socket, do not trust the log. The attestor prints "listening on"
# BEFORE the bind can fail, so a log grep happily reports success while the
# process is dying on an address already in use -- which is precisely how a
# second leg silently attaches itself to the first leg's attestor.
ATTESTOR_ADDR=$(curl -s -m 3 "http://$ATTESTOR_HTTP/address" | grep -oE '0x[a-fA-F0-9]{40}' | head -1)
[ -n "$ATTESTOR_ADDR" ] \
  || { tail -5 "$LEG_DIR/attestor.log"; die "attestor is not answering on $ATTESTOR_HTTP"; }

# Liveness is not enough: something answering this port proves only that SOME
# attestor is there. If the bind failed because another leg already holds the
# port, the probe succeeds against THAT leg -- and this corridor would then relay
# through an attestor keyed for a different light client. Check identity.
EXPECT_ADDR=$(cast wallet address --private-key "0x$ATTESTOR_KEY" 2>/dev/null)
if [ -n "$EXPECT_ADDR" ] && [ "${ATTESTOR_ADDR,,}" != "${EXPECT_ADDR,,}" ]; then
  tail -5 "$LEG_DIR/attestor.log"
  die "$ATTESTOR_HTTP is answering as $ATTESTOR_ADDR, but this leg's key is $EXPECT_ADDR.
  Another leg already holds that port. Give this leg its own ATTESTOR_HTTP /
  ATTESTOR_GRPC / PROOF_API, or it will relay through the wrong attestor."
fi
ok "attestor up, signing as $ATTESTOR_ADDR"

nohup bin/qbftproofapi \
  -listen "$PROOF_API" -besu-rpc "$BESU_RPC" -cbdc-rpc "$CBDC_RPC" \
  -attestor-grpc "$ATTESTOR_GRPC" -attestor-http "http://$ATTESTOR_HTTP" \
  -router "$ROUTER" -cbdc-chain-id "$CBDC_CHAIN" -besu-chain-id "$BESU_CHAIN" \
  -cbdc-client "$CBDC_CLIENT" -besu-client "$BESU_CLIENT" \
  -evm-chain-id "${EVM_CHAIN_ID:-1449999}" -signer "$RELAYER_ADDR" \
  > "$LEG_DIR/proofapi.log" 2>&1 &
sleep 4
# Same reasoning: probe, do not grep. A bind failure here is worse than obvious,
# because the leg would relay through ANOTHER leg's proof api -- built for a
# different chain id and client id, so every proof it returns is for the wrong
# corridor.
grpcurl -plaintext -max-time 3 "$PROOF_API" list >/dev/null 2>&1 \
  || { tail -5 "$LEG_DIR/proofapi.log"; die "proof api is not answering on $PROOF_API"; }
ok "proof api up, signing msgs as $RELAYER_ADDR"

printf '%s\t%s\t%s\n' "$KEY_FP" "$LEG" "$RELAYER_ADDR" >> "$REGISTRY"

cat <<EOF

corridor leg up: $CBDC_CHAIN <-> $BESU_CHAIN
  cbdc client   $CBDC_CLIENT        besu client  $BESU_CLIENT
  attestor      http://$ATTESTOR_HTTP (grpc $ATTESTOR_GRPC)
  proof api     $PROOF_API
  state         $LEG_DIR

Relaying is NOT running. Choose one:
  cosmos/ibc-relayer  the intended component. Needs a hash fed to
                      Relay(tx_hash, chain_id) -- it has no event loop by design.
  relay-watcher.sh    stopgap that watches both chains. Drives recv+ack only;
                      it does NOT build timeouts, so a packet nobody can deliver
                      leaves escrow open until someone drives the timeout by hand.

Senders MUST set encoding "application/x-solidity-abi" and an ABSOLUTE timeout in
unix SECONDS (<=24h). No CLI sets the encoding; a blank one is delivered,
proof-verified, then silently rejected with no voucher minted.
EOF
