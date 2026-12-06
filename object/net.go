package object

import (
	"bufio"
	"bytes"
	crand "crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ============================================================================
// Raw Network Connection Interface
// ============================================================================

type NetConn interface {
	Object
	Read(maxBytes int) ([]byte, error)
	ReadLine() (string, error)
	Write(data []byte) (int, error)
	Close() error
	SetTimeout(ms int64)
	LocalAddr() string
	RemoteAddr() string
}

// ============================================================================
// TCP Server & Connection
// ============================================================================

type TcpServer struct {
	Listener net.Listener
	mu       sync.Mutex
}

func (s *TcpServer) Type() ObjectType { return TCP_SERVER_OBJ }
func (s *TcpServer) Inspect() string  { return fmt.Sprintf("tcp_server(%s)", s.Addr()) }

func (s *TcpServer) Addr() string {
	s.mu.Lock()
	l := s.Listener
	s.mu.Unlock()
	if l != nil {
		return l.Addr().String()
	}
	return ""
}

func (s *TcpServer) Accept() (*TcpConn, error) {
	s.mu.Lock()
	l := s.Listener
	s.mu.Unlock()
	if l == nil {
		return nil, fmt.Errorf("server is closed")
	}
	conn, err := l.Accept()
	if err != nil {
		return nil, err
	}
	return &TcpConn{
		Conn:   conn,
		Reader: bufio.NewReader(conn),
	}, nil
}

func (s *TcpServer) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Listener != nil {
		err := s.Listener.Close()
		s.Listener = nil
		return err
	}
	return nil
}

type TcpConn struct {
	Conn    net.Conn
	Reader  *bufio.Reader
	Timeout time.Duration
	closed  bool
	mu      sync.Mutex
	readMu  sync.Mutex
	writeMu sync.Mutex
}

func (c *TcpConn) Type() ObjectType { return TCP_CONN_OBJ }
func (c *TcpConn) Inspect() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed && c.Conn != nil {
		return fmt.Sprintf("tcp_conn(%s -> %s)", c.Conn.LocalAddr().String(), c.Conn.RemoteAddr().String())
	}
	return "tcp_conn(closed)"
}

func (c *TcpConn) LocalAddr() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed && c.Conn != nil {
		return c.Conn.LocalAddr().String()
	}
	return ""
}

func (c *TcpConn) RemoteAddr() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed && c.Conn != nil {
		return c.Conn.RemoteAddr().String()
	}
	return ""
}

func (c *TcpConn) Write(data []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	if c.closed || c.Conn == nil {
		c.mu.Unlock()
		return 0, fmt.Errorf("connection is closed")
	}
	conn := c.Conn
	timeout := c.Timeout
	c.mu.Unlock()
	if timeout > 0 {
		_ = conn.SetWriteDeadline(time.Now().Add(timeout))
	}
	return conn.Write(data)
}

func (c *TcpConn) Read(maxBytes int) ([]byte, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	c.mu.Lock()
	if c.closed || c.Conn == nil || c.Reader == nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("connection is closed")
	}
	conn := c.Conn
	r := c.Reader
	timeout := c.Timeout
	c.mu.Unlock()
	if timeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
	}

	if maxBytes <= 0 {
		maxBytes = 4096
	}
	buf := make([]byte, maxBytes)
	n, err := r.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

const (
	maxWsFramePayload   int64 = 64 * 1024 * 1024
	maxWsHandshakeBytes int   = 64 * 1024
)

