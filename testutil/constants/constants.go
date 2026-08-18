package constants

import (
	testconstants "github.com/cosmos/evm/testutil/constants"
	evmtypes "github.com/cosmos/evm/x/vm/types"
)

const (
	DisplayDenom = "token"
	// BaseDenom defines to the default denomination used in EVM
	BaseDenom = "token"
	// BaseDenomUnit defines the unit of the base denomination
	BaseDenomUnit = 18
)

var (
	LocalnetChainID = testconstants.ChainID{
		ChainID:    "hnl_3402026-1",
		EVMChainID: 3402026,
	}

	ExampleChainCoinInfo = map[testconstants.ChainID]evmtypes.EvmCoinInfo{
		LocalnetChainID: {
			Denom:         BaseDenom,
			ExtendedDenom: BaseDenom,
			DisplayDenom:  DisplayDenom,
			Decimals:      BaseDenomUnit,
		},
	}
)
