package client

import (
	"context"
	"net"
	"net/http"
	"strings"
)

type clientHeaderOrderKey struct{}

// WithClientHeaderOrder attaches a per-request HTTP/1.1 wire header order to
// ctx. Names are emitted with the exact spelling supplied here (case included);
// matching against the serialized block is case-insensitive. The slice is
// copied so callers cannot mutate a transport-cached signature later.
func WithClientHeaderOrder(ctx context.Context, names []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cleaned := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name != "" {
			cleaned = append(cleaned, name)
		}
	}
	if len(cleaned) == 0 {
		return ctx
	}
	return context.WithValue(ctx, clientHeaderOrderKey{}, cleaned)
}

func clientHeaderOrderFromContext(ctx context.Context) ([]string, bool) {
	if ctx == nil {
		return nil, false
	}
	names, ok := ctx.Value(clientHeaderOrderKey{}).([]string)
	if !ok || len(names) == 0 {
		return nil, false
	}
	return names, true
}

// HasClientHeaderOrder reports whether the request pinned an explicit wire
// header order. The relay uses it to skip unrelated key-casing rewrites.
func HasClientHeaderOrder(ctx context.Context) bool {
	_, ok := clientHeaderOrderFromContext(ctx)
	return ok
}

func plainHTTP1OrderingDialWithOrder(
	inner func(ctx context.Context, network, addr string) (net.Conn, error),
	order []string,
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if inner == nil {
		inner = (&net.Dialer{}).DialContext
	}
	fixed := append([]string(nil), order...)
	orderFn := func(method, _ string) []string {
		if strings.EqualFold(method, http.MethodConnect) {
			return nil
		}
		if !upstreamHTTP1HeaderOrderEnabled() {
			return nil
		}
		return fixed
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := inner(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return newOrderedRequestConn(conn, orderFn), nil
	}
}