func (c *TcpConn) ReadLine() (string, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	c.mu.Lock()
	if c.closed || c.Conn == nil || c.Reader == nil {
		c.mu.Unlock()
		return "", fmt.Errorf("connection is closed")
	}
	conn := c.Conn
	r := c.Reader
	timeout := c.Timeout
	c.mu.Unlock()
	if timeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
	}

	line, err := r.ReadString('\n')
	if err != nil {
		if err == io.EOF {
			if len(line) == 0 {
				return "", io.EOF
			}
			return strings.TrimRight(line, "\r\n"), nil
		}
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (c *TcpConn) SetTimeout(ms int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ms > 0 {
		c.Timeout = time.Duration(ms) * time.Millisecond
		if !c.closed && c.Conn != nil {
			_ = c.Conn.SetDeadline(time.Now().Add(c.Timeout))
		}
	} else {
		c.Timeout = 0
		if !c.closed && c.Conn != nil {
			_ = c.Conn.SetDeadline(time.Time{})
		}
	}
}

func (c *TcpConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed && c.Conn != nil {
		c.closed = true
		err := c.Conn.Close()
		c.Conn = nil
		return err
	}
	c.closed = true
	return nil
}

// ============================================================================
// TLS Connection
// ============================================================================

type TlsConn struct {
	Conn     net.Conn
	Reader   *bufio.Reader
	Timeout  time.Duration
	HostName string
	closed   bool
	mu       sync.Mutex
	readMu   sync.Mutex
	writeMu  sync.Mutex
}

func (t *TlsConn) Type() ObjectType { return TLS_CONN_OBJ }
func (t *TlsConn) Inspect() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.closed && t.Conn != nil {
		return fmt.Sprintf("tls_conn(%s -> %s)", t.localAddrLocked(), t.remoteAddrLocked())
	}
	return "tls_conn(closed)"
}

func (t *TlsConn) LocalAddr() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.localAddrLocked()
}

func (t *TlsConn) localAddrLocked() string {
	if !t.closed && t.Conn != nil {
		return t.Conn.LocalAddr().String()
	}
	return ""
}

func (t *TlsConn) RemoteAddr() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.remoteAddrLocked()
}

func (t *TlsConn) remoteAddrLocked() string {
	if !t.closed && t.Conn != nil {
		return t.Conn.RemoteAddr().String()
	}
	return ""
}

func (t *TlsConn) Write(data []byte) (int, error) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.mu.Lock()
	if t.closed || t.Conn == nil {
		t.mu.Unlock()
		return 0, fmt.Errorf("connection is closed")
	}
	conn := t.Conn
	timeout := t.Timeout
	t.mu.Unlock()
	if timeout > 0 {
		_ = conn.SetWriteDeadline(time.Now().Add(timeout))
	}
	return conn.Write(data)
}

func (t *TlsConn) Read(maxBytes int) ([]byte, error) {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	t.mu.Lock()
	if t.closed || t.Conn == nil || t.Reader == nil {
		t.mu.Unlock()
		return nil, fmt.Errorf("connection is closed")
	}
	conn := t.Conn
	r := t.Reader
	timeout := t.Timeout
	t.mu.Unlock()
	if timeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
	}

	if maxBytes <= 0 {
		maxBytes = 4096
	}
	buf := make([]byte, maxBytes)
	n, err := r.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func (t *TlsConn) ReadLine() (string, error) {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	t.mu.Lock()
	if t.closed || t.Conn == nil || t.Reader == nil {
		t.mu.Unlock()
		return "", fmt.Errorf("connection is closed")
	}
	conn := t.Conn
	r := t.Reader
	timeout := t.Timeout
	t.mu.Unlock()
	if timeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
	}

	line, err := r.ReadString('\n')
	if err != nil {
		if err == io.EOF {
			if len(line) == 0 {
				return "", io.EOF
			}
			return strings.TrimRight(line, "\r\n"), nil
		}
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (t *TlsConn) SetTimeout(ms int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ms > 0 {
		t.Timeout = time.Duration(ms) * time.Millisecond
		if !t.closed && t.Conn != nil {
			_ = t.Conn.SetDeadline(time.Now().Add(t.Timeout))
		}
	} else {
		t.Timeout = 0
		if !t.closed && t.Conn != nil {
			_ = t.Conn.SetDeadline(time.Time{})
		}
	}
}

func (t *TlsConn) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.closed && t.Conn != nil {
		t.closed = true
		err := t.Conn.Close()
		t.Conn = nil
		return err
	}
	t.closed = true
	return nil
}

// ============================================================================
// UDP Socket
// ============================================================================

type UdpSocket struct {
	PacketConn net.PacketConn
	Conn       net.Conn
	closed     bool
	mu         sync.Mutex
	readMu     sync.Mutex
	writeMu    sync.Mutex
}

