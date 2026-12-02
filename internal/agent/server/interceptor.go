package server

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// RequestIDKey is the gRPC metadata key that carries the caller's request ID.
const RequestIDKey = "x-request-id"

// UnaryInterceptor logs every call and converts panics into INTERNAL errors.
func UnaryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		attrs := []any{slog.String("method", info.FullMethod)}
		if id := requestID(ctx); id != "" {
			attrs = append(attrs, slog.String("requestID", id))
		}

		start := time.Now()
		resp, err := callRecovering(ctx, logger, req, handler, attrs)
		attrs = append(attrs,
			slog.String("code", status.Code(err).String()),
			slog.Duration("duration", time.Since(start)),
		)

		if err != nil {
			logger.WarnContext(ctx, "request failed", append(attrs, slog.String("error", err.Error()))...)
		} else {
			logger.InfoContext(ctx, "request succeeded", attrs...)
		}

		return resp, err
	}
}

func callRecovering(
	ctx context.Context,
	logger *slog.Logger,
	req any,
	handler grpc.UnaryHandler,
	attrs []any,
) (resp any, err error) { //nolint:nonamedreturns // recover can only replace results through named returns.
	defer func() {
		if r := recover(); r != nil {
			logger.ErrorContext(ctx, "handler panicked", append(attrs, slog.Any("panic", r))...)
			resp, err = nil, status.Error(codes.Internal, "internal error")
		}
	}()

	return handler(ctx, req)
}

func requestID(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}

	if ids := md.Get(RequestIDKey); len(ids) > 0 {
		return ids[0]
	}

	return ""
}
