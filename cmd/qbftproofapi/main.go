// Command qbftproofapi is the proof-API shim that lets cosmos/ibc-relayer
// drive the cbdc-node <-> Besu corridor (DEC-18) without upstream's proof
// machinery knowing anything about QBFT or the attestation pilot.
//
// The relayer calls exactly one RPC — proofapi.ProofApiService/RelayByTx — and
// signs/broadcasts whatever comes back itself. So this process is a pure
// translator:
//
//   - Besu -> cbdc-node: build the UNSIGNED cosmos TxBody carrying
//     [MsgUpdateClient..., MsgRecvPacket...], proofs from x/qbftclient/prover
//     (shared with cmd/qbftrelay via relaytx). The signer field inside each
//     message must be the RELAYER's bech32 address: upstream signs the tx with
//     its own key and never rewrites message signers, and the SDK requires
//     msg-signer == tx-signer. Hence -signer is an address, not a key.
//   - cbdc-node -> Besu: build ICS26Router multicall calldata
//     [updateClient, recvPacket...], attestations fetched from the attestor
//     sidecar's AggregatorService. The sidecar verifies against its own
//     cbdc-node view before signing, so nothing a caller sends here can smuggle
//     in a commitment.
//
// Like the rest of the corridor tooling this holds NO keys of any kind (DEC-7):
// not the attestor's, not the relayer's, not the chain's.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"

	"github.com/peersyst/cbdc-node/app"
	"github.com/peersyst/cbdc-node/x/qbftclient"
	"github.com/peersyst/cbdc-node/x/qbftclient/attestor/aggregatorpb"
	"github.com/peersyst/cbdc-node/x/qbftclient/proofapipb"

	"github.com/cosmos/cosmos-sdk/codec"
)

type config struct {
	listen       string
	besuRPC      string
	cbdcRPC      string
	attestorGRPC string
	router       common.Address
	cbdcChainID  string // relayer's chain_id string for cbdc-node
	besuChainID  string // relayer's chain_id string for Besu ("1337", decimal)
	cbdcClient   string // client id on cbdc-node tracking Besu
	besuClient   string // client id on Besu tracking cbdc-node
	evmChainID   uint64 // cbdc-node EVM chain id, for the tx encoding config
	signer       string // the RELAYER's bech32 address on cbdc-node
}

func main() {
	var routerHex string
	cfg := config{}
	flag.StringVar(&cfg.listen, "listen", "127.0.0.1:8888", "gRPC listen address (relayer's ibcv2_proof_api.grpc_address)")
	flag.StringVar(&cfg.besuRPC, "besu-rpc", "http://127.0.0.1:8645", "Besu JSON-RPC")
	flag.StringVar(&cfg.cbdcRPC, "cbdc-rpc", "http://127.0.0.1:26657", "cbdc-node CometBFT RPC")
	flag.StringVar(&cfg.attestorGRPC, "attestor-grpc", "127.0.0.1:8091", "attestor sidecar AggregatorService")
	flag.StringVar(&routerHex, "router", "", "ICS26Router address on Besu")
	flag.StringVar(&cfg.cbdcChainID, "cbdc-chain-id", "cbdc-honduras_5040000-1", "cosmos chain id as configured in the relayer")
	flag.StringVar(&cfg.besuChainID, "besu-chain-id", "1337", "Besu chain id as configured in the relayer (decimal)")
	flag.StringVar(&cfg.cbdcClient, "cbdc-client", "qbftclient-0", "client id on cbdc-node")
	flag.StringVar(&cfg.besuClient, "besu-client", "client-1", "client id on Besu")
	flag.Uint64Var(&cfg.evmChainID, "evm-chain-id", 5040000, "cbdc-node EVM chain id for the tx encoding config")
	flag.StringVar(&cfg.signer, "signer", "", "bech32 address the RELAYER signs with on cbdc-node")
	flag.Parse()

	if routerHex == "" || cfg.signer == "" {
		fmt.Fprintln(os.Stderr, "required: -router -signer")
		flag.Usage()
		os.Exit(2)
	}
	cfg.router = common.HexToAddress(routerHex)

	encCfg := app.MakeEncodingConfig(cfg.evmChainID)
	// MakeEncodingConfig wires the EVM interfaces only; the IBC v2 messages and
	// the QBFT client types both have to be registered before Any-packing works.
	channeltypesv2.RegisterInterfaces(encCfg.InterfaceRegistry)
	clienttypes.RegisterInterfaces(encCfg.InterfaceRegistry)
	qbftclient.RegisterInterfaces(encCfg.InterfaceRegistry)

	cbdc, err := rpchttp.New(cfg.cbdcRPC, "/websocket")
	if err != nil {
		log.Fatalf("cbdc rpc: %v", err)
	}

	attConn, err := grpc.NewClient(cfg.attestorGRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("attestor grpc: %v", err)
	}
	defer attConn.Close()

	s := &server{
		cfg:      cfg,
		cdc:      encCfg.Codec,
		cbdc:     cbdc,
		attestor: aggregatorpb.NewAggregatorServiceClient(attConn),
	}

	lis, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.listen, err)
	}
	grpcSrv := grpc.NewServer()
	proofapipb.RegisterProofApiServiceServer(grpcSrv, s)
	// Reflection so grpcurl can poke the shim without vendored descriptors.
	reflection.Register(grpcSrv)
	log.Printf("qbftproofapi on %s", cfg.listen)
	log.Printf("  %s -> %s : unsigned TxBody, proofs via x/qbftclient/prover, msgs signed by %s", cfg.besuChainID, cfg.cbdcChainID, cfg.signer)
	log.Printf("  %s -> %s : ICS26Router multicall via attestor at %s", cfg.cbdcChainID, cfg.besuChainID, cfg.attestorGRPC)
	if err := grpcSrv.Serve(lis); err != nil {
		log.Fatalf("serve: %v", err)
	}
}

