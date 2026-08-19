#!/usr/bin/env bash
# Derives the corridor's environment from the few values that are genuinely
# inputs. SOURCE it, do not execute it:
#
#   source scripts/corridor/corridor-env.sh
#
# WHY DERIVE RATHER THAN LIST
#
# The previous env file asked for eighteen values. Most were not inputs at all --
# they were facts already recorded on a chain or in a keyring, retyped by hand.
# Two of them are documented footguns *because* they are hand-entered:
#
#   EVM_CHAIN_ID  wrong => qbftinit encodes transactions for the wrong chain,
#                 and its default (1449999) is wrong for every deployment but
#                 the original devnet. It is literally a substring of CBDC_CHAIN.
#   BESU_CHAIN    wrong => the proof api and relayer disagree about which chain
#                 they are relaying. It is one eth_chainId call away.
#
# A value that can be read from the system it describes should be read from it.
# Anything still set by hand below is a real decision.
#
# Everything is re-derived on every source, so after `forge script` prints the
# router you set ROUTER and source again -- the three contract addresses and both
# signer addresses follow from it.

# Sourced, so never `exit` -- that would kill the caller's shell.
__ce_fail() { echo "corridor-env: $*" >&2; return 1; }

# ── Inputs: the only things that are genuinely decisions ─────────────────────
# Where signing material lives. Deliberately OUTSIDE the worktree: a key inside
# the checkout is one `git add -A` away from a push, and .gitignore only protects
# the filenames someone remembered to enumerate -- which is exactly how
# relayer-keys.scenb.json.bak-20260818 ended up unignored.
CORRIDOR_SECRETS="${CORRIDOR_SECRETS:-$HOME/.config/cbdc-corridor}"

# Chain identity. The default is DEC-47's id, which the RUNNING pilot rig was
# genesised on. DEC-67 supersedes it with hnl_3402026-1 (EVM 3402026) for the
# NEXT genesis, not for live state -- so set this only against a chain actually
# genesised on that id. EVM_CHAIN_ID is derived from it below; do not set both.
CBDC_CHAIN="${CBDC_CHAIN:-cbdc-honduras_5040000-1}"
CBDC_RPC="${CBDC_RPC:-http://127.0.0.1:26657}"
BESU_RPC="${BESU_RPC:-http://127.0.0.1:8845}"
RELAYER_KEY_NAME="${RELAYER_KEY_NAME:-relayer-scenb}"
CBDC_CLIENT="${CBDC_CLIENT:-qbftclient-0}"
BESU_CLIENT="${BESU_CLIENT:-client-0}"
ROUTER="${ROUTER:-}"                                   # auto-derived from the forge broadcast
# Pinned by digest: the image carries no revision label, so a moved tag is
# undetectable -- and :latest is currently ahead of the newest release tag,
# carrying a cosmos receipt fix that v1.1.0-rc.0 does not have.
ATTESTOR_IMAGE="${ATTESTOR_IMAGE:-ghcr.io/cosmos/ibc-attestor@sha256:eb582319b789802e7bd352988fcb6d5dc393218fb546c302ac815600f7eeb7ed}"

CORRIDOR_HOME="${CORRIDOR_HOME:-$PWD}"
CBDC_HOME="${CBDC_HOME:-$CORRIDOR_HOME/.hnld-honduras}"
HNLD="${HNLD:-$CORRIDOR_HOME/bin/hnld}"

# ── Derived: EVM chain id lives inside the cosmos chain id ───────────────────
# Format is <name>_<evm-id>-<epoch>. Deriving it is what makes the 1449999
# default impossible to inherit by accident.
__ce_evm=$(printf '%s' "$CBDC_CHAIN" | sed -nE 's/.*_([0-9]+)-[0-9]+$/\1/p')
[ -n "$__ce_evm" ] || __ce_fail "cannot read an EVM chain id out of CBDC_CHAIN='$CBDC_CHAIN' (expected <name>_<evmid>-<epoch>)"
if [ -n "${EVM_CHAIN_ID:-}" ] && [ "$EVM_CHAIN_ID" != "$__ce_evm" ]; then
  __ce_fail "EVM_CHAIN_ID is set to $EVM_CHAIN_ID but CBDC_CHAIN implies $__ce_evm -- refusing to guess which is right"
