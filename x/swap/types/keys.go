package types

const (
	// ModuleName defines the module name
	ModuleName = "swap"

	// StoreKey defines the primary module store key
	StoreKey = ModuleName

	// RouterKey defines the module's message routing key
	RouterKey = ModuleName
)

// PriceKeyPrefix prefixes every stored Price.
var PriceKeyPrefix = []byte{0x01}

// ParamsKey is the store key for the module's parameter set.
var ParamsKey = []byte{0x02}

// PendingSwapKeyPrefix prefixes every escrowed-but-unpaid swap, keyed by the
// address that owns the escrow. One per address, so a second swap from the same
// account while one is outstanding is refused rather than silently queued.
var PendingSwapKeyPrefix = []byte{0x03}

// PriceKey builds an order-sensitive key for a denom pair. Prices are stored
// under PairKey; this is its building block, and addresses the v1 layout that
// Migrator.Migrate1to2 reads.
//
// The length of fromDenom is written first so pairs cannot collide: without it
// ("ab", "cd") and ("abc", "d") would produce the same key. One byte suffices —
// sdk.ValidateDenom caps denoms at 128 chars.
func PriceKey(fromDenom, toDenom string) []byte {
	key := make([]byte, 0, 1+len(fromDenom)+len(toDenom))
	key = append(key, byte(len(fromDenom)))
	key = append(key, fromDenom...)
	key = append(key, toDenom...)
	return key
}

// PairKey is the store key for a denom pair, identical for both orderings. That
// is what makes one rate per pair structural: a second entry for the same two
// denoms is unrepresentable. The quoted direction lives in the stored Price.
func PairKey(fromDenom, toDenom string) []byte {
	if fromDenom > toDenom {
		fromDenom, toDenom = toDenom, fromDenom
	}
	return PriceKey(fromDenom, toDenom)
}
