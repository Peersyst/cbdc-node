// Package cosmos proves cbdc-node's own IBC state — the outbound leg of the
// corridor, where the counterparty has to be convinced of something this chain
// committed.
//
// It is the mirror of x/qbftclient/prover: that package reads a Besu chain for the
// inbound leg, this one reads cbdc-node for the return leg. Both produce proofs and
// neither signs anything.
//
// ⚠️ Which of these outputs the counterparty actually consumes depends on decision
// D4, which is settled only for the pilot. An SP1 light client of cbdc-node
// verifies the ICS-23 proofs produced here directly. The pilot's attestation client
// does not: it verifies signatures over (height, path, commitment), so for that
// path these queries are the *source of truth attestors sign over* rather than the
// proof itself. Either way the query is the same, which is why it is built now.
package cosmos

import (
	"bytes"
	"context"
	"fmt"

	cmtbytes "github.com/cometbft/cometbft/libs/bytes"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"

	"github.com/cosmos/cosmos-sdk/codec"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	commitmenttypes "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types"
	hostv2 "github.com/cosmos/ibc-go/v10/modules/core/24-host/v2"
)

// ibcStorePath is the ABCI store query path for the IBC module's KVStore.
const ibcStorePath = "/store/ibc/key"

// RPC is the slice of a CometBFT endpoint this package needs. It is an interface so
// the prover can be tested without a running node.
type RPC interface {
	Status(ctx context.Context) (*coretypes.ResultStatus, error)
	ABCIQueryWithOptions(
		ctx context.Context,
		path string,
		data cmtbytes.HexBytes,
		opts rpcclient.ABCIQueryOptions,
	) (*coretypes.ResultABCIQuery, error)
}

// Proof is a proven value from cbdc-node's IBC store.
type Proof struct {
	// Value is the stored bytes — a commitment hash, or empty for an absence proof.
	Value []byte
	// Proof is the marshalled ICS-23 merkle proof.
	Proof []byte
	// Height is the height the counterparty must verify the proof at. It is one
	// above the queried height; see SettledHeight.
	Height clienttypes.Height
}

// Prover reads proofs out of a cbdc-node instance.
type Prover struct {
	rpc     RPC
	cdc     codec.BinaryCodec
	chainID string
}

// New returns a Prover reading rpc. chainID is used to derive the revision number
// the counterparty expects in a proof height.
func New(rpc RPC, cdc codec.BinaryCodec, chainID string) *Prover {
	return &Prover{rpc: rpc, cdc: cdc, chainID: chainID}
}

// SettledHeight returns the highest height safe to query proofs at.
//
// An ABCI proof returned for height h is verified against the app hash committed in
// block h+1, so the latest block cannot be proved against — its app hash has not
// been committed anywhere yet. Querying at latest-1 is what makes the reported
// proof height, latest, a height the counterparty can actually check.
func (p *Prover) SettledHeight(ctx context.Context) (int64, error) {
	status, err := p.rpc.Status(ctx)
	if err != nil {
		return 0, fmt.Errorf("cosmos: querying status: %w", err)
	}
	h := status.SyncInfo.LatestBlockHeight - 1
	if h < 1 {
		return 0, fmt.Errorf("cosmos: chain has not produced enough blocks to prove against (latest %d)",
			status.SyncInfo.LatestBlockHeight)
	}
	return h, nil
}

// PacketCommitment proves the commitment cbdc-node stored when it sent a packet.
//
// The packet is required, not optional: proving the stored commitment while the
// caller submits a different packet is rejected by the counterparty *after* the
// operator has signed and paid for the round trip. The commitment is the
// authoritative fingerprint, so the mismatch is caught here instead.
func (p *Prover) PacketCommitment(
	ctx context.Context,
	packet channeltypesv2.Packet,
	height int64,
) (*Proof, error) {
	key := hostv2.PacketCommitmentKey(packet.SourceClient, packet.Sequence)

	proof, err := p.query(ctx, key, height)
	if err != nil {
		return nil, err
	}
	if len(proof.Value) == 0 {
		return nil, fmt.Errorf("cosmos: no packet commitment for %s sequence %d — wrong client or sequence?",
			packet.SourceClient, packet.Sequence)
	}
	if want := channeltypesv2.CommitPacket(packet); !bytes.Equal(proof.Value, want) {
		return nil, fmt.Errorf(
			"cosmos: packet does not match the commitment stored at %s sequence %d: stored %x, packet commits to %x — stale or edited packet?",
			packet.SourceClient, packet.Sequence, proof.Value, want)
	}
	return proof, nil
}

// PacketAcknowledgement proves the acknowledgement cbdc-node wrote for a received
// packet, which is what lets the counterparty settle its escrow.
func (p *Prover) PacketAcknowledgement(
	ctx context.Context,
	destClient string,
	sequence uint64,
	height int64,
) (*Proof, error) {
	proof, err := p.query(ctx, hostv2.PacketAcknowledgementKey(destClient, sequence), height)
	if err != nil {
		return nil, err
	}
	if len(proof.Value) == 0 {
		return nil, fmt.Errorf("cosmos: no acknowledgement for %s sequence %d", destClient, sequence)
	}
	return proof, nil
}

// PacketReceiptAbsence proves cbdc-node never received a packet, which is what a
// timeout on the counterparty asserts.
//
// An empty value is the expected result here rather than a failure — that is the
// whole content of the proof.
func (p *Prover) PacketReceiptAbsence(
	ctx context.Context,
	destClient string,
	sequence uint64,
	height int64,
) (*Proof, error) {
	proof, err := p.query(ctx, hostv2.PacketReceiptKey(destClient, sequence), height)
	if err != nil {
		return nil, err
	}
	if len(proof.Value) != 0 {
		return nil, fmt.Errorf("cosmos: %s sequence %d was received — a timeout would be false",
			destClient, sequence)
	}
	return proof, nil
}

func (p *Prover) query(ctx context.Context, key []byte, height int64) (*Proof, error) {
	res, err := p.rpc.ABCIQueryWithOptions(ctx, ibcStorePath, key, rpcclient.ABCIQueryOptions{
		Height: height,
		Prove:  true,
	})
	if err != nil {
		return nil, fmt.Errorf("cosmos: abci query: %w", err)
	}
	// An app-level failure — pruned height, height above latest, unknown store —
	// comes back with a nil error and a non-zero code, so without this check it
	// would be misreported as a missing value.
	if res.Response.Code != 0 {
		return nil, fmt.Errorf("cosmos: abci query failed at height %d: code %d: %s",
			height, res.Response.Code, res.Response.Log)
	}

	merkleProof, err := commitmenttypes.ConvertProofs(res.Response.ProofOps)
	if err != nil {
		return nil, fmt.Errorf("cosmos: converting proof ops (is prove=true supported?): %w", err)
	}
	bz, err := p.cdc.Marshal(&merkleProof)
	if err != nil {
		return nil, fmt.Errorf("cosmos: marshalling merkle proof: %w", err)
	}

	return &Proof{
		Value: res.Response.Value,
		Proof: bz,
		Height: clienttypes.NewHeight(
			clienttypes.ParseChainID(p.chainID),
			//nolint:gosec // an ABCI query response height is never negative
			uint64(res.Response.Height)+1,
		),
	}, nil
}
