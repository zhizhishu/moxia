package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func TestInboundFailureStatusWrappedErrors(t *testing.T) {
	for _, tc := range []struct {
		stage string
		err   error
		want  int
	}{
		{"read", &http.MaxBytesError{Limit: 128}, 413},
		{"read", context.Canceled, 499},
		{"read", context.DeadlineExceeded, 400},
		{"read", io.EOF, 400},
		{"read", io.ErrUnexpectedEOF, 400},
		{"read", errors.New("private read detail"), 500},
		{"parse", &json.SyntaxError{}, 400},
		{"parse", &json.UnmarshalTypeError{Type: reflect.TypeOf("")}, 400},
		{"parse", errors.New("invalid content type"), 400},
		{"parse", errors.New("internal conversion fault"), 500},
	} {
		if got := inboundFailureStatus(tc.stage, fmt.Errorf("adapter: %w", tc.err)); got != tc.want {
			t.Errorf("%s %T: status = %d, want %d", tc.stage, tc.err, got, tc.want)
		}
	}
}

func TestInboundRejectionsAuditMatchesClient(t *testing.T) {
	const private = "PRIVATE_INPUT_CANARY"
	for _, tc := range []struct {
		name string
		body io.Reader
		want int
	}{
		{"canceled", iotest.ErrReader(context.Canceled), 499},
		{"deadline", iotest.ErrReader(context.DeadlineExceeded), 400},
		{"truncated", iotest.ErrReader(io.ErrUnexpectedEOF), 400},
		{"too-large", iotest.ErrReader(&http.MaxBytesError{Limit: 10}), 413},
		{"empty", strings.NewReader(""), 400},
		{"bad-json", strings.NewReader(`{"PRIVATE_INPUT_CANARY":`), 400},
		{"wrong-type", strings.NewReader(`{"model":{"PRIVATE_INPUT_CANARY":true}}`), 400},
		{"unknown-read", iotest.ErrReader(errors.New(private)), 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayErrorDB(t)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", tc.body)
			c.Request.Header.Set("User-Agent", "inbound-audit-fixture/"+tc.name)
			if tc.want == 499 {
				canceled, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(canceled)
			}
			if _, _, err := parseRequest(inbound.InboundTypeOpenAIChat, c); err == nil || rec.Code != tc.want || strings.Contains(rec.Body.String(), private) {
				t.Fatalf("unexpected inbound rejection: status=%d", rec.Code)
			}
			rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
			if err != nil {
				t.Fatal(err)
			}
			matches := 0
			for _, row := range rows {
				if row.RequestUserAgent == "inbound-audit-fixture/"+tc.name {
					matches++
					if row.ErrorStatus != tc.want || row.TotalAttempts != 0 || strings.Contains(row.Error, private) ||
						!strings.Contains(row.ErrorStrategy, "upstream_forwarded=false") {
						t.Fatal("unexpected pre-routing audit fields")
					}
				}
			}
			if matches != 1 {
				t.Fatalf("matching audit rows=%d", matches)
			}
		})
	}
}