func (u *UdpSocket) Type() ObjectType { return UDP_SOCKET_OBJ }
func (u *UdpSocket) Inspect() string  { return fmt.Sprintf("udp_socket(%s)", u.LocalAddr()) }

func (u *UdpSocket) LocalAddr() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return ""
	}
	if u.PacketConn != nil {
		return u.PacketConn.LocalAddr().String()
	}
	if u.Conn != nil {
		return u.Conn.LocalAddr().String()
	}
	return ""
}

func (u *UdpSocket) SendTo(data []byte, addrStr string) (int, error) {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	u.mu.Lock()
	pc := u.PacketConn
	closed := u.closed
	u.mu.Unlock()
	if closed || pc == nil {
		return 0, fmt.Errorf("socket is not listening")
	}
	dstAddr, err := net.ResolveUDPAddr("udp", addrStr)
	if err != nil {
		return 0, err
	}
	return pc.WriteTo(data, dstAddr)
}

func (u *UdpSocket) RecvFrom(maxBytes int) ([]byte, string, error) {
	u.readMu.Lock()
	defer u.readMu.Unlock()
	u.mu.Lock()
	pc := u.PacketConn
	closed := u.closed
	u.mu.Unlock()
	if closed || pc == nil {
		return nil, "", fmt.Errorf("socket is not listening")
	}
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	buf := make([]byte, maxBytes)
	n, addr, err := pc.ReadFrom(buf)
	if err != nil {
		return nil, "", err
	}
	return buf[:n], addr.String(), nil
}

func (u *UdpSocket) Write(data []byte) (int, error) {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	u.mu.Lock()
	conn := u.Conn
	closed := u.closed
	u.mu.Unlock()
	if closed || conn == nil {
		return 0, fmt.Errorf("socket is not connected")
	}
	return conn.Write(data)
}

func (u *UdpSocket) Read(maxBytes int) ([]byte, error) {
	u.readMu.Lock()
	defer u.readMu.Unlock()
	u.mu.Lock()
	conn := u.Conn
	pc := u.PacketConn
	closed := u.closed
	u.mu.Unlock()
	if closed {
		return nil, fmt.Errorf("socket is closed")
	}
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	buf := make([]byte, maxBytes)
	if conn != nil {
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		return buf[:n], nil
	}
	if pc != nil {
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			return nil, err
		}
		return buf[:n], nil
	}
	return nil, fmt.Errorf("socket is not connected")
}

func (u *UdpSocket) SetTimeout(ms int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	var d time.Time
	if ms > 0 {
		d = time.Now().Add(time.Duration(ms) * time.Millisecond)
	}
	if u.PacketConn != nil {
		_ = u.PacketConn.SetDeadline(d)
	}
	if u.Conn != nil {
		_ = u.Conn.SetDeadline(d)
	}
}

func (u *UdpSocket) Close() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	var err error
	if u.PacketConn != nil {
		err = u.PacketConn.Close()
		u.PacketConn = nil
	}
	if u.Conn != nil {
		err2 := u.Conn.Close()
		u.Conn = nil
		if err == nil {
			err = err2
		}
	}
	return err
}

