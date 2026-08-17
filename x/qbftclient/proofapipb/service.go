// This file is written by hand but mirrors protoc-gen-go-grpc's output shape,
// because the proto-builder image ships protoc-gen-go without the grpc plugin.
// That shape is the point: it must stay diffable against what the generator
// would emit, so the handler signatures keep `srv any` before `ctx` and the
// service descriptor keeps its generated `Xxx_ServiceDesc` name. revive objects
// to both; matching upstream codegen wins over house style here.
//
//nolint:revive,stylecheck // mirrors protoc-gen-go-grpc output; see note above
package proofapipb

// gRPC glue for ProofApiService, hand-written because the proto-builder image
// ships protoc-gen-go but not protoc-gen-go-grpc (same situation as
// attestor/aggregatorpb). Method and service names must match upstream
// cosmos/ibc-relayer's generated client byte for byte — the relayer dials
// "/proofapi.ProofApiService/RelayByTx" — so they are spelled out here rather
// than derived.

import (
	context "context"

	grpc "google.golang.org/grpc"
)

const serviceName = "proofapi.ProofApiService"

// ProofApiServiceServer is the server API for ProofApiService.
//
// cosmos/ibc-relayer only ever invokes RelayByTx at runtime; the other three
// methods exist so the service surface matches upstream's proto, and a server
// is free to reject them with codes.Unimplemented.
type ProofApiServiceServer interface {
	RelayByTx(context.Context, *RelayByTxRequest) (*RelayByTxResponse, error)
	CreateClient(context.Context, *CreateClientRequest) (*CreateClientResponse, error)
	UpdateClient(context.Context, *UpdateClientRequest) (*UpdateClientResponse, error)
	Info(context.Context, *InfoRequest) (*InfoResponse, error)
}

// RegisterProofApiServiceServer registers an implementation with a gRPC server.
func RegisterProofApiServiceServer(s grpc.ServiceRegistrar, srv ProofApiServiceServer) {
	s.RegisterService(&ProofApiService_ServiceDesc, srv)
}

func handlerRelayByTx(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(RelayByTxRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(ProofApiServiceServer).RelayByTx(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/RelayByTx"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(ProofApiServiceServer).RelayByTx(ctx, req.(*RelayByTxRequest))
	})
}

func handlerCreateClient(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(CreateClientRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(ProofApiServiceServer).CreateClient(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/CreateClient"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(ProofApiServiceServer).CreateClient(ctx, req.(*CreateClientRequest))
	})
}

func handlerUpdateClient(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(UpdateClientRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(ProofApiServiceServer).UpdateClient(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/UpdateClient"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(ProofApiServiceServer).UpdateClient(ctx, req.(*UpdateClientRequest))
	})
}

func handlerInfo(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(InfoRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(ProofApiServiceServer).Info(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/Info"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(ProofApiServiceServer).Info(ctx, req.(*InfoRequest))
	})
}

// ProofApiService_ServiceDesc is the grpc.ServiceDesc for ProofApiService.
var ProofApiService_ServiceDesc = grpc.ServiceDesc{
	ServiceName: serviceName,
	HandlerType: (*ProofApiServiceServer)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "RelayByTx", Handler: handlerRelayByTx},
		{MethodName: "CreateClient", Handler: handlerCreateClient},
		{MethodName: "UpdateClient", Handler: handlerUpdateClient},
		{MethodName: "Info", Handler: handlerInfo},
	},
	Streams:  []grpc.StreamDesc{},
	Metadata: "proofapi/proofapi.proto",
}
