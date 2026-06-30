#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="${ROOT_DIR:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
BIN="${BIN:-$ROOT_DIR/bin/hnld}"
HOME_DIR="${HOME_DIR:-$ROOT_DIR/.hnld}"
CHAIN_ID="${CHAIN_ID:-cbdc_1449999-1}"
KEY_NAME="${KEY_NAME:-alice}"
KEYRING="${KEYRING:-test}"
NODE="${NODE:-tcp://127.0.0.1:26657}"

UPGRADE_NAME="${UPGRADE_NAME:-v0.0.2}"
UPGRADE_INFO="${UPGRADE_INFO:-Local reduce-block-time upgrade test}"
DEPOSIT="${DEPOSIT:-1axrp}"
FEES="${FEES:-0axrp}"
GAS="${GAS:-300000}"
TX_WAIT_SECONDS="${TX_WAIT_SECONDS:-180}"

TITLE="${TITLE:-Upgrade to $UPGRADE_NAME}"
SUMMARY="${SUMMARY:-Schedule $UPGRADE_NAME to run the reduce-block-time handler on the local node.}"

require_cmd() {
	if ! command -v "$1" >/dev/null 2>&1; then
		echo "missing required command: $1" >&2
		exit 1
	fi
}

duration_to_ms() {
	awk -v d="$1" '
		BEGIN {
			if (d ~ /ms$/) {
				sub(/ms$/, "", d)
				print int(d + 0.999)
			} else if (d ~ /s$/) {
				sub(/s$/, "", d)
				print int((d * 1000) + 0.999)
			} else if (d ~ /m$/) {
				sub(/m$/, "", d)
				print int((d * 60000) + 0.999)
			} else {
				print int(d + 0.999)
			}
			exit
		}
	'
}

status_height() {
	"$BIN" status --node "$NODE" --output json |
		jq -r '.sync_info.latest_block_height // .SyncInfo.latest_block_height // empty'
}

wait_for_next_block() {
	local initial_height="$1"
	local height="$initial_height"

	while [[ -z "$height" || "$height" -le "$initial_height" ]]; do
		sleep 1
		height="$(status_height)"
	done

	echo "$height"
}

gov_voting_period() {
	local params

	params="$("$BIN" query gov params --node "$NODE" --output json)"
	jq -r '.params.voting_period // .voting_period // empty' <<<"$params"
}

upgrade_already_applied() {
	local applied

	applied="$("$BIN" query upgrade applied "$UPGRADE_NAME" --node "$NODE" --output json 2>/dev/null || true)"
	jq -e '(.height // "0" | tonumber) > 0' >/dev/null 2>&1 <<<"$applied"
}

timeout_commit() {
	local config="$HOME_DIR/config/config.toml"
	local timeout

	if [[ ! -f "$config" ]]; then
		echo "5s"
		return
	fi

	timeout="$(
		grep -E '^[[:space:]]*timeout_commit[[:space:]]*=' "$config" 2>/dev/null |
			tail -n 1 |
			sed -E 's/.*"([^"]+)".*/\1/' || true
	)"
	echo "${timeout:-5s}"
}

wait_for_tx() {
	local txhash="$1"
	local out="$2"

	for _ in $(seq 1 "$TX_WAIT_SECONDS"); do
		if "$BIN" query tx "$txhash" --node "$NODE" --output json >"$out" 2>/dev/null; then
			local code
			code="$(jq -r '.code // .tx_response.code // 0' "$out")"
			if [[ "$code" != "0" ]]; then
				cat "$out" >&2
				exit 1
			fi
			return
		fi
		sleep 1
	done

	echo "timed out waiting for tx $txhash" >&2
	exit 1
}

extract_proposal_id() {
	jq -r '
		[
			(.events[]?, .tx_response.events[]?)
			| select(.type == "submit_proposal" or .type == "proposal_deposit")
			| .attributes[]?
			| select(.key == "proposal_id")
			| .value
		]
		| last // empty
	' "$1" | tr -d '"'
}

