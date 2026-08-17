// Command qbftproofapi is the proof-API shim that lets cosmos/ibc-relayer
// drive the cbdc-node <-> Besu corridor (DEC-18) without upstream's proof
// machinery knowing anything about QBFT or the attestation pilot.
//
// The relayer calls exactly one RPC — proofapi.ProofApiService/RelayByTx — and
// signs/broadcasts whatever comes back itself. So this process is a pure
// translator, in both proof directions and for all three message kinds (recv,
// ack, timeout — acks and timeouts travel AGAINST their packet, so each proof
// direction serves packets sent both ways):
//
//   - proofs FROM Besu (recv of Besu-sent packets; ack/timeout of
//     cbdc-node-sent ones): build the UNSIGNED cosmos TxBody carrying
//     [MsgUpdateClient..., then MsgRecvPacket / MsgAcknowledgement /
//     MsgTimeout...], proofs from x/qbftclient/prover (shared with
//     cmd/qbftrelay via relaytx). The signer field inside each message must be
//     the RELAYER's bech32 address: upstream signs the tx with its own key and
//     never rewrites message signers, and the SDK requires msg-signer ==
//     tx-signer. Hence -signer is an address, not a key.
//   - attestations FROM cbdc-node (recv of cbdc-node-sent packets; ack/timeout
//     of Besu-sent ones): build ICS26Router multicall calldata [updateClient,
//     then recvPacket / ackPacket / timeoutPacket...], attestations fetched
//     from the attestor sidecar — membership over the AggregatorService gRPC,
//     receipt ABSENCE over the sidecar's HTTP /attest/absence, the only
//     surface where non-membership intent is explicit. The sidecar verifies
//     against its own cbdc-node view before signing, so nothing a caller sends
//     here can smuggle in a commitment (or an absence).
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

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/app"
	"github.com/peersyst/cbdc-node/x/qbftclient"
	"github.com/peersyst/cbdc-node/x/qbftclient/attestor/attestorpb"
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
	stateDir     string // durable freeze-guard state (see guard.go)
}

