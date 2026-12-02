package xsse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
)

// streamEndAlias exercises errors.Is independently of the displayed message.
type streamEndAlias struct{ target error }

func (e streamEndAlias) Error() string        { return "stream ended" }
func (e streamEndAlias) Is(target error) bool { return target == e.target }

func TestIsBenignUpstreamStreamEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"eof", io.EOF, true},
		{"unexpected eof", io.ErrUnexpectedEOF, true},
		{"eof alias", streamEndAlias{io.EOF}, true},
		{"unexpected eof alias", streamEndAlias{io.ErrUnexpectedEOF}, true},
		{"wrapped eof", fmt.Errorf("read: %w", io.EOF), true},
		{"wrapped unexpected eof", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), true},
		{"sse end", errors.New("go-sse: unexpected end of input"), true},
		{"uppercase sse end", errors.New("UNEXPECTED END OF INPUT"), true},
		{"uppercase eof", errors.New("read: EOF"), true},
		// Preserve the existing substring rule, not just standalone EOF tokens.
		{"embedded eof", errors.New("prefixEOFsuffix"), true},
		{"canceled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"other", errors.New("connection reset by peer"), false},
		{"empty", errors.New(""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsBenignUpstreamStreamEnd(tc.err); got != tc.want {
				t.Fatalf("IsBenignUpstreamStreamEnd(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}
