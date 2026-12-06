package object

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestObjectBuiltinFnVMCellAndReturnValue(t *testing.T) {
	calledVM := false
	b := &Builtin{
		Fn: func(args ...Object) Object { return &Integer{Value: 1} },
		FnVM: func(vmCtx any, args ...Object) Object {
			calledVM = vmCtx == "mock-vm"
			return &Integer{Value: 42}
		},
	}
	res := b.FnVM("mock-vm")
	if !calledVM || res.(*Integer).Value != 42 {
		t.Fatalf("FnVM dispatch failed")
	}

	var nilRV *ReturnValue
	if nilRV.Inspect() != "null" {
		t.Fatalf("expected 'null' for nil ReturnValue, got %q", nilRV.Inspect())
	}
	emptyRV := &ReturnValue{}
	if emptyRV.Inspect() != "null" {
		t.Fatalf("expected 'null' for empty ReturnValue, got %q", emptyRV.Inspect())
	}

	h := &Hash{Pairs: make(map[HashKey]HashPair), Internal: "stream-state"}
	if h.Internal != "stream-state" {
		t.Fatalf("expected Hash.Internal preserved")
	}

	cell := &Cell{Value: &Integer{Value: 10}}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				cell.Mu.Lock()
				cell.Value = &Integer{Value: int64(n + j)}
				cell.Mu.Unlock()
				_ = cell.Inspect()
			}
		}(i)
	}
	wg.Wait()
}

func TestHashInspectHashKeyDundersAndCycles(t *testing.T) {
	// Custom __str__ and __hash__
	hCustom := &Hash{Pairs: make(map[HashKey]HashPair)}
	kStr := &String{Value: "__str__"}
	kHash := &String{Value: "__hash__"}
	hCustom.Pairs[kStr.HashKey()] = HashPair{Key: kStr, Value: &String{Value: "CustomHash(99)"}}
	hCustom.Pairs[kHash.HashKey()] = HashPair{Key: kHash, Value: &Integer{Value: 99}}

	if hCustom.Inspect() != "CustomHash(99)" {
		t.Fatalf("expected CustomHash(99), got %q", hCustom.Inspect())
	}
	if hCustom.HashKey().Value != 99 {
		t.Fatalf("expected HashKey 99, got %d", hCustom.HashKey().Value)
	}

	// Self-referential and indirect tuple-cyclic __hash__ must not deadlock or overflow stack
	hSelfHash := &Hash{Pairs: make(map[HashKey]HashPair)}
	hSelfHash.Pairs[kHash.HashKey()] = HashPair{Key: kHash, Value: hSelfHash}
	_ = hSelfHash.HashKey()

	hTupleCyc := &Hash{Pairs: make(map[HashKey]HashPair)}
	hTupleCyc.Pairs[kHash.HashKey()] = HashPair{Key: kHash, Value: NewTuple(hTupleCyc)}
	_ = hTupleCyc.HashKey()

	hMutualA := &Hash{Pairs: make(map[HashKey]HashPair)}
	hMutualB := &Hash{Pairs: make(map[HashKey]HashPair)}
	hMutualA.Pairs[kHash.HashKey()] = HashPair{Key: kHash, Value: NewTuple(hMutualB)}
	hMutualB.Pairs[kHash.HashKey()] = HashPair{Key: kHash, Value: NewTuple(hMutualA)}
	_ = hMutualA.HashKey()
	_ = hMutualB.HashKey()

	// Cyclic Array and Hash Inspect
	cycArr := &Array{Elements: make([]Object, 1)}
	cycArr.Elements[0] = cycArr
	if s := cycArr.Inspect(); s != "[[...]]" {
		t.Fatalf("expected '[[...]]' for self-cyclic array, got %q", s)
	}

	cycHash := &Hash{Pairs: make(map[HashKey]HashPair)}
	kSelf := &String{Value: "self"}
	cycHash.Pairs[kSelf.HashKey()] = HashPair{Key: kSelf, Value: cycHash}
	if s := cycHash.Inspect(); s != "{self: {...}}" {
		t.Fatalf("expected '{self: {...}}' for self-cyclic hash, got %q", s)
	}

	// Shared non-cyclic sibling DAG prints both elements completely
	shared := &Array{Elements: []Object{&Integer{Value: 1}, &Integer{Value: 2}}}
	dag := &Array{Elements: []Object{shared, shared}}
	if s := dag.Inspect(); s != "[[1, 2], [1, 2]]" {
		t.Fatalf("expected '[[1, 2], [1, 2]]' for DAG, got %q", s)
	}

	// Concurrent Inspect & mutation stress on Array, Hash, Bytes
	arr := &Array{Elements: []Object{&Integer{Value: 1}}}
	hConc := &Hash{Pairs: make(map[HashKey]HashPair)}
	bts := NewBytes([]byte{1, 2, 3, 4})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				arr.Mu.Lock()
				if len(arr.Elements) > 10 {
					arr.Elements = arr.Elements[:1]
				} else {
					arr.Elements = append(arr.Elements, &Integer{Value: int64(j)})
				}
				arr.Mu.Unlock()
				_ = arr.Inspect()

				hConc.Mu.Lock()
				key := &String{Value: fmt.Sprintf("k%d", j%5)}
				hConc.Pairs[key.HashKey()] = HashPair{Key: key, Value: &Integer{Value: int64(id)}}
				hConc.Mu.Unlock()
				_ = hConc.Inspect()
				_ = hConc.HashKey()

				bts.Mu.Lock()
				bts.Value[0] = byte(j)
				bts.Mu.Unlock()
				_ = bts.Inspect()
				_ = bts.HashKey()
			}
		}(i)
	}
	wg.Wait()
}

