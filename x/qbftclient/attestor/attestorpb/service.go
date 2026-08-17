// This file is written by hand but mirrors protoc-gen-go-grpc's output shape,
// because the proto-builder image ships protoc-gen-go without the grpc plugin.
// That shape is the point: it must stay diffable against what the generator
// would emit, so the handler signatures keep `srv any` before `ctx` and the
// service descriptor keeps its generated `Xxx_ServiceDesc` name. revive objects
// to both; matching upstream codegen wins over house style here.
//
//nolint:revive,stylecheck // mirrors protoc-gen-go-grpc output; see note above
package attestorpb

// gRPC glue for ibc_attestor.AttestationService, hand-written for the same
// reason aggregatorpb is: the proto-builder image ships protoc-gen-go but not
// protoc-gen-go-grpc.
//
// WHY THIS EXISTS ALONGSIDE aggregatorpb
//
// aggregator.AggregatorService is the THIN interface -- {packets, height} and
// nothing else. It cannot say "attest that this path is EMPTY", which is what a
// timeout needs, so serving it forced receipt absence onto a side-channel HTTP
// endpoint. AttestationService is the attestor's own interface and carries
// CommitmentType, so membership and non-membership travel the same path with
// the intent stated rather than implied.
//
// Both the client and the server halves are here on purpose. cmd/qbftproofapi
// speaks ONLY this protocol, and both sidecars serve it -- cosmos/ibc-attestor
// natively, cmd/qbftattestor via grpc.go. Swapping one for the other is then a
// change of address, not a change of code, in either direction. That matters
// most on the way BACK: a rollback that also needed a protocol revert would be
// a code change made under incident pressure.

import (
	context "context"

	grpc "google.golang.org/grpc"
)

const serviceName = "ibc_attestor.AttestationService"

// AttestationServiceServer is the server API for AttestationService.
type AttestationServiceServer interface {
	StateAttestation(context.Context, *StateAttestationRequest) (*StateAttestationResponse, error)
	PacketAttestation(context.Context, *PacketAttestationRequest) (*PacketAttestationResponse, error)
	LatestHeight(context.Context, *LatestHeightRequest) (*LatestHeightResponse, error)
}

// AttestationServiceClient is the client API for AttestationService.
type AttestationServiceClient interface {
	StateAttestation(ctx context.Context, in *StateAttestationRequest, opts ...grpc.CallOption) (*StateAttestationResponse, error)
	PacketAttestation(ctx context.Context, in *PacketAttestationRequest, opts ...grpc.CallOption) (*PacketAttestationResponse, error)
	LatestHeight(ctx context.Context, in *LatestHeightRequest, opts ...grpc.CallOption) (*LatestHeightResponse, error)
}

type attestationServiceClient struct{ cc grpc.ClientConnInterface }

// NewAttestationServiceClient returns a client for AttestationService.
func NewAttestationServiceClient(cc grpc.ClientConnInterface) AttestationServiceClient {
	return &attestationServiceClient{cc}
}

func (c *attestationServiceClient) StateAttestation(ctx context.Context, in *StateAttestationRequest, opts ...grpc.CallOption) (*StateAttestationResponse, error) {
	out := new(StateAttestationResponse)
	if err := c.cc.Invoke(ctx, "/"+serviceName+"/StateAttestation", in, out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *attestationServiceClient) PacketAttestation(ctx context.Context, in *PacketAttestationRequest, opts ...grpc.CallOption) (*PacketAttestationResponse, error) {
	out := new(PacketAttestationResponse)
	if err := c.cc.Invoke(ctx, "/"+serviceName+"/PacketAttestation", in, out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *attestationServiceClient) LatestHeight(ctx context.Context, in *LatestHeightRequest, opts ...grpc.CallOption) (*LatestHeightResponse, error) {
	out := new(LatestHeightResponse)
	if err := c.cc.Invoke(ctx, "/"+serviceName+"/LatestHeight", in, out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

// RegisterAttestationServiceServer registers an implementation with a gRPC server.
func RegisterAttestationServiceServer(s grpc.ServiceRegistrar, srv AttestationServiceServer) {
	s.RegisterService(&AttestationService_ServiceDesc, srv)
}

func handlerStateAttestation(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(StateAttestationRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(AttestationServiceServer).StateAttestation(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/StateAttestation"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(AttestationServiceServer).StateAttestation(ctx, req.(*StateAttestationRequest))
	})
}

func handlerPacketAttestation(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(PacketAttestationRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(AttestationServiceServer).PacketAttestation(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/PacketAttestation"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(AttestationServiceServer).PacketAttestation(ctx, req.(*PacketAttestationRequest))
	})
}

func handlerLatestHeight(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(LatestHeightRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(AttestationServiceServer).LatestHeight(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/LatestHeight"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(AttestationServiceServer).LatestHeight(ctx, req.(*LatestHeightRequest))
	})
}

// AttestationService_ServiceDesc is the grpc.ServiceDesc for AttestationService.
var AttestationService_ServiceDesc = grpc.ServiceDesc{
	ServiceName: serviceName,
	HandlerType: (*AttestationServiceServer)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "StateAttestation", Handler: handlerStateAttestation},
		{MethodName: "PacketAttestation", Handler: handlerPacketAttestation},
		{MethodName: "LatestHeight", Handler: handlerLatestHeight},
	},
	Streams:  []grpc.StreamDesc{},
	Metadata: "ibc_attestor/ibc_attestor.proto",
}
