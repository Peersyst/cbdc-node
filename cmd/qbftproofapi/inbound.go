package main

// Inbound: Besu -> cbdc-node. Real MPT proofs out of the router's storage,
// assembled into the unsigned TxBody the relayer signs and broadcasts.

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

	trusted, err := s.clientLatestHeight(ctx, dstClient)
	if err != nil {
		return nil, err
	}
	head, err := eth.BlockNumber(ctx)
	if err != nil {
		return nil, fmt.Errorf("besu head: %w", err)
	}

	// Prove at the client's trusted height when the chain has not advanced past
	// it: UpdateChain refuses target <= trusted, and no update is needed — the
	// consensus state for that height is already on cbdc-node.
	target := head
	var msgs []sdk.Msg
	if target > trusted {
		updates, err := relaytx.UpdateMsgs(ctx, chain, s.cfg.router, dstClient, trusted, target, s.cfg.signer)
		if err != nil {
			return nil, err
		}
		msgs = updates
	} else {
		target = trusted
	}

	recvs, err := relaytx.RecvMsgs(ctx, chain, s.cfg.router, s.cdc, packets, target, s.cfg.signer)
	if err != nil {
		return nil, err
	}
	msgs = append(msgs, recvs...)

	anys := make([]*codectypes.Any, 0, len(msgs))
	for _, m := range msgs {
		a, err := codectypes.NewAnyWithValue(m)
		if err != nil {
			return nil, fmt.Errorf("packing %T: %w", m, err)
		}
		anys = append(anys, a)
	}
	// The relayer parses this as cosmos.tx.v1beta1.TxBody, re-wraps the
	// messages into its own TxBuilder and signs with its own key — which is why
	// every message above carries the relayer's address as signer.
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
	var any codectypes.Any
	if err := any.Unmarshal(res.Response.Value); err != nil {
		return 0, fmt.Errorf("unmarshal client state any: %w", err)
	}
	var cs qbfttypes.ClientState
	if err := cs.Unmarshal(any.Value); err != nil {
		return 0, fmt.Errorf("unmarshal client state: %w", err)
	}
	return cs.LatestHeight, nil
}
