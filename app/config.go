package app

type EVMOptionsFn func(uint64) error

const (
	AccountAddressPrefix = "ethm"
	Bip44CoinType        = 60
	Name                 = "cbdc"
	// BaseDenom defines to the default denomination used in EVM, and is also the
	// ONLY denom x/cbdc will mint or burn (app.go passes it to the keeper, which
	// rejects everything else with ErrInvalidDenom). It is deliberately the
	// Honduran Lempira: the issuer stack issues `ahnl`, so anything else here
	// makes every mint fail inside x/group -- which reports the proposal as
	// ACCEPTED while the inner message failed, so the issuance silently does
	// nothing. The denom is NOT persisted (x/cbdc Params carry only owner,
	// issuance_paused and paused_ibc_clients), so changing it is a binary
	// change, not a migration.
	BaseDenom                  = "ahnl"
	Denom                      = "CBDC"
	DenomDescription           = "CBDC is the digital central bank currency."
	DenomName                  = "CBDC"
	DenomSymbol                = "CBDC"
	NativeErc20ContractAddress = "0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)
