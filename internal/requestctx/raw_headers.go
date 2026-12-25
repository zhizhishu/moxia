package requestctx

import "context"

type rawHeaderNamesKey struct{}

// WithRawHeaderNames carries the inbound client's original header-name sequence
// (order and casing, duplicates included) from the HTTP listener bridge to the
// relay data plane. The slice is copied so later middleware cannot mutate it.
func WithRawHeaderNames(ctx context.Context, names []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(names) == 0 {
		return ctx
	}
	copied := append([]string(nil), names...)
	return context.WithValue(ctx, rawHeaderNamesKey{}, copied)
}

// RawHeaderNamesFromContext returns the original inbound header-name sequence
// captured for this request, when the listener bridge provided one.
func RawHeaderNamesFromContext(ctx context.Context) ([]string, bool) {
	if ctx == nil {
		return nil, false
	}
	names, ok := ctx.Value(rawHeaderNamesKey{}).([]string)
	if !ok || len(names) == 0 {
		return nil, false
	}
	return names, true
}