// ============================================================================
// RFC 6455 WebSocket Implementation (Pure Go Standard Library)
// ============================================================================

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func computeWebSocketAccept(key string) string {
	h := sha1.New()
	h.Write([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

type WsConn struct {
	Conn     net.Conn
	Reader   *bufio.Reader
	IsServer bool
	Closed   bool
	mu       sync.Mutex
	readMu   sync.Mutex
	writeMu  sync.Mutex
}

func (w *WsConn) Type() ObjectType { return WS_CONN_OBJ }
func (w *WsConn) Inspect() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.Closed && w.Conn != nil {
		return fmt.Sprintf("ws_conn(%s)", w.Conn.RemoteAddr())
	}
	return "ws_conn(closed)"
}

func (w *WsConn) IsOpen() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.Closed && w.Conn != nil
}

func (w *WsConn) Send(msg string) error {
	return w.sendFrame(0x1, []byte(msg)) // 0x1 = Text frame
}

func (w *WsConn) SendBinary(data []byte) error {
	return w.sendFrame(0x2, data) // 0x2 = Binary frame
}

func (w *WsConn) sendFrame(opcode byte, payload []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	w.mu.Lock()
	if w.Closed || w.Conn == nil {
		w.mu.Unlock()
		return fmt.Errorf("websocket connection is closed")
	}
	conn := w.Conn
	isServer := w.IsServer
	w.mu.Unlock()

	var header bytes.Buffer
	// Byte 0: FIN (0x80) | Opcode
	header.WriteByte(0x80 | opcode)

	mask := !isServer // Client MUST mask frames (RFC 6455)
	var maskBit byte
	if mask {
		maskBit = 0x80
	}

	length := len(payload)
	if length < 126 {
		header.WriteByte(maskBit | byte(length))
	} else if length <= 65535 {
		header.WriteByte(maskBit | 126)
		b := make([]byte, 2)
		binary.BigEndian.PutUint16(b, uint16(length))
		header.Write(b)
	} else {
		header.WriteByte(maskBit | 127)
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, uint64(length))
		header.Write(b)
	}

	if mask {
		var maskKey [4]byte
		_, _ = crand.Read(maskKey[:])
		header.Write(maskKey[:])

		maskedPayload := make([]byte, length)
		for i := 0; i < length; i++ {
			maskedPayload[i] = payload[i] ^ maskKey[i%4]
		}
		header.Write(maskedPayload)
	} else {
		header.Write(payload)
	}

	_, err := conn.Write(header.Bytes())
	return err
}

func (w *WsConn) Recv() (string, error) {
	w.readMu.Lock()
	defer w.readMu.Unlock()

	var fragBuf bytes.Buffer
	inFragment := false

	for {
		w.mu.Lock()
		if w.Closed || w.Conn == nil || w.Reader == nil {
			w.mu.Unlock()
			return "", io.EOF
		}
		reader := w.Reader
		w.mu.Unlock()

		// Read byte 0
		b0, err := reader.ReadByte()
		if err != nil {
			return "", err
		}
		fin := (b0 & 0x80) != 0
		opcode := b0 & 0x0F

		// Read byte 1
		b1, err := reader.ReadByte()
		if err != nil {
			return "", err
		}
		hasMask := (b1 & 0x80) != 0
		lenByte := b1 & 0x7F

		var payloadLen int64
		if lenByte < 126 {
			payloadLen = int64(lenByte)
		} else if lenByte == 126 {
			var l uint16
			if err := binary.Read(reader, binary.BigEndian, &l); err != nil {
				return "", err
			}
			payloadLen = int64(l)
		} else {
			var l uint64
			if err := binary.Read(reader, binary.BigEndian, &l); err != nil {
				return "", err
			}
			if (l>>63) != 0 || l > uint64(maxWsFramePayload) {
				return "", fmt.Errorf("websocket frame payload size %d exceeds maximum %d bytes", l, maxWsFramePayload)
			}
			payloadLen = int64(l)
		}

		if payloadLen < 0 || payloadLen > maxWsFramePayload {
			return "", fmt.Errorf("websocket frame payload length %d out of bounds", payloadLen)
		}

		var maskKey [4]byte
		if hasMask {
			if _, err := io.ReadFull(reader, maskKey[:]); err != nil {
				return "", err
			}
		}

		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return "", err
		}

		if hasMask {
			for i := int64(0); i < payloadLen; i++ {
				payload[i] ^= maskKey[i%4]
			}
		}

		switch opcode {
		case 0x0: // Continuation frame
			if !inFragment {
				return "", fmt.Errorf("unexpected websocket continuation frame")
			}
			if int64(fragBuf.Len())+payloadLen > maxWsFramePayload {
				return "", fmt.Errorf("websocket fragmented message exceeds maximum %d bytes", maxWsFramePayload)
			}
			fragBuf.Write(payload)
			if fin {
				return fragBuf.String(), nil
			}
		case 0x1, 0x2: // Text or Binary
			if inFragment {
				return "", fmt.Errorf("unexpected websocket data frame while fragmented message in progress")
			}
			if fin {
				return string(payload), nil
			}
			fragBuf.Reset()
			fragBuf.Write(payload)
			inFragment = true
		case 0x8: // Close frame
			_ = w.sendFrame(0x8, payload)
			_ = w.Close()
			return "", io.EOF
		case 0x9: // Ping frame -> auto reply with Pong
			_ = w.sendFrame(0xA, payload)
		case 0xA: // Pong frame -> ignore and continue
			continue
		default:
			return "", fmt.Errorf("unsupported websocket opcode: 0x%x", opcode)
		}
	}
}

