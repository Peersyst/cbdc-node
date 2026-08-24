package types

// DONTCOVER

import (
	sdkerrors "cosmossdk.io/errors"
)

// x/swap module sentinel errors
var (
	ErrInvalidDenom  = sdkerrors.Register(ModuleName, 1, "invalid denom")
	ErrSameDenom     = sdkerrors.Register(ModuleName, 2, "from and to denoms must differ")
	ErrInvalidPrice  = sdkerrors.Register(ModuleName, 3, "price must be positive")
	ErrPriceNotFound = sdkerrors.Register(ModuleName, 4, "no price set for denom pair")
	ErrDuplicatePair = sdkerrors.Register(ModuleName, 5, "duplicate denom pair")
	ErrUnauthorized  = sdkerrors.Register(ModuleName, 6, "address must match the signer")
	ErrZeroBalance   = sdkerrors.Register(ModuleName, 9, "address holds no balance in the from denom")
	ErrDustAmount    = sdkerrors.Register(ModuleName, 10, "converted amount rounds down to zero")
	ErrBlockedAddr   = sdkerrors.Register(ModuleName, 11, "address is blocked from receiving funds")
	ErrSendDisabled  = sdkerrors.Register(ModuleName, 12, "transfers are disabled for the denom")

	ErrExchangeAddressUnset   = sdkerrors.Register(ModuleName, 13, "exchange address is not set")
	ErrSwapWithExchange       = sdkerrors.Register(ModuleName, 14, "the exchange address cannot swap with itself")
	ErrInvalidAuthority       = sdkerrors.Register(ModuleName, 15, "invalid authority")
	ErrInvalidExchangeAddress = sdkerrors.Register(ModuleName, 16, "invalid exchange address")

	ErrPendingSwapExists  = sdkerrors.Register(ModuleName, 17, "address already has a swap awaiting payout")
	ErrNoPendingSwap      = sdkerrors.Register(ModuleName, 18, "address has no swap awaiting payout")
	ErrUnauthorizedPayer  = sdkerrors.Register(ModuleName, 19, "only the exchange address may pay out a swap")
	ErrSwapNotSettled     = sdkerrors.Register(ModuleName, 20, "swap is still awaiting payout")
	ErrInsufficientAmount = sdkerrors.Register(ModuleName, 21, "amount exceeds the available balance")
	ErrExchangeLiquidity  = sdkerrors.Register(ModuleName, 22, "exchange address holds too little of the requested denom")
)
