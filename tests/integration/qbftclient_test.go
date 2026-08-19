package integration

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	commitmenttypesv2 "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types/v2"
	host "github.com/cosmos/ibc-go/v10/modules/core/24-host"
	"github.com/cosmos/ibc-go/v10/modules/core/exported"

	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	cbdcintegration "github.com/peersyst/cbdc-node/testutil/integration/cbdc/integration"
	qbfttestutil "github.com/peersyst/cbdc-node/x/qbftclient/testutil"
	qbfttypes "github.com/peersyst/cbdc-node/x/qbftclient/types"
)

const (
	qbftChainID        = 1338
	qbftTrustingPeriod = uint64(14 * 24 * 60 * 60) // DEC-8
	qbftClockDrift     = uint64(10)
)

var qbftContract = common.HexToAddress("0x00000000000000000000000000000000cafebabe")

// TestQBFTClient_Lifecycle drives create → update → membership → misbehavior →
// recover through the real ClientKeeper.
//
// The unit tests prove the verification logic; this proves the adapter: that the
// protos round-trip through the app codec, that the client route resolves, and that
// the store keys line up.
func TestQBFTClient_Lifecycle(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 1)
	chain := chains[0]
	a := chain.App.(*app.App)
	cdc := a.AppCodec()
	k := a.GetIBCKeeper().ClientKeeper

	keys := qbfttestutil.Keys(t, 4)

	// A packet commitment sitting in the counterparty's IBC contract, at the slot
	// solidity-ibc-eureka would use.
	const counterpartyClientID = "qbft-0"
	const sequence = 1
	commitment := common.HexToHash("0x00bbccddeeff00112233445566778899aabbccddeeff00112233445566778899")
	slot := qbfttypes.PacketCommitmentSlot(counterpartyClientID, sequence)
	state := qbfttestutil.NewState(t, qbftContract, map[common.Hash][]byte{slot: commitment.Bytes()})

	ctx := chain.GetContext()
	//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
	now := uint64(ctx.BlockTime().Unix())

	genesis := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{
		Height: 100, Time: now - 4, Seals: 3, StateRoot: state.Root,
	})
	genesisConsensus, err := qbfttypes.NewConsensusState(genesis)
	require.NoError(t, err)

	clientState := &qbfttypes.ClientState{
		ChainId:            qbftChainID,
		TrustingPeriod:     qbftTrustingPeriod,
		MaxClockDrift:      qbftClockDrift,
		LatestHeight:       100,
		IbcContractAddress: qbftContract.Bytes(),
	}

	clientStateBz, err := cdc.Marshal(clientState)
	require.NoError(t, err)
	consensusStateBz, err := cdc.Marshal(genesisConsensus)
	require.NoError(t, err)

	clientID, err := k.CreateClient(ctx, qbfttypes.ClientType, clientStateBz, consensusStateBz)
	require.NoError(t, err, "creating a QBFT client must succeed")
	require.Equal(t, "qbftclient-0", clientID, "client id is <type>-<sequence>")

	// Regression guard. IBC v2 carries client ids where v1 carried channel ids, so
	// a packet's source and destination ids are validated with
	// ChannelIdentifierValidator -- minimum eight characters. CreateClient does not
	// apply it, so a too-short ClientType yields clients that are created happily
	// and then reject every MsgRecvPacket with "invalid destination ID". The id is
	// baked into the counterparty registration on both sides and, under DEC-5, into
	// the escrow address and voucher denom, so it cannot be corrected in place.
	require.NoError(t, host.ChannelIdentifierValidator(clientID),
		"a client id must be usable as a v2 packet destination, or no packet can ever be received")

	// The route registered in app.go must resolve, and the client must be usable.
	require.Equal(t, exported.Active, k.GetClientStatus(ctx, clientID))

	t.Run("membership proof at the genesis height", func(t *testing.T) {
		proof, err := cdc.Marshal(&qbfttypes.StorageProof{
			AccountProof: state.AccountProof,
			StorageProof: state.StorageProof(t, slot),
		})
		require.NoError(t, err)

		path := commitmenttypesv2.NewMerklePath(qbfttypes.PacketCommitmentPath(counterpartyClientID, sequence))

		require.NoError(t,
			k.VerifyMembership(ctx, clientID, clienttypes.NewHeight(0, 100), 0, 0, proof, path, commitment.Bytes()),
			"the commitment must verify against the genesis state root")

		// The same proof must not verify a different value.
		require.Error(t,
			k.VerifyMembership(ctx, clientID, clienttypes.NewHeight(0, 100), 0, 0, proof, path, common.HexToHash("0x01").Bytes()),
			"a wrong value must not verify")
	})

	t.Run("non-membership at an unused sequence", func(t *testing.T) {
		absentSlot := qbfttypes.PacketCommitmentSlot(counterpartyClientID, 99)
		proof, err := cdc.Marshal(&qbfttypes.StorageProof{
			AccountProof: state.AccountProof,
			StorageProof: state.StorageProof(t, absentSlot),
		})
		require.NoError(t, err)

		path := commitmenttypesv2.NewMerklePath(qbfttypes.PacketCommitmentPath(counterpartyClientID, 99))

		require.NoError(t,
			k.VerifyNonMembership(ctx, clientID, clienttypes.NewHeight(0, 100), 0, 0, proof, path),
			"an unwritten slot must prove absent")
	})

	t.Run("update advances the client", func(t *testing.T) {
		next := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{
			Height: 101, Time: now - 2, Seals: 3, StateRoot: state.Root,
		})
		msg := &qbfttypes.Header{RlpHeader: qbfttestutil.RLP(t, next)}

		require.NoError(t, k.UpdateClient(ctx, clientID, msg), "a validly sealed header must be accepted")

		require.Equal(t, clienttypes.NewHeight(0, 101), k.GetClientLatestHeight(ctx, clientID),
			"the client must advance to the new height")
	})

	t.Run("a header sealed by strangers is rejected", func(t *testing.T) {
		strangers := qbfttestutil.Keys(t, 4)
		bad := qbfttestutil.SealedHeader(t, strangers, qbfttestutil.HeaderOpts{
			Height: 102, Time: now - 1, Seals: 3, StateRoot: state.Root,
		})
		msg := &qbfttypes.Header{RlpHeader: qbfttestutil.RLP(t, bad)}

		require.Error(t, k.UpdateClient(ctx, clientID, msg),
			"a header from outside the validator set must not update the client")
	})

	t.Run("misbehavior freezes the client", func(t *testing.T) {
		// Two headers at one height, both properly sealed, different block times —
		// so different block hashes. QBFT is instantly final, so this is equivocation.
		h1 := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{
			Height: 102, Time: now, Seals: 3, StateRoot: state.Root,
		})
		h2 := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{
			Height: 102, Time: now + 1, Seals: 3, StateRoot: state.Root,
		})

		msg := &qbfttypes.Misbehaviour{
			Header_1: qbfttestutil.RLP(t, h1),
			Header_2: qbfttestutil.RLP(t, h2),
		}

		require.NoError(t, k.UpdateClient(ctx, clientID, msg), "valid misbehavior must be accepted")
		require.Equal(t, exported.Frozen, k.GetClientStatus(ctx, clientID),
			"equivocation must freeze the client")
	})

	t.Run("a frozen client refuses proofs", func(t *testing.T) {
		proof, err := cdc.Marshal(&qbfttypes.StorageProof{
			AccountProof: state.AccountProof,
			StorageProof: state.StorageProof(t, slot),
		})
		require.NoError(t, err)

		path := commitmenttypesv2.NewMerklePath(qbfttypes.PacketCommitmentPath(counterpartyClientID, sequence))

		require.Error(t,
			k.VerifyMembership(ctx, clientID, clienttypes.NewHeight(0, 100), 0, 0, proof, path, commitment.Bytes()),
			"a frozen client must not serve membership proofs")
	})
}