func (w *WsConn) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.Closed && w.Conn != nil {
		w.Closed = true
		err := w.Conn.Close()
		w.Conn = nil
		return err
	}
	w.Closed = true
	return nil
}

// ============================================================================
// WebSocket Server & Client Handshake Helpers
// ============================================================================

type WsServer struct {
	Listener net.Listener
	Path     string
	mu       sync.Mutex
}

func (s *WsServer) Type() ObjectType { return WS_SERVER_OBJ }
func (s *WsServer) Inspect() string  { return fmt.Sprintf("ws_server(%s%s)", s.Addr(), s.Path) }

func (s *WsServer) Addr() string {
	s.mu.Lock()
	l := s.Listener
	s.mu.Unlock()
	if l != nil {
		return l.Addr().String()
	}
	return ""
}

func readHandshakeLineLimited(r *bufio.Reader, totalBytes *int) (string, error) {
	line, err := r.ReadString('\n')
	*totalBytes += len(line)
	if *totalBytes > maxWsHandshakeBytes {
		return "", fmt.Errorf("websocket handshake headers exceed %d bytes limit", maxWsHandshakeBytes)
	}
	return line, err
}

func (s *WsServer) Accept() (*WsConn, error) {
	s.mu.Lock()
	l := s.Listener
	s.mu.Unlock()
	if l == nil {
		return nil, fmt.Errorf("websocket server is closed")
	}
	conn, err := l.Accept()
	if err != nil {
		return nil, err
	}

	reader := bufio.NewReader(conn)
	totalBytes := 0
	reqLine, err := readHandshakeLineLimited(reader, &totalBytes)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	headers := make(map[string]string)
	for {
		line, err := readHandshakeLineLimited(reader, &totalBytes)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			headers[strings.ToLower(strings.TrimSpace(parts[0]))] = strings.TrimSpace(parts[1])
		}
	}

	wsKey := headers["sec-websocket-key"]
	if wsKey == "" {
		_ = conn.Close()
		return nil, fmt.Errorf("missing Sec-WebSocket-Key in handshake: %s", reqLine)
	}

	acceptVal := computeWebSocketAccept(wsKey)
	res := fmt.Sprintf("HTTP/1.1 101 Switching Protocols\r\n"+
		"Upgrade: websocket\r\n"+
		"Connection: Upgrade\r\n"+
		"Sec-WebSocket-Accept: %s\r\n\r\n", acceptVal)

	if _, err := conn.Write([]byte(res)); err != nil {
		_ = conn.Close()
		return nil, err
	}

	return &WsConn{
		Conn:     conn,
		Reader:   reader,
		IsServer: true,
	}, nil
}

func (s *WsServer) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Listener != nil {
		err := s.Listener.Close()
		s.Listener = nil
		return err
	}
	return nil
}