func main() {
	var routerHex string
	cfg := config{}
	flag.StringVar(&cfg.listen, "listen", "127.0.0.1:8888", "gRPC listen address (relayer's ibcv2_proof_api.grpc_address)")
	flag.StringVar(&cfg.besuRPC, "besu-rpc", "http://127.0.0.1:8645", "Besu JSON-RPC")
	flag.StringVar(&cfg.cbdcRPC, "cbdc-rpc", "http://127.0.0.1:26657", "cbdc-node CometBFT RPC")
	flag.StringVar(&cfg.attestorGRPC, "attestor-grpc", "127.0.0.1:8091", "attestor sidecar ibc_attestor.AttestationService")
	flag.StringVar(&routerHex, "router", "", "ICS26Router address on Besu")
	flag.StringVar(&cfg.cbdcChainID, "cbdc-chain-id", "cbdc-honduras_5040000-1", "cosmos chain id as configured in the relayer")
	flag.StringVar(&cfg.besuChainID, "besu-chain-id", "1337", "Besu chain id as configured in the relayer (decimal)")
	flag.StringVar(&cfg.cbdcClient, "cbdc-client", "qbftclient-0", "client id on cbdc-node")
	flag.StringVar(&cfg.besuClient, "besu-client", "client-1", "client id on Besu")
	flag.Uint64Var(&cfg.evmChainID, "evm-chain-id", 5040000, "cbdc-node EVM chain id for the tx encoding config")
	flag.StringVar(&cfg.signer, "signer", "", "bech32 address the RELAYER signs with on cbdc-node")
	// Required, not defaulted: the attestor this process drives is stateless,
	// so these guards are the only thing standing between a re-genesis or a
	// pruned query and an irreversible outcome. A shim that does not know where
	// to keep that record must not start.
	flag.StringVar(&cfg.stateDir, "state-dir", "", "durable guard state (required)")
	flag.Parse()

	if routerHex == "" || cfg.signer == "" || cfg.stateDir == "" {
		fmt.Fprintln(os.Stderr, "required: -router -signer -state-dir")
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
		attestor: attestorpb.NewAttestationServiceClient(attConn),
	}

	// Bind to one chain INSTANCE before anything can be attested. The chain-id
	// check catches a node pointed at the wrong network; block 1's hash catches
	// a re-genesis that kept the id, which the first check cannot see.
	status, err := cbdc.Status(context.Background())
	if err != nil {
		//nolint:gocritic // exiting main; the OS reclaims what the defer would have released
		log.Fatalf("cannot reach cbdc-node at %s: %v", cfg.cbdcRPC, err)
	}
	if got := status.NodeInfo.Network; got != cfg.cbdcChainID {
		log.Fatalf("refusing to start: -cbdc-chain-id %q but the node reports %q", cfg.cbdcChainID, got)
	}
	if err := os.MkdirAll(cfg.stateDir, 0o700); err != nil {
		log.Fatalf("state dir: %v", err)
	}
	b1, err := s.block1Hash(context.Background())
	if err != nil {
		log.Fatalf("cannot read block 1 hash (needed for re-genesis detection): %v", err)
	}
	if err := checkGenesis(cfg.stateDir, cfg.cbdcChainID, b1); err != nil {
		log.Fatalf("refusing to start: %v", err)
	}
	if s.guard, err = openGuardState(cfg.stateDir); err != nil {
		log.Fatalf("guard state: %v", err)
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
	log.Printf("  %s -> %s : unsigned TxBody (recv/ack/timeout), proofs via x/qbftclient/prover, msgs signed by %s", cfg.besuChainID, cfg.cbdcChainID, cfg.signer)
	log.Printf("  %s -> %s : ICS26Router multicall (recv/ack/timeout) via attestor at %s (AttestationService)", cfg.cbdcChainID, cfg.besuChainID, cfg.attestorGRPC)
	log.Printf("  guard: %d attested height(s) known, state %s", len(s.guard.seen), cfg.stateDir)
	if err := grpcSrv.Serve(lis); err != nil {
		log.Fatalf("serve: %v", err)
	}
}

type server struct {
	cfg      config
	cdc      codec.Codec
	cbdc     *rpchttp.HTTP
	attestor attestorpb.AttestationServiceClient
	guard    *guardState
}

// RelayByTx is the one method cosmos/ibc-relayer invokes. Dispatch is on the
// exact chain_id strings the relayer was configured with, then on which
// fields are set.
func (s *server) RelayByTx(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	// The recv/ack/timeout shapes share one RPC, told apart by which fields are
	// set (verified against upstream batch_recv_packet.go, batch_ack_packet.go
	// and timeout_packet.go):
	//
	//   recv:    (src,dst) = (sender, receiver); source_tx_ids are the send
	//            transactions on src_chain, src_packet_sequences set.
	//   ack:     (src,dst) FLIPPED — src_chain is the packet's DESTINATION,
	//            where the ack was written; source_tx_ids are the write-ack
	//            transactions on src_chain, dst_packet_sequences set and
	//            src_packet_sequences empty.
	//   timeout: same flipped pair, but timeout_tx_ids INSTEAD of
	//            source_tx_ids — and they are the ORIGINAL send transactions,
	//            which live on dst_chain, not src_chain.
	//
	// Acks and timeouts therefore always deliver on dst_chain, the chain that
	// SENT the packet: that is where the commitment — and the escrow behind it
	// — waits to be cleared or refunded.
	timeout := len(req.GetTimeoutTxIds()) > 0
	ack := !timeout && len(req.GetDstPacketSequences()) > 0 && len(req.GetSrcPacketSequences()) == 0
	if !timeout && len(req.GetSourceTxIds()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "no source_tx_ids")
	}

	switch {
	case req.GetSrcChain() == s.cfg.besuChainID && req.GetDstChain() == s.cfg.cbdcChainID:
		// Proofs out of Besu, unsigned TxBody to cbdc-node.
		switch {
		case timeout:
			resp, err := s.inboundTimeout(ctx, req)
			logOutcome("timeout ->"+s.cfg.cbdcChainID, req, err)
			return resp, err
		case ack:
			resp, err := s.inboundAck(ctx, req)
			logOutcome("ack ->"+s.cfg.cbdcChainID, req, err)
			return resp, err
		default:
			resp, err := s.inbound(ctx, req)
			logOutcome("recv "+s.cfg.besuChainID+"->"+s.cfg.cbdcChainID, req, err)
			return resp, err
		}
	case req.GetSrcChain() == s.cfg.cbdcChainID && req.GetDstChain() == s.cfg.besuChainID:
		// Attestations out of cbdc-node, ICS26Router calldata to Besu.
		switch {
		case timeout:
			resp, err := s.outboundTimeout(ctx, req)
			logOutcome("timeout ->"+s.cfg.besuChainID, req, err)
			return resp, err
		case ack:
			resp, err := s.outboundAck(ctx, req)
			logOutcome("ack ->"+s.cfg.besuChainID, req, err)
			return resp, err
		default:
			resp, err := s.outbound(ctx, req)
			logOutcome("recv "+s.cfg.cbdcChainID+"->"+s.cfg.besuChainID, req, err)
			return resp, err
		}
	default:
		return nil, status.Errorf(codes.NotFound, "unknown chain pair (%q, %q)", req.GetSrcChain(), req.GetDstChain())
	}
}

func logOutcome(dir string, req *proofapipb.RelayByTxRequest, err error) {
	// Recvs carry their sequences in src_packet_sequences, acks and timeouts in
	// dst_packet_sequences; same for which tx-id field is filled.
	seqs := req.GetSrcPacketSequences()
	if len(seqs) == 0 {
		seqs = req.GetDstPacketSequences()
	}
	txs := len(req.GetSourceTxIds())
	if txs == 0 {
		txs = len(req.GetTimeoutTxIds())
	}
	if err != nil {
		log.Printf("%s seqs=%v: %v", dir, seqs, err)
		return
	}
	log.Printf("%s seqs=%v: ok (%d txs)", dir, seqs, txs)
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