// TestQBFTClient_RejectsMismatchedSubstitute pins the check that makes recovery
// safe: a substitute describing a different counterparty must be refused, or
// governance recovery could repoint a live corridor at another chain while the
// escrow address and voucher denom stay the same.
func TestQBFTClient_RejectsMismatchedSubstitute(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 1)
	chain := chains[0]
	a := chain.App.(*app.App)
	cdc := a.AppCodec()
	k := a.GetIBCKeeper().ClientKeeper
	ctx := chain.GetContext()
	//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
	now := uint64(ctx.BlockTime().Unix())

	keys := qbfttestutil.Keys(t, 4)
	state := qbfttestutil.NewState(t, qbftContract, map[common.Hash][]byte{})

	create := func(chainID uint64, contract common.Address, height uint64) string {
		t.Helper()
		header := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{
			Height: height, Time: now - 4, Seals: 3, StateRoot: state.Root,
		})
		consensus, err := qbfttypes.NewConsensusState(header)
		require.NoError(t, err)

		csBz, err := cdc.Marshal(&qbfttypes.ClientState{
			ChainId:            chainID,
			TrustingPeriod:     qbftTrustingPeriod,
			MaxClockDrift:      qbftClockDrift,
			LatestHeight:       height,
			IbcContractAddress: contract.Bytes(),
		})
		require.NoError(t, err)
		consBz, err := cdc.Marshal(consensus)
		require.NoError(t, err)

		id, err := k.CreateClient(ctx, qbfttypes.ClientType, csBz, consBz)
		require.NoError(t, err)
		return id
	}

	subject := create(qbftChainID, qbftContract, 100)
	otherChain := create(9999, qbftContract, 200)
	otherContract := create(qbftChainID, common.HexToAddress("0x00000000000000000000000000000000deadbeef"), 200)

	require.Error(t, k.RecoverClient(ctx, subject, otherChain),
		"a substitute on a different chain must be refused")
	require.Error(t, k.RecoverClient(ctx, subject, otherContract),
		"a substitute pointing at a different IBC contract must be refused")
}
