// Package agentclient connects the controller to the agents of the configured backends.
package agentclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/mtls"
	"github.com/bear-san/csi-winsrv-iscsi/internal/requestid"
)

// ErrUnknownBackend is returned for a backend name that is not configured.
var ErrUnknownBackend = errors.New("unknown backend")

// RequestIDKey is the gRPC metadata key the agent reads the request ID from.
const RequestIDKey = "x-request-id"

// Agent is the agent of one backend.
type Agent struct {
	Client agentv1.AgentServiceClient
	// Portals override the portals reported by the agent when not empty.
	Portals []string
}

// Set holds a connection to every configured backend.
type Set struct {
	agents map[string]Agent
	conns  []*grpc.ClientConn
}

// Dial prepares connections to all backends in cfg. Connections are established lazily,
// so an unreachable agent does not prevent the controller from starting.
func Dial(cfg *Config, logger *slog.Logger, opts ...grpc.DialOption) (*Set, error) {
	s := &Set{agents: make(map[string]Agent, len(cfg.Backends))}

	for _, b := range cfg.Backends {
		tlsCfg, err := mtls.NewClientConfig(mtls.ClientFiles{
			CertFile: b.TLS.CertFile,
			KeyFile:  b.TLS.KeyFile,
			CAFile:   b.TLS.CAFile,
		}, b.ServerName, logger)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("backend %s: %w", b.Name, err), s.Close())
		}

		dialOpts := append([]grpc.DialOption{
			grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
			grpc.WithChainUnaryInterceptor(PropagateRequestID),
		}, opts...)

		conn, err := grpc.NewClient(b.Endpoint, dialOpts...)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("backend %s: %w", b.Name, err), s.Close())
		}

		s.conns = append(s.conns, conn)
		s.agents[b.Name] = Agent{Client: agentv1.NewAgentServiceClient(conn), Portals: slices.Clone(b.Portals)}
	}

	return s, nil
}

// NewSet returns a Set over existing clients, for callers that manage connections themselves.
func NewSet(agents map[string]Agent) *Set {
	return &Set{agents: agents}
}

// Resolve returns the agent of backend.
func (s *Set) Resolve(backend string) (Agent, error) {
	a, ok := s.agents[backend]
	if !ok {
		return Agent{}, fmt.Errorf("%w: %q", ErrUnknownBackend, backend)
	}

	return a, nil
}

// Backends returns the configured backend names in sorted order.
func (s *Set) Backends() []string {
	return slices.Sorted(maps.Keys(s.agents))
}

// Close closes all connections.
func (s *Set) Close() error {
	var errs []error

	for _, c := range s.conns {
		errs = append(errs, c.Close())
	}

	return errors.Join(errs...)
}

// PropagateRequestID forwards the request ID in ctx so that agent logs can be correlated with controller logs.
func PropagateRequestID(
	ctx context.Context,
	method string,
	req, reply any,
	cc *grpc.ClientConn,
	invoker grpc.UnaryInvoker,
	opts ...grpc.CallOption,
) error {
	if id := requestid.From(ctx); id != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, RequestIDKey, id)
	}

	return invoker(ctx, method, req, reply, cc, opts...)
}
