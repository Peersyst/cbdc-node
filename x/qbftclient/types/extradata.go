// Package types implements verification of Hyperledger Besu QBFT block headers,
// the consensus primitives an IBC light client of a Besu/QBFT chain is built on.
//
// The encodings here mirror Besu's QbftExtraDataCodec and BftBlockHashing exactly.
// Any divergence makes every header fail to verify, so the reference implementation
// is cited inline at each decision point.
package types

import (
	"errors"
	"fmt"
	"io"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rlp"
)

// ExtraVanityLength is the fixed length of the vanity prefix that opens a QBFT
// extraData field (Besu: BftExtraDataCodec.EXTRA_VANITY_LENGTH).
const ExtraVanityLength = 32

// SealLength is the encoded length of a single committed seal: R || S || V,
// with V as a 0/1 recovery identifier (Besu: SECPSignature.encodedBytes()).
const SealLength = 65

var (
	// ErrShortVanity is returned when the vanity prefix is not ExtraVanityLength bytes.
	ErrShortVanity = errors.New("qbft: vanity data must be 32 bytes")
	// ErrNoValidators is returned when a header carries an empty validator set.
	ErrNoValidators = errors.New("qbft: header carries no validators")
	// ErrBadSealLength is returned when a committed seal is not SealLength bytes.
	ErrBadSealLength = errors.New("qbft: committed seal must be 65 bytes")
)

// emptyRLPList is the encoding of an empty RLP list, used for an absent vote and
// for the seal list in the two seal-excluding encodings.
var emptyRLPList = rlp.RawValue{0xc0}

// ExtraData is the decoded contents of a QBFT header's extraData field.
//
// Besu writes it as RLP([vanity, [validators...], vote, round, [seals...]])
// where vote is either an empty list or [address, voteByte]. The vote is kept as
// a raw RLP element rather than parsed: re-encoding must reproduce the original
// bytes exactly, and nothing in seal verification needs its contents.
type ExtraData struct {
	Vanity     []byte
	Validators []common.Address
	Vote       rlp.RawValue
	Round      uint32
	Seals      [][]byte
}

// DecodeExtraData parses the extraData field of a QBFT block header.
func DecodeExtraData(b []byte) (*ExtraData, error) {
	var e ExtraData
	if err := rlp.DecodeBytes(b, &e); err != nil {
		return nil, fmt.Errorf("qbft: decoding extraData: %w", err)
	}
	if len(e.Vanity) != ExtraVanityLength {
		return nil, ErrShortVanity
	}
	for _, s := range e.Seals {
		if len(s) != SealLength {
			return nil, ErrBadSealLength
		}
	}
	return &e, nil
}

// Encode re-encodes the extraData verbatim. Decoding and re-encoding an
// unmodified header must be a byte-for-byte round trip.
func (e *ExtraData) Encode() ([]byte, error) {
	return rlp.EncodeToBytes(e)
}

// EncodeWithoutCommitSeals encodes the extraData with the round number preserved
// and an empty seal list. This is the form used to build the digest validators
// sign (Besu: BftExtraDataCodec.encodeWithoutCommitSeals).
func (e *ExtraData) EncodeWithoutCommitSeals() ([]byte, error) {
	c := *e
	c.Seals = nil
	return rlp.EncodeToBytes(&c)
}

// EncodeWithoutCommitSealsAndRound encodes the extraData with the round number
// zeroed and an empty seal list. This is the form used for the canonical on-chain
// block hash, since both fields vary across the candidate blocks circulated at a
// given height (Besu: BftExtraDataCodec.encodeWithoutCommitSealsAndRoundNumber).
func (e *ExtraData) EncodeWithoutCommitSealsAndRound() ([]byte, error) {
	c := *e
	c.Round = 0
	c.Seals = nil
	return rlp.EncodeToBytes(&c)
}

// EncodeRLP implements rlp.Encoder. An empty vote and an empty seal list must both
// serialize as empty RLP lists rather than as empty byte strings, which is what a
// nil slice would otherwise produce.
func (e *ExtraData) EncodeRLP(w io.Writer) error {
	vote := e.Vote
	if len(vote) == 0 {
		vote = emptyRLPList
	}
	validators := e.Validators
	if validators == nil {
		validators = []common.Address{}
	}
	seals := e.Seals
	if seals == nil {
		seals = [][]byte{}
	}
	return rlp.Encode(w, []any{e.Vanity, validators, vote, e.Round, seals})
}