func TestMutexAndWaitGroupPanicSafety(t *testing.T) {
	m := &Mutex{}
	// Unlock on unlocked mutex must not panic or throw fatal sync error
	m.Unlock()
	if m.TryUnlock() {
		t.Fatalf("expected TryUnlock on unlocked mutex to return false")
	}
	if !m.TryLock() {
		t.Fatalf("expected TryLock on unlocked mutex to succeed")
	}
	if m.TryLock() {
		t.Fatalf("expected TryLock on locked mutex to fail")
	}
	m.Unlock()
	m.Lock()
	if !m.TryUnlock() {
		t.Fatalf("expected TryUnlock on locked mutex to return true")
	}

	wg := &WaitGroup{}
	// Done / negative Add on zero WaitGroup must not panic
	wg.Done()
	wg.Add(-5)
	wg.Add(2)
	wg.Done()
	wg.Done()
	wg.Done() // extra Done must be ignored safely
	wg.Wait()
}

func TestActorMailboxFIFOOrderAndRestartSafety(t *testing.T) {
	const total = 1000
	var mu sync.Mutex
	received := make([]int64, 0, total)
	doneCh := make(chan struct{})

	// Slow consumer on first message to force mailbox (>256) overflow
	first := true
	act := NewActor(&Builtin{}, &Null{}, func(handler Object, args []Object) (Object, error) {
		if first {
			first = false
			time.Sleep(15 * time.Millisecond)
		}
		if iv, ok := args[0].(*Integer); ok {
			mu.Lock()
			received = append(received, iv.Value)
			done := len(received) == total
			mu.Unlock()
			if done {
				close(doneCh)
			}
		}
		return &Null{}, nil
	})
	defer act.Stop()

	baseGoroutines := runtime.NumGoroutine()
	for i := 0; i < total; i++ {
		if !act.Send(&Integer{Value: int64(i)}) {
			t.Fatalf("Send(%d) failed unexpectedly", i)
		}
	}
	peakGoroutines := runtime.NumGoroutine()
	if peakGoroutines-baseGoroutines > 20 {
		t.Fatalf("Send spawned excessive goroutines: base=%d peak=%d", baseGoroutines, peakGoroutines)
	}

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		mu.Lock()
		n := len(received)
		mu.Unlock()
		t.Fatalf("timed out waiting for actor FIFO messages: got %d/%d", n, total)
	}

	mu.Lock()
	for i := 0; i < total; i++ {
		if received[i] != int64(i) {
			t.Fatalf("FIFO order broken at index %d: got %d, want %d", i, received[i], i)
		}
	}
	mu.Unlock()

	// Unhandled error transitions actor to failed and closes StopChan
	var failCalls int32
	failAct := NewActor(&Builtin{}, &Null{}, func(handler Object, args []Object) (Object, error) {
		atomic.AddInt32(&failCalls, 1)
		if iv, ok := args[0].(*Integer); ok && iv.Value == 1 {
			return nil, errors.New("boom")
		}
		return &String{Value: "ok"}, nil
	})
	_, err := failAct.Ask(&Integer{Value: 1}, time.Second)
	if err != nil {
		t.Fatalf("expected error object reply, got %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	failAct.Mu.RLock()
	st := failAct.Status
	failAct.Mu.RUnlock()
	if st != "failed" {
		t.Fatalf("expected actor status 'failed', got %q", st)
	}
	if failAct.Send(&Integer{Value: 2}) {
		t.Fatalf("expected Send on failed actor to return false")
	}

	// Deterministic Ask-before-StopChan stress: both error and panic must deliver Error reply reliably
	for i := 0; i < 100; i++ {
		errAct := NewActor(&Builtin{}, &Null{}, func(handler Object, args []Object) (Object, error) {
			if i%2 == 0 {
				return nil, errors.New("boom")
			}
			panic("boom-panic")
		})
		reply, askErr := errAct.Ask(&Integer{Value: int64(i)}, time.Second)
		if askErr != nil {
			t.Fatalf("iteration %d: Ask raced with StopChan close: %v", i, askErr)
		}
		if _, isErr := reply.(*Error); !isErr {
			t.Fatalf("iteration %d: expected *Error reply, got %T", i, reply)
		}
		errAct.Stop()
	}

	// Concurrent Stop/Restart must not start duplicate loops or panic
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if id%2 == 0 {
				failAct.Restart(&Null{})
			} else {
				failAct.Stop()
			}
		}(i)
	}
	wg.Wait()
	failAct.Stop()
}