func WsConnect(rawURL string) (*WsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}

	hostname := u.Hostname()
	if hostname == "" {
		return nil, fmt.Errorf("websocket URL missing host: %s", rawURL)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	dialAddr := net.JoinHostPort(hostname, port)

	var conn net.Conn
	if u.Scheme == "wss" {
		conn, err = tls.Dial("tcp", dialAddr, &tls.Config{ServerName: hostname})
	} else {
		conn, err = net.Dial("tcp", dialAddr)
	}
	if err != nil {
		return nil, err
	}

	path := u.RequestURI()
	if path == "" {
		path = "/"
	}

	var keyBytes [16]byte
	_, _ = crand.Read(keyBytes[:])
	key := base64.StdEncoding.EncodeToString(keyBytes[:])

	hostHeader := u.Host
	if hostHeader == "" {
		hostHeader = dialAddr
	}
	req := fmt.Sprintf("GET %s HTTP/1.1\r\n"+
		"Host: %s\r\n"+
		"Upgrade: websocket\r\n"+
		"Connection: Upgrade\r\n"+
		"Sec-WebSocket-Key: %s\r\n"+
		"Sec-WebSocket-Version: 13\r\n\r\n", path, hostHeader, key)

	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		return nil, err
	}

	reader := bufio.NewReader(conn)
	totalBytes := 0
	statusLine, err := readHandshakeLineLimited(reader, &totalBytes)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !strings.Contains(statusLine, "101") {
		_ = conn.Close()
		return nil, fmt.Errorf("websocket handshake failed: %s", strings.TrimSpace(statusLine))
	}

	headers := make(map[string]string)
	for {
		line, err := readHandshakeLineLimited(reader, &totalBytes)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		parts := strings.SplitN(trimmed, ":", 2)
		if len(parts) == 2 {
			headers[strings.ToLower(strings.TrimSpace(parts[0]))] = strings.TrimSpace(parts[1])
		}
	}

	expectedAccept := computeWebSocketAccept(key)
	if headers["sec-websocket-accept"] != expectedAccept {
		_ = conn.Close()
		return nil, fmt.Errorf("websocket handshake failed: invalid Sec-WebSocket-Accept header")
	}

	return &WsConn{
		Conn:     conn,
		Reader:   reader,
		IsServer: false,
	}, nil
}

// ============================================================================
// Built-in HTTP Server
// ============================================================================

type HttpServer struct {
	Server      *http.Server
	Listener    net.Listener
	Routes      map[string]map[string]Object // Method -> Path -> Handler
	Middlewares []Object
	StaticDirs  map[string]string // Prefix -> LocalDirectory
	Mu          sync.RWMutex
}

func NewHttpServer() *HttpServer {
	return &HttpServer{
		Routes:     make(map[string]map[string]Object),
		StaticDirs: make(map[string]string),
	}
}

func (s *HttpServer) Type() ObjectType { return HTTP_SERVER_OBJ }
func (s *HttpServer) Inspect() string {
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	addr := "not listening"
	if s.Listener != nil {
		addr = s.Listener.Addr().String()
	}
	return fmt.Sprintf("http_server(%s)", addr)
}

func (s *HttpServer) AddRoute(method, path string, handler Object) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	method = strings.ToUpper(method)
	if s.Routes[method] == nil {
		s.Routes[method] = make(map[string]Object)
	}
	s.Routes[method][path] = handler
}

func (s *HttpServer) Use(middleware Object) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.Middlewares = append(s.Middlewares, middleware)
}

func (s *HttpServer) Static(prefix, dir string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.StaticDirs[prefix] = dir
}

func (s *HttpServer) Close() error {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if s.Listener != nil {
		err := s.Listener.Close()
		s.Listener = nil
		return err
	}
	return nil
}

// ============================================================================
// HTTP Response Writer Helper Object
// ============================================================================

type HttpResponseWriter struct {
	W       http.ResponseWriter
	Status  int
	Written bool
	mu      sync.Mutex
}

func (rw *HttpResponseWriter) Type() ObjectType { return HTTP_RESPONSE_WRITER_OBJ }
func (rw *HttpResponseWriter) Inspect() string  { return "http_response_writer" }

func (rw *HttpResponseWriter) SendStatus(code int) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	rw.Status = code
}

func (rw *HttpResponseWriter) SetHeader(key, val string) {
	rw.W.Header().Set(key, val)
}

func (rw *HttpResponseWriter) Send(body []byte) error {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.Written {
		return nil
	}
	rw.Written = true
	code := rw.Status
	if code == 0 {
		code = http.StatusOK
	}
	rw.W.WriteHeader(code)
	_, err := rw.W.Write(body)
	return err
}
