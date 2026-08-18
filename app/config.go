package app

type EVMOptionsFn func(uint64) error

const (
	AccountAddressPrefix = "hn"
	Bip44CoinType        = 60
	Name                 = "hnl"
	// BaseDenom defines to the default denomination used in EVM, and is also the
	// ONLY denom x/cbdc will mint or burn (app.go passes it to the keeper, which
	// rejects everything else with ErrInvalidDenom). It must match the denom the
	// issuer stack issues: a mismatch makes every mint fail inside x/group --
	// which reports the proposal as ACCEPTED while the inner message failed, so
	// the issuance silently does nothing. The denom is NOT persisted (x/cbdc
	// Params carry only owner, issuance_paused and paused_ibc_clients), so
	// changing it is a binary change, not a migration.
	BaseDenom                  = "mhnl"
	Denom                      = "hnl"
	DenomDescription           = "Lempira digital. La divisa nativa de la red CBDC de Honduras."
	DenomName                  = "HNL"
	DenomSymbol                = "HNL"
	NativeErc20ContractAddress = "0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)
