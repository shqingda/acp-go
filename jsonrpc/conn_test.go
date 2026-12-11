package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// pipePair connects two Conns back to back.
func pipePair(t *testing.T, a, b Handler) (*Conn, *Conn) {
	t.Helper()
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	ca := NewConn(ar, aw)
	cb := NewConn(br, bw)
	ca.Start(a)
	cb.Start(b)
	t.Cleanup(func() {
		ca.Close()
		cb.Close()
	})
	return ca, cb
}

// rawPeer is the far end of a Conn, driven line by line by the test.
type rawPeer struct {
	t     *testing.T
	w     *io.PipeWriter
	lines *bufio.Reader
}

func newRawPeer(t *testing.T, h Handler) (*Conn, *rawPeer) {
	t.Helper()
	cr, pw := io.Pipe()
	pr, cw := io.Pipe()
	c := NewConn(cr, cw)
	c.Start(h)
	t.Cleanup(func() {
		c.Close()
		pw.Close()
	})
	return c, &rawPeer{t: t, w: pw, lines: bufio.NewReader(pr)}
}

func (p *rawPeer) send(line string) {
	p.t.Helper()
	if _, err := io.WriteString(p.w, line+"\n"); err != nil {
		p.t.Fatalf("send: %v", err)
	}
}

func (p *rawPeer) recv() map[string]any {
	p.t.Helper()
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		l, err := p.lines.ReadString('\n')
		ch <- res{l, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			p.t.Fatalf("recv: %v", r.err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(r.line), &m); err != nil {
			p.t.Fatalf("recv: bad JSON %q: %v", r.line, err)
		}
		return m
	case <-time.After(5 * time.Second):
		p.t.Fatal("recv: timed out")
		return nil
	}
}

func errorCode(t *testing.T, m map[string]any) int {
	t.Helper()
	e, ok := m["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected an error response, got %v", m)
	}
	return int(e["code"].(float64))
}

var echo = HandlerFunc(func(ctx context.Context, req *Request) (any, error) {
	if req.Method == "fail" {
		return nil, NewError(42, "nope").WithData(map[string]int{"x": 1})
	}
	if req.Method == "boom" {
		return nil, errors.New("plain error")
	}
	if req.Method == "panic" {
		panic("oh no")
	}
	return req.Params, nil
})

func TestCallRoundTrip(t *testing.T) {
	a, _ := pipePair(t, echo, echo)
	var got map[string]int
	if err := a.Call(context.Background(), "echo", map[string]int{"n": 7}, &got); err != nil {
		t.Fatal(err)
	}
	if got["n"] != 7 {
		t.Fatalf("got %v", got)
	}
}