func TestNetConcurrencyWsFragmentationAndIPv6(t *testing.T) {
	// Concurrent TcpConn Read + Write + Close on pipe
	c1, c2 := net.Pipe()
	tcp := &TcpConn{Conn: c1, Reader: bufio.NewReader(c1)}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_, _ = tcp.Write([]byte("ping\n"))
		}
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 128)
		for {
			if _, err := c2.Read(buf); err != nil {
				return
			}
		}
	}()
	time.Sleep(15 * time.Millisecond)
	_ = tcp.Close()
	_ = c2.Close()
	wg.Wait()

	// WsConn RFC 6455 fragmented message + interleaved Ping frame
	ws1, ws2 := net.Pipe()
	clientWs := &WsConn{Conn: ws1, Reader: bufio.NewReader(ws1), IsServer: false}
	defer clientWs.Close()

	go func() {
		defer ws2.Close()
		// Frame 1: FIN=0, opcode=0x1 (Text), "Hello, "
		_, _ = ws2.Write([]byte{0x01, 0x07})
		_, _ = ws2.Write([]byte("Hello, "))
		// Interleaved Ping: FIN=1, opcode=0x9, "p"
		_, _ = ws2.Write([]byte{0x89, 0x01, 'p'})
		// Drain client's Pong reply
		pongBuf := make([]byte, 16)
		_, _ = ws2.Read(pongBuf)
		// Frame 2: FIN=1, opcode=0x0 (Continuation), "World!"
		_, _ = ws2.Write([]byte{0x80, 0x06})
		_, _ = ws2.Write([]byte("World!"))
	}()

	msg, err := clientWs.Recv()
	if err != nil {
		t.Fatalf("WsConn fragmented Recv failed: %v", err)
	}
	if msg != "Hello, World!" {
		t.Fatalf("expected 'Hello, World!', got %q", msg)
	}

	// IPv6 WsServer + WsConnect with Sec-WebSocket-Accept validation
	ln, err := net.Listen("tcp", "[::1]:0")
	if err == nil {
		srv := &WsServer{Listener: ln, Path: "/"}
		defer srv.Close()
		acceptErrCh := make(chan error, 1)
		go func() {
			sc, err := srv.Accept()
			if err != nil {
				acceptErrCh <- err
				return
			}
			defer sc.Close()
			_ = sc.Send("ipv6-ok")
			acceptErrCh <- nil
		}()

		addr := ln.Addr().(*net.TCPAddr)
		rawURL := fmt.Sprintf("ws://[::1]:%d/", addr.Port)
		cc, err := WsConnect(rawURL)
		if err != nil {
			t.Fatalf("IPv6 WsConnect(%s) failed: %v", rawURL, err)
		}
		defer cc.Close()
		reply, err := cc.Recv()
		if err != nil || reply != "ipv6-ok" {
			t.Fatalf("expected 'ipv6-ok', got %q, err=%v", reply, err)
		}
		if err := <-acceptErrCh; err != nil {
			t.Fatalf("WsServer.Accept error: %v", err)
		}
	}

	// WsConnect rejects invalid Sec-WebSocket-Accept
	badLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer badLn.Close()
	go func() {
		conn, err := badLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadString('\n')
			if err != nil || line == "\r\n" || line == "\n" {
				break
			}
		}
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: wrong-accept\r\n\r\n"))
	}()
	if _, err := WsConnect("ws://" + badLn.Addr().String() + "/"); err == nil {
		t.Fatalf("expected WsConnect to reject invalid Sec-WebSocket-Accept")
	}

	// Ensure unused binary/io imports remain referenced if needed
	_ = binary.BigEndian
	_ = bytes.Buffer{}
	_ = io.EOF
}