else
  EVM_CHAIN_ID="$__ce_evm"
fi

# ── Derived: Besu chain id, from the node itself ─────────────────────────────
__ce_besu=$(curl -s -m 5 -X POST -H 'content-type: application/json' \
  --data '{"jsonrpc":"2.0","method":"eth_chainId","params":[],"id":1}' "$BESU_RPC" 2>/dev/null \
  | sed -nE 's/.*"result":"0x([0-9a-fA-F]+)".*/\1/p')
if [ -n "$__ce_besu" ]; then
  __ce_besu=$((16#$__ce_besu))
  if [ -n "${BESU_CHAIN:-}" ] && [ "$BESU_CHAIN" != "$__ce_besu" ]; then
    __ce_fail "BESU_CHAIN is set to $BESU_CHAIN but $BESU_RPC reports $__ce_besu"
  else
    BESU_CHAIN="$__ce_besu"
  fi
else
  BESU_CHAIN="${BESU_CHAIN:-}"   # Besu not up yet; phase B fills this in
fi

# ── The router: pinned per leg, discovered only once ─────────────────────────
# 🔴 A broadcast file on disk is NOT evidence of what this leg is running. The
# two come apart in both directions: the checkout that deployed a live corridor
# is a build artefact people delete, and a later test deploy from a different
# checkout leaves a broadcast that is perfectly valid and belongs to a different
# contract set. Discovering the router afresh on every source therefore lets an
# unrelated deploy silently re-point a live corridor -- observed, not theorised.
#
# So the leg's router is PINNED the first time it resolves, and a discovery that
# disagrees with the pin is refused rather than applied. Same discipline as the
# attestor's genesis marker: durable identity beats whatever is lying around.
__ce_pin="${LEG_DIR:-$CORRIDOR_HOME/.corridor/${BESU_CHAIN:-x}-$BESU_CLIENT}/router"
__ce_pinned=""
[ -r "$__ce_pin" ] && __ce_pinned=$(tr -d '[:space:]' < "$__ce_pin")

if [ -z "$ROUTER" ] && [ -n "$__ce_pinned" ]; then
  ROUTER="$__ce_pinned"
elif [ -z "$ROUTER" ] && [ -x "$CORRIDOR_HOME/scripts/corridor/router-from-broadcast.sh" ]; then
  __ce_r=$(BESU_RPC="$BESU_RPC" BESU_CHAIN="${BESU_CHAIN:-}" BESU_CLIENT="$BESU_CLIENT" \
           "$CORRIDOR_HOME/scripts/corridor/router-from-broadcast.sh" -q 2>/dev/null)
  case "$__ce_r" in 0x*) ROUTER="$__ce_r" ;; esac
fi

if [ -n "$ROUTER" ] && [ -n "$__ce_pinned" ] \
   && [ "$(printf '%s' "$ROUTER" | tr 'A-F' 'a-f')" != "$(printf '%s' "$__ce_pinned" | tr 'A-F' 'a-f')" ]; then
  __ce_fail "ROUTER is $ROUTER but this leg is pinned to $__ce_pinned ($__ce_pin).
  Two different corridors. If you really are re-pointing this leg, delete the pin
  deliberately -- silently switching would send packets into the wrong contract set."
  ROUTER="$__ce_pinned"
elif [ -n "$ROUTER" ] && [ -z "$__ce_pinned" ] && [ -d "$(dirname "$__ce_pin")" ]; then
  printf '%s\n' "$ROUTER" > "$__ce_pin" 2>/dev/null
fi

# ── Derived: the contract set, all of it, from the router ────────────────────
# getIBCApp("transfer") and getClient(<besu client>) are the registry the router
# already keeps. Recording those addresses separately would only create a second
# copy that can disagree with the chain.
if [ -n "$ROUTER" ] && command -v cast >/dev/null 2>&1; then
  TRANSFER=$(cast call "$ROUTER" "getIBCApp(string)(address)" transfer --rpc-url "$BESU_RPC" 2>/dev/null | tr -d '[:space:]')
  LIGHT_CLIENT=$(cast call "$ROUTER" "getClient(string)(address)" "$BESU_CLIENT" --rpc-url "$BESU_RPC" 2>/dev/null | tr -d '[:space:]')
  case "$TRANSFER"     in 0x0000000000000000000000000000000000000000|"") TRANSFER="";     esac
  case "$LIGHT_CLIENT" in 0x0000000000000000000000000000000000000000|"") LIGHT_CLIENT=""; esac
