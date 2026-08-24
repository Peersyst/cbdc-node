package types

import (
	errorsmod "cosmossdk.io/errors"
)

// DefaultGenesis returns the default genesis state
func DefaultGenesis() *GenesisState {
	return &GenesisState{
		Prices:       []Price{},
		Params:       DefaultParams(),
		PendingSwaps: []PendingSwap{},
	}
}

// Validate performs basic genesis state validation returning an error upon any
// failure.
func (gs GenesisState) Validate() error {
	seen := make(map[string]struct{}, len(gs.Prices))
	for _, p := range gs.Prices {
		if err := p.Validate(); err != nil {
			return err
		}
		// Keyed on the unordered pair: a pair is quoted once and the reverse is
		// derived, so the same two denoms in the opposite order is the same entry.
		key := string(PairKey(p.FromDenom, p.ToDenom))
		if _, ok := seen[key]; ok {
			return errorsmod.Wrapf(ErrDuplicatePair, "%s -> %s", p.FromDenom, p.ToDenom)
		}
		seen[key] = struct{}{}
	}
	return gs.Params.Validate()
}
