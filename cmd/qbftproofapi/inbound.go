package main

// Inbound: everything proved OUT OF Besu and delivered TO cbdc-node as the
// unsigned TxBody the relayer signs and broadcasts. That is three message
// kinds, not one: receives of Besu-sent packets (commitment PRESENT), and —
// because acks and timeouts travel against the packet — acks (ack PRESENT)
// and timeouts (receipt ABSENT) of cbdc-node-sent packets. All MPT proofs out
// of the router's storage, built via relaytx so this shim and cmd/qbftrelay
// cannot drift apart.

import (
	"context"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdktx "github.com/cosmos/cosmos-sdk/types/tx"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	host "github.com/cosmos/ibc-go/v10/modules/core/24-host"

	"github.com/peersyst/cbdc-node/x/qbftclient/prover"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/besu"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/relaytx"
	qbfttypes "github.com/peersyst/cbdc-node/x/qbftclient/types"

	"github.com/peersyst/cbdc-node/x/qbftclient/proofapipb"
)

func (s *server) inbound(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	rpcCli, err := rpc.DialContext(ctx, s.cfg.besuRPC)
	if err != nil {
		return nil, fmt.Errorf("dial besu: %w", err)
	}
	defer rpcCli.Close()
	eth := ethclient.NewClient(rpcCli)
	chain := besu.New(rpcCli)

	srcClient := req.GetSrcClientId()
	if srcClient == "" {
		srcClient = s.cfg.besuClient
	}
	dstClient := req.GetDstClientId()
	if dstClient == "" {
		dstClient = s.cfg.cbdcClient
	}

	packets, err := s.packetsFromReceipts(ctx, eth, req.GetSourceTxIds(), srcClient)
	if err != nil {
		return nil, err
	}
	if len(packets) == 0 {
		return nil, fmt.Errorf("no SendPacket events for client %s in the given transactions", srcClient)
	}

	msgs, target, err := s.updatesToHead(ctx, chain, eth, dstClient)
	if err != nil {
		return nil, err
	}
	recvs, err := relaytx.RecvMsgs(ctx, chain, s.cfg.router, s.cdc, packets, target, s.cfg.signer)
	if err != nil {
		return nil, err
	}
	return txBodyResponse(append(msgs, recvs...))
}

// inboundAck returns acknowledgements for packets cbdc-node SENT: Besu wrote
// the ack at receive time, and cbdc-node's send commitment — with the escrow
// behind it — stays set until a MsgAcknowledgement proves that ack back. The
// relayer flips (src,dst) for acks, so source_tx_ids are the Besu write-ack
// transactions and the client to update still arrives as dst_client_id.
func (s *server) inboundAck(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	rpcCli, err := rpc.DialContext(ctx, s.cfg.besuRPC)
	if err != nil {
		return nil, fmt.Errorf("dial besu: %w", err)
	}
	defer rpcCli.Close()
	eth := ethclient.NewClient(rpcCli)
	chain := besu.New(rpcCli)

	srcClient := req.GetSrcClientId()
	if srcClient == "" {
		srcClient = s.cfg.besuClient
	}
	dstClient := req.GetDstClientId()
	if dstClient == "" {
		dstClient = s.cfg.cbdcClient
	}

	packets, acks, err := s.acksFromReceipts(ctx, eth, req.GetSourceTxIds(), srcClient)
	if err != nil {
		return nil, err
	}
	if len(packets) == 0 {
		return nil, fmt.Errorf("no WriteAcknowledgement events for client %s in the given transactions", srcClient)
	}

	msgs, target, err := s.updatesToHead(ctx, chain, eth, dstClient)
	if err != nil {
		return nil, err
	}
	ackMsgs, err := relaytx.AckMsgs(ctx, chain, s.cfg.router, s.cdc, packets, acks, target, s.cfg.signer)
	if err != nil {
		return nil, err
	}
	return txBodyResponse(append(msgs, ackMsgs...))
}

