// Package prover builds the material a QBFT light client consumes: client-update
// headers and Merkle-Patricia storage proofs read from a Besu node.
//
// It is a library, not a service. There is no event loop, no state store, no
// signing and no key custody — it turns "what does the client need to believe X"
// into bytes, and whoever operates the corridor submits them. That boundary is
// deliberate (DEC-7): the relayer is operated elsewhere, but the thing that
// produces exactly what x/qbftclient verifies has to live beside it, because the
// two are two halves of one encoding.
package prover

import (
	"context"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// AccountProof is one eth_getProof response, decoded from hex.
type AccountProof struct {
	// AccountProof is the trie path from the state root to the account.
	AccountProof [][]byte
	// StorageProofs is the trie path to each requested slot, in request order.
	StorageProofs [][][]byte
}

// ChainReader is the slice of a Besu JSON-RPC endpoint this package needs.
//
// It is an interface so the prover can be tested against synthetic chains; the
// production implementation is a thin wrapper over go-ethereum's client.
type ChainReader interface {
	// HeaderByNumber returns the block header at height.
	HeaderByNumber(ctx context.Context, height uint64) (*ethtypes.Header, error)
	// ProofAt returns the account and storage proofs for slots under account, as
	// of height.
	ProofAt(ctx context.Context, account common.Address, slots []common.Hash, height uint64) (*AccountProof, error)
}

// Prover reads a Besu chain and produces client messages and proofs for it.
type Prover struct {
	chain ChainReader
	// contract is the counterparty IBC contract whose storage holds commitments.
	contract common.Address
}

// New returns a Prover reading chain, proving storage under contract.
func New(chain ChainReader, contract common.Address) *Prover {
	return &Prover{chain: chain, contract: contract}
}

// HeaderMessage builds the client message that advances the light client to height.
func (p *Prover) HeaderMessage(ctx context.Context, height uint64) (*types.Header, error) {
	h, err := p.chain.HeaderByNumber(ctx, height)
	if err != nil {
		return nil, fmt.Errorf("prover: fetching header %d: %w", height, err)
	}
	return headerMessage(h)
}

func headerMessage(h *ethtypes.Header) (*types.Header, error) {
	bz, err := rlp.EncodeToBytes(h)
	if err != nil {
		return nil, fmt.Errorf("prover: encoding header: %w", err)
	}
	msg := &types.Header{RlpHeader: bz}

	// Fail here rather than on-chain: a header the client would reject outright is
	// a bug in this package or a misconfigured endpoint, not a consensus event.
	if err := msg.ValidateBasic(); err != nil {
		return nil, err
	}
	return msg, nil
}

// UpdateChain returns the headers needed to advance a client from a state trusting
// `trusted` at height `from` up to height `to`.
//
// Usually that is one header. It is more when the validator set changed in
// between: the client verifies each header against the set carried by the last one
// it accepted, so a set change is a link that cannot be skipped over. Besu applies
// a set change at whatever block the deciding vote lands in — epoch blocks only
// discard outstanding votes, they are not the point where changes take effect
// (Besu: VoteTallyUpdater.updateForBlock) — so change points are not predictable
// from the epoch length and have to be found.
//
// Between two heights whose validator sets are identical, this assumes no change
// occurred. A set that changes and changes back within one range would be missed;
// the header at `to` would then fail verification on-chain rather than being
// accepted wrongly. Keeping update intervals short — which the corridor needs
// anyway to stay inside the trusting period — keeps ranges small enough that this
// does not arise in practice.
func (p *Prover) UpdateChain(ctx context.Context, trusted []common.Address, from, to uint64) ([]*types.Header, error) {
	if to <= from {
		return nil, fmt.Errorf("prover: target height %d is not above trusted height %d", to, from)
	}

	target, err := p.chain.HeaderByNumber(ctx, to)
	if err != nil {
		return nil, fmt.Errorf("prover: fetching header %d: %w", to, err)
	}

	targetSet, err := types.HeaderValidators(target)
	if err != nil {
		return nil, err
	}

	// The common case: nothing changed, so the target verifies directly.
	if sameSet(trusted, targetSet) {
		msg, err := headerMessage(target)
		if err != nil {
			return nil, err
		}
		return []*types.Header{msg}, nil
	}

	// Otherwise walk to the first height whose set differs from the one currently
	// trusted, emit that header, and continue from there with the set it carries.
	var chain []*types.Header
	current := trusted
	height := from

	for height < to {
		next, nextSet, err := p.firstChange(ctx, current, height, to)
		if err != nil {
			return nil, err
		}
		msg, err := headerMessage(next)
		if err != nil {
			return nil, err
		}
		chain = append(chain, msg)

		height = next.Number.Uint64()
		current = nextSet

		if height == to {
			return chain, nil
		}
		if sameSet(current, targetSet) {
			// Everything from here to the target shares one set, so the target
			// verifies against it directly.
			msg, err := headerMessage(target)
			if err != nil {
				return nil, err
			}
			return append(chain, msg), nil
		}
	}

	return chain, nil
}

// firstChange binary-searches (low, high] for the first header whose validator set
// differs from current, and returns it with that set.
func (p *Prover) firstChange(
	ctx context.Context,
	current []common.Address,
	low, high uint64,
) (*ethtypes.Header, []common.Address, error) {
	lo, hi := low+1, high

	for lo < hi {
		mid := lo + (hi-lo)/2
		h, err := p.chain.HeaderByNumber(ctx, mid)
		if err != nil {
			return nil, nil, fmt.Errorf("prover: fetching header %d: %w", mid, err)
		}
		set, err := types.HeaderValidators(h)
		if err != nil {
			return nil, nil, err
		}
		if sameSet(set, current) {
			lo = mid + 1
		} else {
			hi = mid
		}
	}

	h, err := p.chain.HeaderByNumber(ctx, lo)
	if err != nil {
		return nil, nil, fmt.Errorf("prover: fetching header %d: %w", lo, err)
	}
	set, err := types.HeaderValidators(h)
	if err != nil {
		return nil, nil, err
	}
	return h, set, nil
}

// PacketCommitmentProof proves the commitment for (clientID, sequence) as of height.
func (p *Prover) PacketCommitmentProof(
	ctx context.Context,
	clientID string,
	sequence, height uint64,
) (*types.StorageProof, error) {
	return p.slotProof(ctx, types.PacketCommitmentSlot(clientID, sequence), height)
}

// PacketAckProof proves the acknowledgement commitment for (clientID, sequence).
func (p *Prover) PacketAckProof(
	ctx context.Context,
	clientID string,
	sequence, height uint64,
) (*types.StorageProof, error) {
	return p.slotProof(ctx, types.PacketAckSlot(clientID, sequence), height)
}

// PacketReceiptProof proves the receipt for (clientID, sequence). It is also the
// proof of absence used to justify a timeout, since an unwritten receipt is exactly
// what a timeout asserts.
func (p *Prover) PacketReceiptProof(
	ctx context.Context,
	clientID string,
	sequence, height uint64,
) (*types.StorageProof, error) {
	return p.slotProof(ctx, types.PacketReceiptSlot(clientID, sequence), height)
}

func (p *Prover) slotProof(ctx context.Context, slot common.Hash, height uint64) (*types.StorageProof, error) {
	res, err := p.chain.ProofAt(ctx, p.contract, []common.Hash{slot}, height)
	if err != nil {
		return nil, fmt.Errorf("prover: eth_getProof at height %d: %w", height, err)
	}
	if len(res.StorageProofs) != 1 {
		return nil, fmt.Errorf("prover: expected 1 storage proof, got %d", len(res.StorageProofs))
	}

	proof := &types.StorageProof{
		AccountProof: res.AccountProof,
		StorageProof: res.StorageProofs[0],
	}
	if err := proof.Validate(); err != nil {
		return nil, err
	}
	return proof, nil
}

func sameSet(a, b []common.Address) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
