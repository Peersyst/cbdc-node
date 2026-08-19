package types

const (
	EventTypeMint    = "cbdc_mint"
	EventTypeBurn    = "cbdc_burn"
	AttributeOwner   = "owner"
	AttributeAddress = "address"
	AttributeAmount  = "amount"

	// EventTypeCorridorPause announces a change to one IBC corridor's pause
	// state. It is emitted at the governance action rather than at enforcement:
	// app/ibc/corridorpause refuses a send by failing the transaction, and a
	// failed transaction's events are discarded, so this is the only reliable
	// pause signal covering both packet directions.
	EventTypeCorridorPause = "cbdc_corridor_pause"
	AttributeClientID      = "client_id"
	AttributePaused        = "paused" // "true" or "false"
)
