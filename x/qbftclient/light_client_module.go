package qbftclient

import (
	"bytes"
	"errors"
	"fmt"

	errorsmod "cosmossdk.io/errors"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	commitmenttypesv2 "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types/v2"
	ibcerrors "github.com/cosmos/ibc-go/v10/modules/core/errors"
	"github.com/cosmos/ibc-go/v10/modules/core/exported"

	"github.com/ethereum/go-ethereum/common"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

var _ exported.LightClientModule = (*LightClientModule)(nil)

// LightClientModule is the ibc-go light client for a Besu/QBFT counterparty.
type LightClientModule struct {
	cdc           codec.BinaryCodec
	storeProvider clienttypes.StoreProvider
}

// NewLightClientModule returns a QBFT LightClientModule.
func NewLightClientModule(cdc codec.BinaryCodec, storeProvider clienttypes.StoreProvider) LightClientModule {
	return LightClientModule{cdc: cdc, storeProvider: storeProvider}
}

// Initialize validates and stores the genesis client and consensus states.
func (l LightClientModule) Initialize(ctx sdk.Context, clientID string, clientStateBz, consensusStateBz []byte) error {
	var clientState types.ClientState
	if err := l.cdc.Unmarshal(clientStateBz, &clientState); err != nil {
		return fmt.Errorf("qbft: unmarshalling client state: %w", err)
	}
	if err := clientState.Validate(); err != nil {
		return err
	}

	var consensusState types.ConsensusState
	if err := l.cdc.Unmarshal(consensusStateBz, &consensusState); err != nil {
		return fmt.Errorf("qbft: unmarshalling consensus state: %w", err)
	}
	if err := consensusState.ValidateBasic(); err != nil {
		return err
	}

	store := l.storeProvider.ClientStore(ctx, clientID)
	setClientState(store, l.cdc, &clientState)
	setConsensusState(store, l.cdc, &consensusState, height(clientState.LatestHeight))
	return nil
}

// VerifyClientMessage checks a Header or Misbehaviour against the stored state.
// It only verifies; UpdateState and UpdateStateOnMisbehaviour do the writing.
func (l LightClientModule) VerifyClientMessage(ctx sdk.Context, clientID string, clientMsg exported.ClientMessage) error {
	clientState, consensusState, err := l.load(ctx, clientID)
	if err != nil {
		return err
	}

	trusted := consensusState.Trusted(clientState.LatestHeight)

	switch msg := clientMsg.(type) {
	case *types.Header:
		eth, err := msg.EthHeader()
		if err != nil {
			return err
		}
		return types.VerifyHeader(
			trusted, eth, ctx.BlockTime(),
			clientState.TrustingPeriodDuration(), clientState.MaxClockDriftDuration(),
		)

	case *types.Misbehaviour:
		h1, h2, err := msg.Headers()
		if err != nil {
			return err
		}
		if _, err := types.DetectMisbehaviour(trusted, h1, h2); err != nil {
			return err
		}
		return nil

	default:
		return errorsmod.Wrapf(clienttypes.ErrInvalidClientType, "expected %T or %T, got %T",
			&types.Header{}, &types.Misbehaviour{}, clientMsg)
	}
}

// CheckForMisbehaviour reports whether the message is evidence of equivocation.
// VerifyClientMessage has already run, so a Misbehaviour reaching here is valid.
func (l LightClientModule) CheckForMisbehaviour(ctx sdk.Context, clientID string, clientMsg exported.ClientMessage) bool {
	_, ok := clientMsg.(*types.Misbehaviour)
	return ok
}

// UpdateStateOnMisbehaviour freezes the client at its current height.
//
// Freezing is not the end of the corridor: RecoverClient restores it through
// governance. That pairing is deliberate — a freeze with no recovery would force a
// new client id, and with it a new escrow address and a new voucher denom.
func (l LightClientModule) UpdateStateOnMisbehaviour(ctx sdk.Context, clientID string, _ exported.ClientMessage) {
	store := l.storeProvider.ClientStore(ctx, clientID)
	clientState, found := getClientState(store, l.cdc)
	if !found {
		panic(errorsmod.Wrap(clienttypes.ErrClientNotFound, clientID))
	}

	clientState.FrozenHeight = clientState.LatestHeight
	setClientState(store, l.cdc, clientState)
}

// UpdateState stores the verified header and advances the client.
//
// The validator set advances here and only here: the set the verified header
// carries becomes the set trusted for the next one.
func (l LightClientModule) UpdateState(ctx sdk.Context, clientID string, clientMsg exported.ClientMessage) []exported.Height {
	header, ok := clientMsg.(*types.Header)
	if !ok {
		panic(errorsmod.Wrapf(clienttypes.ErrInvalidClientType, "expected %T, got %T", &types.Header{}, clientMsg))
	}

	eth, err := header.EthHeader()
	if err != nil {
		panic(err)
	}
	consensusState, err := types.NewConsensusState(eth)
	if err != nil {
		panic(err)
	}

	store := l.storeProvider.ClientStore(ctx, clientID)
	clientState, found := getClientState(store, l.cdc)
	if !found {
		panic(errorsmod.Wrap(clienttypes.ErrClientNotFound, clientID))
	}

	newHeight := eth.Number.Uint64()
	clientState.LatestHeight = newHeight
	setClientState(store, l.cdc, clientState)
	setConsensusState(store, l.cdc, consensusState, height(newHeight))

	return []exported.Height{height(newHeight)}
}

// VerifyMembership proves that path holds value in the counterparty's IBC contract
// at the given height.
//
// The ICS-24 path is used exactly as handed over rather than rebuilt from its
// parts: ibc-go and solidity-ibc-eureka derive byte-identical paths
// (24-host/v2/packet_keys.go and contracts/utils/ICS24Host.sol both produce
// clientID || kind || be64(sequence)), so re-deriving could only introduce a
// divergence.
func (l LightClientModule) VerifyMembership(
	ctx sdk.Context,
	clientID string,
	h exported.Height,
	_, _ uint64,
	proof []byte,
	path exported.Path,
	value []byte,
) error {
	clientState, consensusState, err := l.loadAt(ctx, clientID, h)
	if err != nil {
		return err
	}

	key, err := merklePathKey(path)
	if err != nil {
		return err
	}
	storageProof, err := l.unmarshalProof(proof)
	if err != nil {
		return err
	}

	return types.VerifyCommitment(
		consensusState.Root(),
		clientState.ContractAddress(),
		types.CommitmentSlot(key),
		common.BytesToHash(value),
		storageProof.AccountProof,
		storageProof.StorageProof,
	)
}

// VerifyNonMembership proves that path holds nothing at the given height.
func (l LightClientModule) VerifyNonMembership(
	ctx sdk.Context,
	clientID string,
	h exported.Height,
	_, _ uint64,
	proof []byte,
	path exported.Path,
) error {
	clientState, consensusState, err := l.loadAt(ctx, clientID, h)
	if err != nil {
		return err
	}

	key, err := merklePathKey(path)
	if err != nil {
		return err
	}
	storageProof, err := l.unmarshalProof(proof)
	if err != nil {
		return err
	}

	return types.VerifyStorageAbsent(
		consensusState.Root(),
		clientState.ContractAddress(),
		types.CommitmentSlot(key),
		storageProof.AccountProof,
		storageProof.StorageProof,
	)
}

// Status reports whether the client may still process packets.
//
// Expiry is measured against the latest consensus state's timestamp, which is why
// a quiet corridor eventually stops: nothing refreshes it but a client update.
func (l LightClientModule) Status(ctx sdk.Context, clientID string) exported.Status {
	clientState, consensusState, err := l.load(ctx, clientID)
	if err != nil {
		return exported.Unknown
	}
	if clientState.IsFrozen() {
		return exported.Frozen
	}
	if ctx.BlockTime().Sub(consensusState.Trusted(0).Timestamp) >= clientState.TrustingPeriodDuration() {
		return exported.Expired
	}
	return exported.Active
}

// LatestHeight returns the highest verified block, or a zero height if the client
// is absent — the interface requires a value rather than an error here.
func (l LightClientModule) LatestHeight(ctx sdk.Context, clientID string) exported.Height {
	store := l.storeProvider.ClientStore(ctx, clientID)
	clientState, found := getClientState(store, l.cdc)
	if !found {
		return clienttypes.ZeroHeight()
	}
	return height(clientState.LatestHeight)
}

// TimestampAtHeight returns the stored block time, in nanoseconds.
func (l LightClientModule) TimestampAtHeight(ctx sdk.Context, clientID string, h exported.Height) (uint64, error) {
	store := l.storeProvider.ClientStore(ctx, clientID)
	consensusState, found := getConsensusState(store, l.cdc, h)
	if !found {
		return 0, errorsmod.Wrapf(clienttypes.ErrConsensusStateNotFound, "height %s", h)
	}
	return consensusState.Timestamp, nil
}

// RecoverClient replaces a frozen or expired client's state with a live
// substitute's, under governance.
//
// This is implemented rather than stubbed on purpose. Without it a freeze would be
// terminal: recovery would mean a new client id, and the client id is baked into
// the escrow address and the voucher denom on both sides, so every holder of a
// voucher would be stranded behind a dead client.
func (l LightClientModule) RecoverClient(ctx sdk.Context, clientID, substituteClientID string) error {
	substituteStore := l.storeProvider.ClientStore(ctx, substituteClientID)
	substitute, found := getClientState(substituteStore, l.cdc)
	if !found {
		return errorsmod.Wrap(clienttypes.ErrClientNotFound, substituteClientID)
	}

	subjectStore := l.storeProvider.ClientStore(ctx, clientID)
	subject, found := getClientState(subjectStore, l.cdc)
	if !found {
		return errorsmod.Wrap(clienttypes.ErrClientNotFound, clientID)
	}

	// The substitute must describe the same counterparty, or recovery would
	// silently repoint the corridor at another chain or another contract.
	if subject.ChainId != substitute.ChainId {
		return errorsmod.Wrapf(clienttypes.ErrInvalidClient,
			"substitute chain id %d does not match subject %d", substitute.ChainId, subject.ChainId)
	}
	if !bytes.Equal(subject.IbcContractAddress, substitute.IbcContractAddress) {
		return errorsmod.Wrap(clienttypes.ErrInvalidClient,
			"substitute IBC contract address does not match subject")
	}
	if substitute.LatestHeight <= subject.LatestHeight {
		return errorsmod.Wrapf(clienttypes.ErrInvalidHeight,
			"substitute height %d is not above subject height %d", substitute.LatestHeight, subject.LatestHeight)
	}

	substituteConsensus, found := getConsensusState(substituteStore, l.cdc, height(substitute.LatestHeight))
	if !found {
		return errorsmod.Wrapf(clienttypes.ErrConsensusStateNotFound,
			"substitute %s at height %d", substituteClientID, substitute.LatestHeight)
	}

	subject.FrozenHeight = 0
	subject.LatestHeight = substitute.LatestHeight
	setClientState(subjectStore, l.cdc, subject)
	setConsensusState(subjectStore, l.cdc, substituteConsensus, height(substitute.LatestHeight))
	return nil
}

// VerifyUpgradeAndUpdateState is not supported.
//
// The IBC upgrade path expects the counterparty to commit an upgraded client state
// to a known store path before halting. Besu has no such protocol, so there is
// nothing to prove; a counterparty upgrade is handled by creating a new client.
func (l LightClientModule) VerifyUpgradeAndUpdateState(
	_ sdk.Context, _ string, _, _, _, _ []byte,
) error {
	return errorsmod.Wrap(ibcerrors.ErrInvalidRequest, "qbft: client upgrades are not supported")
}

// load returns the client state and the consensus state at its latest height.
func (l LightClientModule) load(ctx sdk.Context, clientID string) (*types.ClientState, *types.ConsensusState, error) {
	store := l.storeProvider.ClientStore(ctx, clientID)
	clientState, found := getClientState(store, l.cdc)
	if !found {
		return nil, nil, errorsmod.Wrap(clienttypes.ErrClientNotFound, clientID)
	}
	consensusState, found := getConsensusState(store, l.cdc, height(clientState.LatestHeight))
	if !found {
		return nil, nil, errorsmod.Wrapf(clienttypes.ErrConsensusStateNotFound,
			"%s at height %d", clientID, clientState.LatestHeight)
	}
	return clientState, consensusState, nil
}

// loadAt returns the client state and the consensus state at a specific height,
// refusing to serve a frozen client.
func (l LightClientModule) loadAt(ctx sdk.Context, clientID string, h exported.Height) (*types.ClientState, *types.ConsensusState, error) {
	store := l.storeProvider.ClientStore(ctx, clientID)
	clientState, found := getClientState(store, l.cdc)
	if !found {
		return nil, nil, errorsmod.Wrap(clienttypes.ErrClientNotFound, clientID)
	}
	if clientState.IsFrozen() {
		return nil, nil, errorsmod.Wrapf(clienttypes.ErrClientFrozen, "%s at height %d", clientID, clientState.FrozenHeight)
	}
	consensusState, found := getConsensusState(store, l.cdc, h)
	if !found {
		return nil, nil, errorsmod.Wrapf(clienttypes.ErrConsensusStateNotFound, "%s at height %s", clientID, h)
	}
	return clientState, consensusState, nil
}

func (l LightClientModule) unmarshalProof(bz []byte) (*types.StorageProof, error) {
	var proof types.StorageProof
	if err := l.cdc.Unmarshal(bz, &proof); err != nil {
		return nil, fmt.Errorf("qbft: unmarshalling storage proof: %w", err)
	}
	if err := proof.Validate(); err != nil {
		return nil, err
	}
	return &proof, nil
}

// merklePathKey extracts the ICS-24 key from a merkle path. Only the final element
// is meaningful here: an EVM counterparty has no store prefix to walk, because the
// contract address already identifies where the commitments live.
func merklePathKey(path exported.Path) ([]byte, error) {
	merklePath, ok := path.(commitmenttypesv2.MerklePath)
	if !ok {
		return nil, errorsmod.Wrapf(ibcerrors.ErrInvalidType, "expected %T, got %T", commitmenttypesv2.MerklePath{}, path)
	}
	if len(merklePath.KeyPath) == 0 {
		return nil, errors.New("qbft: merkle path is empty")
	}
	return merklePath.KeyPath[len(merklePath.KeyPath)-1], nil
}