// inboundTimeout refunds packets cbdc-node SENT that Besu never received.
// timeout_tx_ids are the ORIGINAL send transactions, which live on cbdc-node
// (the request's dst_chain) — so the packets are read back out of our own
// events, and what Besu contributes is only the absence proof. Proving at head
// is deliberate: ibc-go accepts the timeout only if the consensus timestamp at
// the proof height is past the packet's timeout, so a too-early head fails on
// delivery and the relayer simply retries later.
func (s *server) inboundTimeout(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	rpcCli, err := rpc.DialContext(ctx, s.cfg.besuRPC)
	if err != nil {
		return nil, fmt.Errorf("dial besu: %w", err)
	}
	defer rpcCli.Close()
	eth := ethclient.NewClient(rpcCli)
	chain := besu.New(rpcCli)

	// dst_client_id is the flipped pair's name for the cbdc-node side: it is
	// both the client these packets were sent on (their source_client) and the
	// QBFT client the updates advance.
	dstClient := req.GetDstClientId()
	if dstClient == "" {
		dstClient = s.cfg.cbdcClient
	}

	packets, err := s.packetsFromCosmosTxs(ctx, req.GetTimeoutTxIds(), dstClient)
	if err != nil {
		return nil, err
	}
	if len(packets) == 0 {
		return nil, fmt.Errorf("no send_packet events for client %s in the given transactions", dstClient)
	}

	msgs, target, err := s.updatesToHead(ctx, chain, eth, dstClient)
	if err != nil {
		return nil, err
	}
	touts, err := relaytx.TimeoutMsgs(ctx, chain, s.cfg.router, s.cdc, packets, target, s.cfg.signer)
	if err != nil {
		return nil, err
	}
	return txBodyResponse(append(msgs, touts...))
}

// updatesToHead builds the MsgUpdateClient chain that advances dstClient to
// Besu's current head, returning the height proofs must then be read at.
//
// Prove at the client's trusted height when the chain has not advanced past
// it: UpdateChain refuses target <= trusted, and no update is needed — the
// consensus state for that height is already on cbdc-node.
func (s *server) updatesToHead(ctx context.Context, chain prover.ChainReader, eth *ethclient.Client, dstClient string) ([]sdk.Msg, uint64, error) {
	trusted, err := s.clientLatestHeight(ctx, dstClient)
	if err != nil {
		return nil, 0, err
	}
	head, err := eth.BlockNumber(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("besu head: %w", err)
	}
	if head <= trusted {
		return nil, trusted, nil
	}
	updates, err := relaytx.UpdateMsgs(ctx, chain, s.cfg.router, dstClient, trusted, head, s.cfg.signer)
	if err != nil {
		return nil, 0, err
	}
	return updates, head, nil
}

// txBodyResponse packs the update+packet message sequence into the response.
// The relayer parses this as cosmos.tx.v1beta1.TxBody, re-wraps the messages
// into its own TxBuilder and signs with its own key — which is why every
// message carries the relayer's address as signer.
func txBodyResponse(msgs []sdk.Msg) (*proofapipb.RelayByTxResponse, error) {
	anys := make([]*codectypes.Any, 0, len(msgs))
	for _, m := range msgs {
		a, err := codectypes.NewAnyWithValue(m)
		if err != nil {
			return nil, fmt.Errorf("packing %T: %w", m, err)
		}
		anys = append(anys, a)
	}
	bz, err := (&sdktx.TxBody{Messages: anys}).Marshal()
	if err != nil {
		return nil, fmt.Errorf("marshal TxBody: %w", err)
	}
	// address is ignored by the relayer's cosmos delivery path (verified: the
	// parameter is discarded); empty keeps the contract honest.
	return &proofapipb.RelayByTxResponse{Tx: bz, Address: ""}, nil
}