type server struct {
	cfg      config
	cdc      codec.Codec
	cbdc     *rpchttp.HTTP
	attestor aggregatorpb.AggregatorServiceClient
}

// RelayByTx is the one method cosmos/ibc-relayer invokes. Dispatch is on the
// exact chain_id strings the relayer was configured with.
func (s *server) RelayByTx(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	// The recv/ack/timeout shapes share one RPC and, for acks and timeouts, the
	// same (src,dst) pair as the opposite recv direction. They are told apart by
	// which fields are set (see upstream batch_ack_packet.go / timeout_packet.go):
	// timeouts fill timeout_tx_ids, acks fill dst_packet_sequences only. This
	// shim is recv-only — the relayer config disables acks, and timeouts are
	// avoided with generous packet timeouts — so anything else is refused
	// loudly rather than mis-relayed as a receive.
	if len(req.GetTimeoutTxIds()) > 0 {
		return nil, status.Error(codes.Unimplemented, "timeout relaying is not supported by this shim")
	}
	if len(req.GetDstPacketSequences()) > 0 && len(req.GetSrcPacketSequences()) == 0 {
		return nil, status.Error(codes.Unimplemented, "ack relaying is not supported by this shim")
	}
	if len(req.GetSourceTxIds()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "no source_tx_ids")
	}

	switch {
	case req.GetSrcChain() == s.cfg.besuChainID && req.GetDstChain() == s.cfg.cbdcChainID:
		resp, err := s.inbound(ctx, req)
		logOutcome("recv "+s.cfg.besuChainID+"->"+s.cfg.cbdcChainID, req, err)
		return resp, err
	case req.GetSrcChain() == s.cfg.cbdcChainID && req.GetDstChain() == s.cfg.besuChainID:
		resp, err := s.outbound(ctx, req)
		logOutcome("recv "+s.cfg.cbdcChainID+"->"+s.cfg.besuChainID, req, err)
		return resp, err
	default:
		return nil, status.Errorf(codes.NotFound, "unknown chain pair (%q, %q)", req.GetSrcChain(), req.GetDstChain())
	}
}

func logOutcome(dir string, req *proofapipb.RelayByTxRequest, err error) {
	if err != nil {
		log.Printf("%s seqs=%v: %v", dir, req.GetSrcPacketSequences(), err)
		return
	}
	log.Printf("%s seqs=%v: ok (%d txs)", dir, req.GetSrcPacketSequences(), len(req.GetSourceTxIds()))
}

// CreateClient, UpdateClient and Info exist in upstream's proto but are never
// invoked by the relayer at runtime; verified against its source.
func (s *server) CreateClient(context.Context, *proofapipb.CreateClientRequest) (*proofapipb.CreateClientResponse, error) {
	return nil, status.Error(codes.Unimplemented, "CreateClient is not implemented")
}

func (s *server) UpdateClient(context.Context, *proofapipb.UpdateClientRequest) (*proofapipb.UpdateClientResponse, error) {
	return nil, status.Error(codes.Unimplemented, "UpdateClient is not implemented")
}

func (s *server) Info(context.Context, *proofapipb.InfoRequest) (*proofapipb.InfoResponse, error) {
	return nil, status.Error(codes.Unimplemented, "Info is not implemented")
}
