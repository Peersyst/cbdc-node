package types

// swap module event types
const (
	EventTypeSetPrice     = "set_price"
	EventTypeSwap         = "swap"
	EventTypePaySwap      = "pay_swap"
	EventTypeCancelSwap   = "cancel_swap"
	EventTypeUpdateParams = "update_params"

	AttributeSender          = "sender"
	AttributeAddress         = "address"
	AttributeFromDenom       = "from_denom"
	AttributeToDenom         = "to_denom"
	AttributePrice           = "price"
	AttributeEscrowed        = "escrowed"
	AttributePaid            = "paid"
	AttributeExchangeAddress = "exchange_address"
)