require_cmd jq

if [[ ! -x "$BIN" ]]; then
	echo "hnld binary not found or not executable: $BIN" >&2
	echo "run local-node.sh once, or set BIN=/path/to/hnld" >&2
	exit 1
fi

initial_height="$(status_height)"
if [[ -z "$initial_height" ]]; then
	echo "could not read node height from $NODE" >&2
	exit 1
fi

if upgrade_already_applied; then
	echo "upgrade $UPGRADE_NAME was already applied on this chain; restart local-node.sh or set UPGRADE_NAME" >&2
	exit 1
fi

current_height="$(wait_for_next_block "$initial_height")"

if [[ -z "${UPGRADE_HEIGHT:-}" ]]; then
	voting_period="$(gov_voting_period)"
	commit_timeout="$(timeout_commit)"

	voting_ms="$(duration_to_ms "$voting_period")"
	commit_ms="$(duration_to_ms "$commit_timeout")"
	if [[ "$voting_ms" -le 0 || "$commit_ms" -le 0 ]]; then
		echo "invalid voting_period=$voting_period or timeout_commit=$commit_timeout" >&2
		exit 1
	fi
	voting_blocks=$(((voting_ms + commit_ms - 1) / commit_ms))

	# Proposal tx should land in the next block. x/gov executes after voting
	# end, and x/upgrade applies safely when the handler is due now or next block.
	UPGRADE_HEIGHT=$((current_height + 1 + voting_blocks + 1))
fi

common_args=(
	--home "$HOME_DIR"
	--chain-id "$CHAIN_ID"
	--keyring-backend "$KEYRING"
	--node "$NODE"
	--output json
)

tx_args=(
	"${common_args[@]}"
	--from "$KEY_NAME"
	--fees "$FEES"
	--gas "$GAS"
	--broadcast-mode sync
	--yes
)

submit_out="$(mktemp)"
submit_tx_out="$(mktemp)"
vote_out="$(mktemp)"
vote_tx_out="$(mktemp)"
trap 'rm -f "$submit_out" "$submit_tx_out" "$vote_out" "$vote_tx_out"' EXIT

echo "Submitting $UPGRADE_NAME upgrade proposal for height $UPGRADE_HEIGHT..."
"$BIN" tx upgrade software-upgrade "$UPGRADE_NAME" \
	--upgrade-height "$UPGRADE_HEIGHT" \
	--upgrade-info "$UPGRADE_INFO" \
	--title "$TITLE" \
	--summary "$SUMMARY" \
	--deposit "$DEPOSIT" \
	--no-validate \
	"${tx_args[@]}" | tee "$submit_out"

submit_code="$(jq -r '.code // 0' "$submit_out")"
if [[ "$submit_code" != "0" ]]; then
	exit 1
fi

submit_hash="$(jq -r '.txhash // empty' "$submit_out")"
if [[ -z "$submit_hash" ]]; then
	echo "could not extract submit tx hash" >&2
	exit 1
fi

wait_for_tx "$submit_hash" "$submit_tx_out"
proposal_id="$(extract_proposal_id "$submit_tx_out")"
if [[ -z "$proposal_id" ]]; then
	echo "could not extract proposal_id from submit tx events" >&2
	cat "$submit_tx_out" >&2
	exit 1
fi

echo "Voting yes on proposal $proposal_id..."
"$BIN" tx gov vote "$proposal_id" yes "${tx_args[@]}" | tee "$vote_out"

vote_code="$(jq -r '.code // 0' "$vote_out")"
if [[ "$vote_code" != "0" ]]; then
	exit 1
fi

vote_hash="$(jq -r '.txhash // empty' "$vote_out")"
if [[ -n "$vote_hash" ]]; then
	wait_for_tx "$vote_hash" "$vote_tx_out"
fi

echo "Submitted proposal $proposal_id and voted yes."
echo "Upgrade height: $UPGRADE_HEIGHT"
