package integration

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	sdktypes "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/evm/utils"
	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	ibctesting "github.com/cosmos/ibc-go/v10/testing"
	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	cbdcintegration "github.com/peersyst/cbdc-node/testutil/integration/cbdc/integration"
	"github.com/stretchr/testify/require"
)

// TestIBCV2_HexSenderOnMsgTransfer pins down whether a 0x-form sender works when
// going through MsgTransfer, which is how users and the issuer API actually send.
//
// It matters because the transfer keeper is wired with the EVM address codec
// (app/app.go, SetAddressCodec) which accepts hex, but on the v2 path
// transferV2Packet passes packetData.Sender straight through as the
// MsgSendPacket signer (transfer/keeper/msg_server.go:110), and the channel v2
// msg server parses that strictly as bech32.
func TestIBCV2_HexSenderOnMsgTransfer(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	sender := chainA.SenderAccount.GetAddress()
	hexSender, err := utils.Bech32ToHexAddr(sender.String())
	require.NoError(t, err)
	receiver := chainB.SenderAccount.GetAddress().String()

	amount := sdkmath.NewInt(1000)
	//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
	timeout := uint64(chainA.GetContext().BlockTime().Add(30 * time.Minute).Unix())

	// Control: the same transfer with a bech32 sender must succeed on v2.
	bech32Msg := transfertypes.NewMsgTransfer(
		transfertypes.PortID, path.EndpointA.ClientID,
		sdktypes.NewCoin(app.BaseDenom, amount),
		sender.String(), receiver,
		clienttypes.ZeroHeight(), timeout, "",
	)
	_, err = chainA.SendMsgs(bech32Msg)
	require.NoError(t, err, "bech32 sender must work on the v2 path")

	// Subject: identical transfer, sender expressed as 0x.
	hexMsg := transfertypes.NewMsgTransfer(
		transfertypes.PortID, path.EndpointA.ClientID,
		sdktypes.NewCoin(app.BaseDenom, amount),
		hexSender.Hex(), receiver,
		clienttypes.ZeroHeight(), timeout, "",
	)
	_, hexErr := chainA.SendMsgs(hexMsg)
	t.Logf("hex sender %q -> err = %v", hexSender.Hex(), hexErr)

	require.Error(t, hexErr,
		"a 0x sender must be rejected on the v2 path: transferV2Packet uses it as the "+
			"MsgSendPacket signer, which is parsed strictly as bech32. Senders must be bech32 for v2.")
}
