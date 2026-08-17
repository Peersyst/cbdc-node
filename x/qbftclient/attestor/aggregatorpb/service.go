// This file is written by hand but mirrors protoc-gen-go-grpc's output shape,
// because the proto-builder image ships protoc-gen-go without the grpc plugin.
// That shape is the point: it must stay diffable against what the generator
// would emit, so the handler signatures keep `srv any` before `ctx` and the
// service descriptor keeps its generated `Xxx_ServiceDesc` name. revive objects
// to both; matching upstream codegen wins over house style here.
//
//nolint:revive,stylecheck // mirrors protoc-gen-go-grpc output; see note above
package aggregatorpb

// gRPC glue for AggregatorService, hand-written because the proto-builder image
// ships protoc-gen-go but not protoc-gen-go-grpc. The service has exactly one
// method, so the generated equivalent would be this.
//
// This is the interface upstream's `cosmos-to-eth` calls in Attested mode to
// collect signatures for the outbound leg. Implementing it is what lets
// cosmos/ibc-relayer drive that direction without a first-party relayer.

import (
	context "context"

	grpc "google.golang.org/grpc"
)

const serviceName = "aggregator.AggregatorService"

// AggregatorServiceServer is the server API for AggregatorService.
type AggregatorServiceServer interface {
	GetAttestations(context.Context, *GetAttestationsRequest) (*GetAttestationsResponse, error)
}

// AggregatorServiceClient is the client API for AggregatorService.
type AggregatorServiceClient interface {
	GetAttestations(ctx context.Context, in *GetAttestationsRequest, opts ...grpc.CallOption) (*GetAttestationsResponse, error)
}

type aggregatorServiceClient struct{ cc grpc.ClientConnInterface }

// NewAggregatorServiceClient returns a client for AggregatorService.
func NewAggregatorServiceClient(cc grpc.ClientConnInterface) AggregatorServiceClient {
	return &aggregatorServiceClient{cc}
}

func (c *aggregatorServiceClient) GetAttestations(ctx context.Context, in *GetAttestationsRequest, opts ...grpc.CallOption) (*GetAttestationsResponse, error) {
	out := new(GetAttestationsResponse)
	if err := c.cc.Invoke(ctx, "/"+serviceName+"/GetAttestations", in, out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

// RegisterAggregatorServiceServer registers an implementation with a gRPC server.
func RegisterAggregatorServiceServer(s grpc.ServiceRegistrar, srv AggregatorServiceServer) {
	s.RegisterService(&AggregatorService_ServiceDesc, srv)
}

func handlerGetAttestations(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(GetAttestationsRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(AggregatorServiceServer).GetAttestations(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/GetAttestations"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(AggregatorServiceServer).GetAttestations(ctx, req.(*GetAttestationsRequest))
	})
}

// AggregatorService_ServiceDesc is the grpc.ServiceDesc for AggregatorService.
var AggregatorService_ServiceDesc = grpc.ServiceDesc{
	ServiceName: serviceName,
	HandlerType: (*AggregatorServiceServer)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "GetAttestations", Handler: handlerGetAttestations},
	},
	Streams:  []grpc.StreamDesc{},
	Metadata: "aggregator/aggregator.proto",
}
