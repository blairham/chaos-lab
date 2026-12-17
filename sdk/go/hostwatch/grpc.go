// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package hostwatch

import (
	"context"
	"strings"

	"google.golang.org/grpc"
)

// GRPCServer is a go-plugin ServeConfig.GRPCServer whose chaos-lab handlers
// (the chaoslab proto package's services) run under Call: a handler's context
// is canceled when the host is gone, and the hooks wait for it to return.
// go-plugin's own services on the same server (its stdio and broker streams
// live as long as the plugin) are left alone. The SDKs' serve helpers use it.
func GRPCServer(opts []grpc.ServerOption) *grpc.Server {
	return grpc.NewServer(append(opts,
		grpc.ChainUnaryInterceptor(unary),
		grpc.ChainStreamInterceptor(stream),
	)...)
}

// ours is the method prefix of the services this watch tracks.
const ours = "/chaoslab."

func unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
	if !strings.HasPrefix(info.FullMethod, ours) {
		return h(ctx, req)
	}
	ctx, done := Call(ctx)
	defer done()
	return h(ctx, req)
}

func stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
	if !strings.HasPrefix(info.FullMethod, ours) {
		return h(srv, ss)
	}
	ctx, done := Call(ss.Context())
	defer done()
	return h(srv, &callStream{ServerStream: ss, ctx: ctx})
}

// callStream is a ServerStream whose Context is the call's.
type callStream struct {
	grpc.ServerStream
	ctx context.Context //nolint:containedctx // the stream's own context, replaced
}

func (s *callStream) Context() context.Context { return s.ctx }