fi

# ── Derived: signer addresses ────────────────────────────────────────────────
RELAYER_ADDR=$("$HNLD" keys show "$RELAYER_KEY_NAME" -a \
  --keyring-backend test --home "$CBDC_HOME" 2>/dev/null || true)

KEYSTORE="${KEYSTORE:-$CORRIDOR_SECRETS/attestor-keystore.scenb}"
KEYSTORE_PASSWORD_FILE="${KEYSTORE_PASSWORD_FILE:-$KEYSTORE.pass}"
if [ -r "$KEYSTORE" ] && command -v jq >/dev/null 2>&1; then
  # Web3 v3 keystores record the address unprefixed and lowercase.
  __ce_att=$(jq -r '.address // empty' "$KEYSTORE" 2>/dev/null)
  [ -n "$__ce_att" ] && ATTESTOR_ADDR="0x$__ce_att"
fi
ATTESTOR_ADDR="${ATTESTOR_ADDR:-}"

# ── Derived: paths and ports ─────────────────────────────────────────────────
LEG_DIR="${LEG_DIR:-$CORRIDOR_HOME/.corridor/$BESU_CHAIN-$BESU_CLIENT}"
STATE_DIR="${STATE_DIR:-$LEG_DIR/attestor-state}"
ATTESTOR_GRPC="${ATTESTOR_GRPC:-127.0.0.1:8093}"
PROOF_API="${PROOF_API:-127.0.0.1:8888}"

export CBDC_CHAIN CBDC_RPC CBDC_HOME HNLD EVM_CHAIN_ID \
       BESU_RPC BESU_CHAIN CBDC_CLIENT BESU_CLIENT \
       ROUTER TRANSFER LIGHT_CLIENT \
       RELAYER_KEY_NAME RELAYER_ADDR \
       ATTESTOR_IMAGE ATTESTOR_ADDR ATTESTOR_GRPC KEYSTORE KEYSTORE_PASSWORD_FILE \
       CORRIDOR_HOME CORRIDOR_SECRETS LEG_DIR STATE_DIR PROOF_API

# ── Report, marking what is still missing and which step supplies it ─────────
__ce_row() { printf '  %-16s %s\n' "$1" "${2:-— (set by $3)}"; }
echo "corridor-env: $CBDC_CHAIN  <->  besu ${BESU_CHAIN:-?}"
__ce_row CBDC_CLIENT   "$CBDC_CLIENT"
__ce_row BESU_CLIENT   "$BESU_CLIENT"
__ce_row EVM_CHAIN_ID  "$EVM_CHAIN_ID"
__ce_row RELAYER_ADDR  "$RELAYER_ADDR"  "B4: keys add"
__ce_row ATTESTOR_ADDR "$ATTESTOR_ADDR" "C0: keystore"
__ce_row ROUTER        "$ROUTER"        "C2: forge script (auto-read from its broadcast)"
__ce_row TRANSFER      "$TRANSFER"      "C2, via ROUTER"
__ce_row LIGHT_CLIENT  "$LIGHT_CLIENT"  "C2, via ROUTER"
__ce_row SECRETS       "$CORRIDOR_SECRETS"
unset __ce_evm __ce_besu __ce_att __ce_r __ce_pin __ce_pinned
