package types

import (
	"fmt"

	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"
)

// ClientType is the ibc-go client type identifier for this light client. Client
// ids are formed as "<ClientType>-<sequence>", e.g. qbft-0.
// ClientType is the prefix of every client id this module creates: ibc-go
// generates "<ClientType>-<sequence>".
//
// It must be at least six characters. IBC v2 carries client ids in the position
// v1 used for channel ids, so a packet's source and destination ids are checked
// with host.ChannelIdentifierValidator, which requires 8-64 characters. The
// original value here was "qbft", producing "qbft-0" -- six characters. Clients
// were created successfully, because MsgCreateClient does not apply that
// validator, and then every MsgRecvPacket failed with
//
//	invalid destination ID: identifier qbft-0 has invalid length: 6,
//	must be between 8-64 characters
//
// which is unrecoverable in place: the client id is baked into the counterparty
// registration on both sides and, under DEC-5, into the escrow address and
// voucher denom. Caught on the bench rig; it would otherwise have surfaced at the
// pilot's first receive.
const ClientType = "qbftclient"

// ClientType implements the ibc-go exported.ClientState interface.
func (cs *ClientState) ClientType() string { return ClientType }

// ClientType implements the ibc-go exported.ConsensusState interface.
func (cs *ConsensusState) ClientType() string { return ClientType }

// GetTimestamp, required by the ibc-go exported.ConsensusState interface, is
// generated: the proto field is already named timestamp and already in
// nanoseconds, which is the unit that interface is defined in.

// ClientType implements the ibc-go exported.ClientMessage interface.
func (h *Header) ClientType() string { return ClientType }

// ClientType implements the ibc-go exported.ClientMessage interface.
func (m *Misbehaviour) ClientType() string { return ClientType }

// EthHeader decodes the carried RLP into a block header.
//
// The RLP is kept rather than parsed fields precisely so this decode is the only
// interpretation step: the block hash is taken over these bytes, so anything that
// re-serialises risks a digest Besu would not recognise.
func (h *Header) EthHeader() (*ethtypes.Header, error) {
	var out ethtypes.Header
	if err := rlp.DecodeBytes(h.RlpHeader, &out); err != nil {
		return nil, fmt.Errorf("qbft: decoding header RLP: %w", err)
	}
	return &out, nil
}

// ValidateBasic implements the ibc-go exported.ClientMessage interface. It checks
// only what can be checked without state: that the header decodes, carries a
// height, and has a well-formed extraData.
func (h *Header) ValidateBasic() error {
	eth, err := h.EthHeader()
	if err != nil {
		return err
	}
	if eth.Number == nil {
		return ErrNoNumber
	}
	if _, err := DecodeExtraData(eth.Extra); err != nil {
		return err
	}
	return nil
}

// Headers decodes both carried headers.
func (m *Misbehaviour) Headers() (*ethtypes.Header, *ethtypes.Header, error) {
	h1 := &Header{RlpHeader: m.Header_1}
	h2 := &Header{RlpHeader: m.Header_2}

	eth1, err := h1.EthHeader()
	if err != nil {
		return nil, nil, fmt.Errorf("qbft: first misbehaviour header: %w", err)
	}
	eth2, err := h2.EthHeader()
	if err != nil {
		return nil, nil, fmt.Errorf("qbft: second misbehaviour header: %w", err)
	}
	return eth1, eth2, nil
}

// ValidateBasic implements the ibc-go exported.ClientMessage interface.
//
// It stops at "both headers are well formed and claim the same height". Whether
// they are actually evidence of equivocation needs the trusted validator set, so
// that check lives in DetectMisbehaviour rather than here.
func (m *Misbehaviour) ValidateBasic() error {
	h1, h2, err := m.Headers()
	if err != nil {
		return err
	}
	if h1.Number == nil || h2.Number == nil {
		return ErrNoNumber
	}
	if h1.Number.Cmp(h2.Number) != 0 {
		return fmt.Errorf("%w: %d and %d", ErrNotSameHeight, h1.Number, h2.Number)
	}
	return nil
}

// Validate reports whether a storage proof is usable.
//
// Only the account proof is required. The storage half is legitimately empty when
// the contract's storage trie is empty: there are no nodes to walk, and every slot
// is absent by definition. That is the state a freshly deployed IBC contract is in,
// so rejecting it here would break the corridor's first timeout.
func (p *StorageProof) Validate() error {
	if len(p.AccountProof) == 0 {
		return fmt.Errorf("qbft: storage proof is missing its account proof")
	}
	return nil
}