// packetsFromReceipts decodes SendPacket events out of the given transactions,
// keeping those sent by the router on srcClient. Deduped by sequence so a hash
// listed twice cannot produce a double MsgRecvPacket.
func (s *server) packetsFromReceipts(ctx context.Context, eth *ethclient.Client, txIDs [][]byte, srcClient string) ([]channeltypesv2.Packet, error) {
	sendPacketID := routerABI.Events["SendPacket"].ID
	seen := map[uint64]bool{}
	var out []channeltypesv2.Packet
	for _, id := range txIDs {
		receipt, err := eth.TransactionReceipt(ctx, common.BytesToHash(id))
		if err != nil {
			return nil, fmt.Errorf("receipt %x: %w", id, err)
		}
		for _, lg := range receipt.Logs {
			if lg.Address != s.cfg.router || len(lg.Topics) == 0 || lg.Topics[0] != sendPacketID {
				continue
			}
			pk, err := fromSendPacketLog(lg.Data)
			if err != nil {
				return nil, fmt.Errorf("tx %x: %w", id, err)
			}
			if pk.SourceClient != srcClient || seen[pk.Sequence] {
				continue
			}
			seen[pk.Sequence] = true
			out = append(out, pk)
		}
	}
	return out, nil
}

// acksFromReceipts decodes WriteAcknowledgement events out of the given
// transactions, keeping those the router wrote for packets received on
// srcClient — the packet's DESTINATION, which is the id the event (and the ack
// store key) carries. Returned acks pair with packets by index and are the RAW
// app acks. Deduped by sequence like packetsFromReceipts. Single-payload rig:
// exactly one ack per packet, and a different count is an error rather than a
// skip, because skipping would silently strand that packet's escrow forever.
func (s *server) acksFromReceipts(ctx context.Context, eth *ethclient.Client, txIDs [][]byte, srcClient string) ([]channeltypesv2.Packet, [][]byte, error) {
	writeAckID := routerABI.Events["WriteAcknowledgement"].ID
	seen := map[uint64]bool{}
	var packets []channeltypesv2.Packet
	var acks [][]byte
	for _, id := range txIDs {
		receipt, err := eth.TransactionReceipt(ctx, common.BytesToHash(id))
		if err != nil {
			return nil, nil, fmt.Errorf("receipt %x: %w", id, err)
		}
		for _, lg := range receipt.Logs {
			if lg.Address != s.cfg.router || len(lg.Topics) == 0 || lg.Topics[0] != writeAckID {
				continue
			}
			pk, ackList, err := fromWriteAckLog(lg.Data)
			if err != nil {
				return nil, nil, fmt.Errorf("tx %x: %w", id, err)
			}
			if pk.DestinationClient != srcClient || seen[pk.Sequence] {
				continue
			}
			if len(ackList) != 1 {
				return nil, nil, fmt.Errorf("tx %x: expected exactly 1 ack for seq %d (single-payload rig), got %d", id, pk.Sequence, len(ackList))
			}
			seen[pk.Sequence] = true
			packets = append(packets, pk)
			acks = append(acks, ackList[0])
		}
	}
	return packets, acks, nil
}

// clientLatestHeight reads the QBFT client state straight from the IBC store.
// The stored value is an Any, not a bare ClientState.
func (s *server) clientLatestHeight(ctx context.Context, clientID string) (uint64, error) {
	res, err := s.cbdc.ABCIQuery(ctx, "/store/ibc/key", host.FullClientStateKey(clientID))
	if err != nil {
		return 0, fmt.Errorf("query client state: %w", err)
	}
	if res.Response.Code != 0 || len(res.Response.Value) == 0 {
		return 0, fmt.Errorf("no client state for %s (code %d: %s)", clientID, res.Response.Code, res.Response.Log)
	}
	var anyCS codectypes.Any
	if err := anyCS.Unmarshal(res.Response.Value); err != nil {
		return 0, fmt.Errorf("unmarshal client state any: %w", err)
	}
	var cs qbfttypes.ClientState
	if err := cs.Unmarshal(anyCS.Value); err != nil {
		return 0, fmt.Errorf("unmarshal client state: %w", err)
	}
	return cs.LatestHeight, nil
}
