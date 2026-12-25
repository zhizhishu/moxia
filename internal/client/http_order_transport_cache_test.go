package client

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type orderCacheTrackingConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *orderCacheTrackingConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func startOrderCacheKeepAliveServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				for {
					lines, err := readHTTP1HeaderBlock(br)
					if err != nil {
						return
					}
					discardCapturedBody(br, lines)
					if _, err := conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: keep-alive\r\n\r\nok")); err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func newOrderCacheTestTransport(t *testing.T) (*faceKeyedPlainTransport, *[]*orderCacheTrackingConn, *sync.Mutex) {
	t.Helper()
	base, err := clonedDefaultTransport()
	if err != nil {
		t.Fatalf("clonedDefaultTransport: %v", err)
	}
	base.Proxy = nil
	inner := base.DialContext
	if inner == nil {
		inner = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	var mu sync.Mutex
	var conns []*orderCacheTrackingConn
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := inner(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		tracked := &orderCacheTrackingConn{Conn: conn}
		mu.Lock()
		conns = append(conns, tracked)
		mu.Unlock()
		return tracked, nil
	}
	return newFaceKeyedPlainTransport(base), &conns, &mu
}

func TestPlainHTTP1OrderTransportCacheBoundedAndClosesEvictedIdle(t *testing.T) {
	addr := startOrderCacheKeepAliveServer(t)
	rt, conns, connsMu := newOrderCacheTestTransport(t)
	client := &http.Client{Transport: rt, Timeout: 5 * time.Second}

	do := func(i int, pinned bool) {
		t.Helper()
		order := []string{"Content-Type", "X-Order-" + strconv.Itoa(i), "User-Agent"}
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/responses", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Order-"+strconv.Itoa(i), "1")
		req.Header.Set("User-Agent", "ua-test")
		if pinned {
			req = req.WithContext(WithClientHeaderOrder(req.Context(), order))
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	do(0, true)
	rt.mu.Lock()
	if len(rt.byOrder) != 1 {
		rt.mu.Unlock()
		t.Fatalf("order transports after first request = %d, want 1", len(rt.byOrder))
	}
	var firstKey string
	for key := range rt.byOrder {
		firstKey = key
	}
	rt.mu.Unlock()
	connsMu.Lock()
	if len(*conns) != 1 {
		connsMu.Unlock()
		t.Fatalf("dialed connections after first request = %d, want 1", len(*conns))
	}
	firstConn := (*conns)[0]
	connsMu.Unlock()

	for i := 1; i <= plainTransportOrderCacheLimit+8; i++ {
		do(i, true)
		if got := lenOrderCache(rt); got > plainTransportOrderCacheLimit {
			t.Fatalf("order transports after request %d = %d, cap %d", i, got, plainTransportOrderCacheLimit)
		}
	}

	rt.mu.Lock()
	_, firstStillCached := rt.byOrder[firstKey]
	cacheSize := len(rt.byOrder)
	rt.mu.Unlock()
	if cacheSize > plainTransportOrderCacheLimit {
		t.Fatalf("order transport cache = %d, cap %d", cacheSize, plainTransportOrderCacheLimit)
	}
	if firstStillCached {
		t.Fatalf("oldest order transport %q must be evicted", firstKey)
	}
	if !firstConn.closed.Load() {
		t.Fatal("evicted transport's idle connection was not closed")
	}

	// Unpinned (auto/ordinary) requests must keep using the face-keyed pool and
	// never create an order-cache entry.
	before := cacheSize
	do(999, false)
	if got := lenOrderCache(rt); got != before {
		t.Fatalf("unpinned request changed order cache from %d to %d", before, got)
	}
}

func lenOrderCache(rt *faceKeyedPlainTransport) int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return len(rt.byOrder)
}