func TestProcessWaitConcurrencyAndMathBounds(t *testing.T) {
	// Negative NewMatrix bounds must not panic
	m := NewMatrix(-3, 4)
	if m.Rows != 0 || m.Cols != 0 {
		t.Fatalf("expected 0x0 matrix for negative rows, got %dx%d", m.Rows, m.Cols)
	}
	m2 := NewMatrix(3, -4)
	if m2.Rows != 0 || m2.Cols != 0 {
		t.Fatalf("expected 0x0 matrix for negative cols, got %dx%d", m2.Rows, m2.Cols)
	}

	// BigFloat Inf arithmetic must not panic with big.ErrNaN
	posInf := &BigFloat{Value: new(big.Float).SetInf(false)}
	negInf := &BigFloat{Value: new(big.Float).SetInf(true)}
	_ = posInf.Add(negInf)
	_ = posInf.Sub(posInf)
	_ = posInf.Mul(&BigFloat{Value: big.NewFloat(0)})
	if _, err := posInf.Div(posInf); err == nil {
		t.Fatalf("expected error on Inf/Inf BigFloat division")
	}
	_ = math.NaN()

	// Concurrent Process.Wait() safety
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Skipf("sh unavailable: %v", err)
	}
	proc := &Process{Cmd: cmd, PID: cmd.Process.Pid}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, pid, err := proc.Wait()
			if err != nil || code != 0 || pid != proc.PID {
				t.Errorf("unexpected Wait result: code=%d pid=%d err=%v", code, pid, err)
			}
		}()
	}
	wg.Wait()
}
