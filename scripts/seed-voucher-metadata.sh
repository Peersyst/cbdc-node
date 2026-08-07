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
# WHICH CLIENT ID -- THE DESTINATION'S, NOT THE SENDER'S
#
# <client-id> must be the client on THIS chain that tracks the source chain, not
# the client the sender passes to `tx ibc-transfer transfer`. ICS-20 prefixes the
# denom with the destination-side client, so seeding the sender's id produces
# metadata for a denom that never arrives -- and because ibc-go only synthesises
# metadata when none exists, that mistake cannot be corrected after the first
# packet. Verified on a live v2 transfer: a send over client 07-tendermint-1
# (source -> destination) landed as transfer/07-tendermint-0/<denom>, where
# 07-tendermint-0 is the destination's client back to the source.
#
# Usage:
#   seed-voucher-metadata.sh <genesis.json> <client-id> <0xtoken> <symbol> <name> <decimals> [display]
#
# <display> is optional and defaults to <symbol>. Pass it when the display unit
# should differ from the ticker -- e.g. symbol BRL with display brasil/BRL. A '/'
# is legal in a denom (SDK allows [a-zA-Z][a-zA-Z0-9/:._-]{2,127}) but makes an
# awkward ERC20 symbol(), which is the reason the two are separable at all.
#
# Example:
#   seed-voucher-metadata.sh ~/.cbdcd/config/genesis.json \
#     qbftclient-0 0xfE0B7EE21e8298fC68b9Bf5f404e7df7B6671EC2 tCeBM_BRL "Test CeBM BRL" 18
set -euo pipefail

GENESIS="${1:?genesis.json}"
CLIENT_ID="${2:?client id on THIS chain tracking the source, e.g. qbftclient-0}"
TOKEN="${3:?0x token address on the spoke}"
SYMBOL="${4:?symbol, e.g. tCeBM_BRL}"
NAME="${5:?human name}"
DECIMALS="${6:?decimals on the source chain}"
DISPLAY="${7:-$SYMBOL}"

# solidity-ibc-eureka sets the ICS-20 denom with Strings.toHexString(address),
# which is lowercase. The trace and therefore the hash depend on that exactly.
TOKEN_LC=$(echo "$TOKEN" | tr 'A-Z' 'a-z')
TRACE="transfer/${CLIENT_ID}/${TOKEN_LC}"
HASH=$(printf '%s' "$TRACE" | sha256sum | cut -d' ' -f1 | tr 'a-f' 'A-F')
DENOM="ibc/${HASH}"

echo "trace   $TRACE"
echo "denom   $DENOM"

TMP=$(mktemp)
# x/bank requires `display` to name one of the denom_units, so the display unit
# carries $disp; `symbol` is the ticker and stays independent of it.
jq --arg denom "$DENOM" --arg sym "$SYMBOL" --arg disp "$DISPLAY" --arg name "$NAME" \
   --arg trace "$TRACE" --argjson exp "$DECIMALS" '
  .app_state.bank.denom_metadata += [{
    description: ("Voucher for " + $sym + " received over " + $trace),
    denom_units: [
      { denom: $denom, exponent: 0, aliases: [] },
      { denom: $disp,  exponent: $exp, aliases: [] }
    ],
    base: $denom,
    display: $disp,
    name: $name,
    symbol: $sym,
    uri: "",
    uri_hash: ""
  }]' "$GENESIS" > "$TMP" && mv "$TMP" "$GENESIS"

echo "seeded  display=$DISPLAY symbol=$SYMBOL name=$NAME exponent=$DECIMALS"
