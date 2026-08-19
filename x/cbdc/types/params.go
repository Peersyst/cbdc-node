package types

import (
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"
	paramtypes "github.com/cosmos/cosmos-sdk/x/params/types"
)

var _ paramtypes.ParamSet = (*Params)(nil)

// Param store keys.
var (
	// KeyOwner is the param store key for the mint/burn owner address.
	KeyOwner = []byte("Owner")
	// KeyIssuancePaused is the param store key for the issuance pause switch.
	KeyIssuancePaused = []byte("IssuancePaused")
	// KeyPausedIBCClients is the param store key for the per-corridor IBC pause.
	KeyPausedIBCClients = []byte("PausedIbcClients")
)

// ParamKeyTable the param key table for launch module
func ParamKeyTable() paramtypes.KeyTable {
	return paramtypes.NewKeyTable().RegisterParamSet(&Params{})
}

// NewParams creates a new Params instance. pausedIBCClients may be nil, which
// pauses no corridor.
func NewParams(owner string, issuancePaused bool, pausedIBCClients ...string) Params {
	return Params{Owner: owner, IssuancePaused: issuancePaused, PausedIbcClients: pausedIBCClients}
}

// DefaultParams returns a default set of parameters. The owner is intentionally
// empty (and therefore invalid): each chain must set a mint/burn owner in
// genesis, otherwise InitChain fails rather than booting with no minter.
func DefaultParams() Params {
	return NewParams("", false)
}

// ParamSetPairs get the params.ParamSet
func (p *Params) ParamSetPairs() paramtypes.ParamSetPairs {
	return paramtypes.ParamSetPairs{
		paramtypes.NewParamSetPair(KeyOwner, &p.Owner, validateOwner),
		paramtypes.NewParamSetPair(KeyIssuancePaused, &p.IssuancePaused, validateIssuancePaused),
		paramtypes.NewParamSetPair(KeyPausedIBCClients, &p.PausedIbcClients, validatePausedIBCClients),
	}
}

// Validate validates the set of params
func (p *Params) Validate() error {
	if err := validateOwner(p.Owner); err != nil {
		return err
	}
	if err := validateIssuancePaused(p.IssuancePaused); err != nil {
		return err
	}
	return validatePausedIBCClients(p.PausedIbcClients)
}

// IsIBCClientPaused reports whether transfers on clientID are halted.
func (p Params) IsIBCClientPaused(clientID string) bool {
	return slices.Contains(p.PausedIbcClients, clientID)
}

// validateOwner requires a non-empty, well-formed bech32 address. The owner is
// the mint/burn signer, so an unset owner is rejected: a genesis that forgets to
// set it fails InitChain instead of silently coming up with no minter.
func validateOwner(i interface{}) error {
	owner, ok := i.(string)
	if !ok {
		return ErrInvalidOwner.Wrapf("invalid parameter type: %T", i)
	}
	if owner == "" {
		return ErrInvalidOwner.Wrap("owner must not be empty")
	}
	if _, err := sdk.AccAddressFromBech32(owner); err != nil {
		return ErrInvalidOwner.Wrapf("invalid owner address (%s): %s", owner, err)
	}
	return nil
}

// validateIssuancePaused only checks the param is a bool; both values are valid.
func validateIssuancePaused(i interface{}) error {
	if _, ok := i.(bool); !ok {
		return fmt.Errorf("invalid parameter type: %T", i)
	}
	return nil
}

// validatePausedIBCClients rejects empty and duplicate entries. Neither is
// meaningful, and both would make a governance proposal read as doing something
// it does not do.
func validatePausedIBCClients(i interface{}) error {
	clients, ok := i.([]string)
	if !ok {
		return fmt.Errorf("invalid parameter type: %T", i)
	}
	seen := make(map[string]struct{}, len(clients))
	for idx, c := range clients {
		if c == "" {
			return fmt.Errorf("paused_ibc_clients[%d] must not be empty", idx)
		}
		if _, dup := seen[c]; dup {
			return fmt.Errorf("paused_ibc_clients contains %q twice", c)
		}
		seen[c] = struct{}{}
	}
	return nil
}