func TestCallErrors(t *testing.T) {
	a, _ := pipePair(t, echo, echo)
	ctx := context.Background()

	err := a.Call(ctx, "fail", nil, nil)
	var e *Error
	if !errors.As(err, &e) || e.Code != 42 || string(e.Data) != `{"x":1}` {
		t.Fatalf("fail: got %v", err)
	}
	if ErrorCode(a.Call(ctx, "boom", nil, nil)) != CodeInternalError {
		t.Fatal("plain error should become an internal error")
	}
	if ErrorCode(a.Call(ctx, "panic", nil, nil)) != CodeInternalError {
		t.Fatal("panic should become an internal error")
	}
	// The connection survives a panicking handler.
	if err := a.Call(ctx, "echo", 1, nil); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentCallsPairByID(t *testing.T) {
	// The handler answers in reverse order of arrival, so responses come
	// back out of order and must still reach the right caller.
	const n = 50
	var mu sync.Mutex
	gates := map[int]chan struct{}{}
	for i := 0; i < n; i++ {
		gates[i] = make(chan struct{})
	}
	arrived := make(chan int, n)
	h := HandlerFunc(func(ctx context.Context, req *Request) (any, error) {
		var i int
		json.Unmarshal(req.Params, &i)
		arrived <- i
		mu.Lock()
		g := gates[i]
		mu.Unlock()
		<-g
		return i * 10, nil
	})
	a, _ := pipePair(t, echo, h)

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var got int
			if err := a.Call(context.Background(), "m", i, &got); err != nil {
				errs <- err
				return
			}
			if got != i*10 {
				errs <- fmt.Errorf("call %d got %d", i, got)
			}
		}()
	}
	for i := 0; i < n; i++ {
		<-arrived
	}
	for i := n - 1; i >= 0; i-- {
		close(gates[i])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestStringAndIntIDs(t *testing.T) {
	_, p := newRawPeer(t, echo)
	p.send(`{"jsonrpc":"2.0","id":"abc","method":"echo","params":1}`)
	m := p.recv()
	if m["id"] != "abc" || m["result"] != float64(1) {
		t.Fatalf("got %v", m)
	}
	p.send(`{"jsonrpc":"2.0","id":-5,"method":"echo","params":2}`)
	m = p.recv()
	if m["id"] != float64(-5) || m["result"] != float64(2) {
		t.Fatalf("got %v", m)
	}
}

func TestInvalidMessages(t *testing.T) {
	cases := []struct {
		name string
		line string
		code int
	}{
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"echo"}]`, CodeInvalidRequest},
		{"parse", `{"jsonrpc":`, CodeParseError},
		{"version", `{"jsonrpc":"1.0","id":1,"method":"echo"}`, CodeInvalidRequest},
		{"float id", `{"jsonrpc":"2.0","id":1.5,"method":"echo"}`, CodeInvalidRequest},
		{"bool id", `{"jsonrpc":"2.0","id":true,"method":"echo"}`, CodeInvalidRequest},
		{"null id request", `{"jsonrpc":"2.0","id":null,"method":"echo"}`, CodeInvalidRequest},
		{"no method", `{"jsonrpc":"2.0","id":3}`, CodeInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, p := newRawPeer(t, echo)
			p.send(tc.line)
			m := p.recv()
			if got := errorCode(t, m); got != tc.code {
				t.Fatalf("code %d, want %d (%v)", got, tc.code, m)
			}
		})
	}
}

func TestResultNullIsWritten(t *testing.T) {
	_, p := newRawPeer(t, HandlerFunc(func(context.Context, *Request) (any, error) { return nil, nil }))
	p.send(`{"jsonrpc":"2.0","id":1,"method":"x"}`)
	m := p.recv()
	if v, ok := m["result"]; !ok || v != nil {
		t.Fatalf("want result:null, got %v", m)
	}
}

func TestNotificationsInOrderAndBeforeLaterRequests(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	h := HandlerFunc(func(ctx context.Context, req *Request) (any, error) {
		if req.IsNotification() {
			time.Sleep(time.Millisecond) // widen any race window
			mu.Lock()
			seen = append(seen, string(req.Params))
			mu.Unlock()
			return nil, nil
		}
		mu.Lock()
		defer mu.Unlock()
		return len(seen), nil
	})
	a, _ := pipePair(t, echo, h)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		if err := a.Notify(ctx, "n", i); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := a.Call(ctx, "count", nil, &count); err != nil {
		t.Fatal(err)
	}
	if count != 20 {
		t.Fatalf("request saw %d notifications, want 20", count)
	}
	for i, s := range seen {
		if s != fmt.Sprint(i) {
			t.Fatalf("notification %d was %s: out of order: %v", i, s, seen)
		}
	}
}

func TestCallFromNotificationHandlerDoesNotDeadlock(t *testing.T) {
	var a *Conn
	done := make(chan error, 1)
	ha := HandlerFunc(func(ctx context.Context, req *Request) (any, error) {
		if req.IsNotification() {
			var v int
			done <- a.Call(ctx, "echo", 1, &v)
		}
		return nil, nil
	})
	a, b := pipePair(t, ha, echo)
	if err := b.Notify(context.Background(), "ping", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock")
	}
}

func TestCancelSendsCancelRequest(t *testing.T) {
	started := make(chan struct{})
	result := make(chan error, 1)
	h := HandlerFunc(func(ctx context.Context, req *Request) (any, error) {
		close(started)
		<-ctx.Done()
		result <- ctx.Err()
		return nil, ctx.Err()
	})
	a, _ := pipePair(t, echo, h)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- a.Call(ctx, "slow", nil, nil) }()
	<-started
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("Call returned %v", err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("handler ctx: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler was not cancelled")
	}
}

func TestCancelledHandlerRepliesRequestCancelled(t *testing.T) {
	started := make(chan struct{})
	_, p := newRawPeer(t, HandlerFunc(func(ctx context.Context, req *Request) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	p.send(`{"jsonrpc":"2.0","id":"r1","method":"slow"}`)
	<-started
	p.send(`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"r1"}}`)
	m := p.recv()
	if m["id"] != "r1" || errorCode(t, m) != CodeRequestCancelled {
		t.Fatalf("got %v", m)
	}
	// A cancel for an unknown ID is ignored, and the connection still works.
	p.send(`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":99}}`)
}

func TestEOFFailsPendingCalls(t *testing.T) {
	c, p := newRawPeer(t, echo)
	errc := make(chan error, 1)
	go func() { errc <- c.Call(context.Background(), "x", nil, nil) }()
	p.recv() // the request reached the peer
	p.w.Close()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending call not failed")
	}
	if err := c.Wait(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Wait: %v", err)
	}
	if err := c.Call(context.Background(), "x", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("call after close: %v", err)
	}
}

func TestLargeMessage(t *testing.T) {
	a, _ := pipePair(t, echo, echo)
	big := strings.Repeat("x\n\"é", 100_000) // well past bufio.Scanner's 64 KiB
	var got string
	if err := a.Call(context.Background(), "echo", big, &got); err != nil {
		t.Fatal(err)
	}
	if got != big {
		t.Fatal("large payload corrupted")
	}
}

func TestIDJSON(t *testing.T) {
	for _, s := range []string{`1`, `-3`, `"a"`, `""`} {
		var id ID
		if err := json.Unmarshal([]byte(s), &id); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		b, _ := json.Marshal(id)
		if string(b) != s {
			t.Fatalf("round trip %s -> %s", s, b)
		}
	}
	for _, s := range []string{`1.0`, `1e3`, `null`, `{}`, `[]`, `true`, `99999999999999999999`} {
		var id ID
		if err := json.Unmarshal([]byte(s), &id); err == nil {
			t.Fatalf("%s: expected error", s)
		}
	}
	if Int64ID(1) == StringID("1") {
		t.Fatal("numeric and string IDs must differ")
	}
}
