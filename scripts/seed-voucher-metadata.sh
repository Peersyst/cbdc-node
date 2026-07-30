#!/usr/bin/env bash
# Seed bank denom metadata for an inbound IBC voucher, before the first transfer.
#
# WHY THIS IS A DEPLOY STEP, NOT A FIX-UP
#
# ICS-20 carries only the denom string. Name, symbol and decimals never cross the
# boundary, so an EVM-native asset arrives as its contract address and ibc-go
# synthesises metadata from what little it has:
#
#   display  transfer/<client-id>/0x<address>
#   symbol   0X<ADDRESS>
#   units    [{denom: 0x<address>, exponent: 0}]     <-- decimals collapse to 0
#
# A token with 18 decimals on the spoke therefore renders 777 as
# 777000000000000000000 on cbdc-node, and the erc20 middleware's auto-registered
# precompile inherits it, so MetaMask and every EVM tool are wrong too.
#
# ibc-go's receive path is guarded --
#
#   if !k.BankKeeper.HasDenomMetaData(ctx, voucherDenom) { k.SetDenomMetadata(...) }
#
# -- so metadata that already exists is left alone. Seeding it first wins, and it
# needs no governance message, which matters because x/bank has none:
# MsgSetDenomMetadata does not exist. Post-genesis there is no way to correct this
# without new consensus code.
#
# The voucher denom is deterministic: sha256 of the trace, so it can be computed
# before any packet moves, given the client id and the spoke's token address.
#
# Usage:
#   seed-voucher-metadata.sh <genesis.json> <client-id> <0xtoken> <symbol> <name> <decimals>
#
# Example:
#   seed-voucher-metadata.sh ~/.cbdcd/config/genesis.json \
#     qbftclient-0 0xfE0B7EE21e8298fC68b9Bf5f404e7df7B6671EC2 tCeBM_BRL "Test CeBM BRL" 18
set -euo pipefail

GENESIS="${1:?genesis.json}"
CLIENT_ID="${2:?client id, e.g. qbftclient-0}"
TOKEN="${3:?0x token address on the spoke}"
SYMBOL="${4:?symbol, e.g. tCeBM_BRL}"
NAME="${5:?human name}"
DECIMALS="${6:?decimals on the source chain}"

# solidity-ibc-eureka sets the ICS-20 denom with Strings.toHexString(address),
# which is lowercase. The trace and therefore the hash depend on that exactly.
TOKEN_LC=$(echo "$TOKEN" | tr 'A-Z' 'a-z')
TRACE="transfer/${CLIENT_ID}/${TOKEN_LC}"
HASH=$(printf '%s' "$TRACE" | sha256sum | cut -d' ' -f1 | tr 'a-f' 'A-F')
DENOM="ibc/${HASH}"

echo "trace   $TRACE"
echo "denom   $DENOM"

TMP=$(mktemp)
jq --arg denom "$DENOM" --arg sym "$SYMBOL" --arg name "$NAME" \
   --arg trace "$TRACE" --argjson exp "$DECIMALS" '
  .app_state.bank.denom_metadata += [{
    description: ("Voucher for " + $sym + " received over " + $trace),
    denom_units: [
      { denom: $denom, exponent: 0, aliases: [] },
      { denom: $sym,   exponent: $exp, aliases: [] }
    ],
    base: $denom,
    display: $sym,
    name: $name,
    symbol: $sym,
    uri: "",
    uri_hash: ""
  }]' "$GENESIS" > "$TMP" && mv "$TMP" "$GENESIS"

echo "seeded  display=$SYMBOL symbol=$SYMBOL name=$NAME exponent=$DECIMALS"
