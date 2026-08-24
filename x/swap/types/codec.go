package types

import (
	"github.com/cosmos/cosmos-sdk/codec"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/msgservice"
)

func RegisterCodec(cdc *codec.LegacyAmino) {
	cdc.RegisterConcrete(&MsgSetPrice{}, "swap/SetPrice", nil)
	cdc.RegisterConcrete(&MsgSwap{}, "swap/Swap", nil)
	cdc.RegisterConcrete(&MsgUpdateParams{}, "swap/UpdateParams", nil)
	cdc.RegisterConcrete(&MsgPaySwap{}, "swap/PaySwap", nil)
	cdc.RegisterConcrete(&MsgCancelSwap{}, "swap/CancelSwap", nil)
	cdc.RegisterConcrete(&MsgAssertSwapSettled{}, "swap/AssertSwapSettled", nil)
}

func RegisterInterfaces(registry cdctypes.InterfaceRegistry) {
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgSetPrice{},
	)
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgSwap{},
	)
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgUpdateParams{},
	)
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgPaySwap{},
		&MsgCancelSwap{},
		&MsgAssertSwapSettled{},
	)

	msgservice.RegisterMsgServiceDesc(registry, &_Msg_serviceDesc)
}

var (
	Amino     = codec.NewLegacyAmino()
	ModuleCdc = codec.NewProtoCodec(cdctypes.NewInterfaceRegistry())
)
