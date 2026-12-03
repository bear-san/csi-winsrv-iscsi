package driver

import (
	"context"
	"log/slog"
	"time"

	"github.com/kubernetes-csi/csi-lib-utils/protosanitizer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/bear-san/csi-winsrv-iscsi/internal/requestid"
)

// UnaryInterceptor assigns a request ID, logs every call without secrets, and converts panics into INTERNAL errors.
func UnaryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		id := requestid.New()
		ctx = requestid.With(ctx, id)
		attrs := []any{slog.String("method", info.FullMethod), slog.String("requestID", id)}

		// Stripping secrets formats the whole request, so it is skipped unless it will be logged.
		if logger.Enabled(ctx, slog.LevelDebug) {
			logger.DebugContext(
				ctx,
				"request",
				append(attrs, slog.String("request", protosanitizer.StripSecrets(req).String()))...)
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
