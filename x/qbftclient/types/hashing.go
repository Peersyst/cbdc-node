package types

import (
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
)

// ErrNoNumber is returned for a header with no block number.
var ErrNoNumber = errors.New("qbft: header has no number")

// CommitSealHash returns the digest each validator signs to produce a committed
// seal: keccak256 of the RLP-encoded header, with extraData re-encoded so that the
// round number is preserved and the seal list is empty.
//
// Besu: BftBlockHashing.calculateDataHashForCommittedSeal.
func CommitSealHash(h *ethtypes.Header) (common.Hash, error) {
	return hashWithReencodedExtra(h, (*ExtraData).EncodeWithoutCommitSeals)
}

// BlockHash returns the canonical on-chain hash of a QBFT header: keccak256 of the
// RLP-encoded header, with extraData re-encoded so that the round number is zeroed
// and the seal list is empty. Both fields vary across the candidate blocks
// circulated at a given height, so neither can contribute to the block's identity.
//
// Besu: BftBlockHashing.calculateHashOfBftBlockOnchain.
func BlockHash(h *ethtypes.Header) (common.Hash, error) {
	return hashWithReencodedExtra(h, (*ExtraData).EncodeWithoutCommitSealsAndRound)
}

// hashWithReencodedExtra RLP-encodes h with its extraData replaced by enc(extraData)
// and returns the keccak256 of the result.
//
// The genesis header is hashed with its extraData untouched — Besu skips the
// re-encode at height 0 (BftBlockHashing.serializeHeader), because the genesis
// extraData is hand-written and carries neither round nor seals.
func hashWithReencodedExtra(h *ethtypes.Header, enc func(*ExtraData) ([]byte, error)) (common.Hash, error) {
	if h.Number == nil {
		return common.Hash{}, ErrNoNumber
	}

	extra := h.Extra
	if h.Number.Sign() != 0 {
		e, err := DecodeExtraData(h.Extra)
		if err != nil {
			return common.Hash{}, err
		}
		if extra, err = enc(e); err != nil {
			return common.Hash{}, fmt.Errorf("qbft: re-encoding extraData: %w", err)
		}
	}

	// Shallow copy: only Extra is replaced, so sharing the header's pointer fields
	// with the caller is safe.
	c := *h
	c.Extra = extra

	b, err := rlp.EncodeToBytes(&c)
	if err != nil {
		return common.Hash{}, fmt.Errorf("qbft: encoding header: %w", err)
	}
	return crypto.Keccak256Hash(b), nil
}

// RecoverCommitters returns the address behind each committed seal in the header,
// in the order the seals appear. It does not check membership or quorum — see
// VerifyCommitSeals for that.
func RecoverCommitters(h *ethtypes.Header) ([]common.Address, error) {
	e, err := DecodeExtraData(h.Extra)
	if err != nil {
		return nil, err
	}
	digest, err := CommitSealHash(h)
	if err != nil {
		return nil, err
	}

	out := make([]common.Address, 0, len(e.Seals))
	for i, seal := range e.Seals {
		pub, err := crypto.SigToPub(digest.Bytes(), seal)
		if err != nil {
			return nil, fmt.Errorf("qbft: recovering seal %d: %w", i, err)
		}
		out = append(out, crypto.PubkeyToAddress(*pub))
	}
	return out, nil
}
