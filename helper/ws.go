package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

// The ID is fixed by the key field in ext/manifest.json.
const extensionOrigin = "chrome-extension://pfjfikmpmhlkmhcipmbkemchbpcjnkpn"

const (
	frameHeaderSize = 10
	maxFrameSize    = 8 << 20
)

// wsServer takes encoded frames from the extension. The secret is good for one connection.
type wsServer struct {
	listener net.Listener
	server   *http.Server
	token    string
	onUnit   func(unit)
	gone     chan struct{} // closed when the extension disconnected

	mu   sync.Mutex
	used bool
}

func newWSServer(onUnit func(unit)) (*wsServer, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &wsServer{listener: l, token: randomHex(), onUnit: onUnit, gone: make(chan struct{})}
	s.server = &http.Server{Handler: s, ErrorLog: log.Default()}
	go s.server.Serve(l)
	return s, nil
}

func (s *wsServer) port() int { return s.listener.Addr().(*net.TCPAddr).Port }

func (s *wsServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.admit(r) {
		log.Print("WebSocket: refused, foreign Origin or wrong secret")
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	// Origin is already strictly checked in admit; the built-in check compares it with Host.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		log.Printf("WebSocket: %v", err)
		close(s.gone)
		return
	}
	log.Print("WebSocket: extension connected")
	c.SetReadLimit(maxFrameSize)
	err = s.readFrames(r.Context(), c)
	log.Printf("WebSocket closed: %v", err)
	c.CloseNow()
	close(s.gone)
}

func (s *wsServer) admit(r *http.Request) bool {
	tokenOK := subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(s.token)) == 1
	if !tokenOK || r.Header.Get("Origin") != extensionOrigin {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used {
		return false
	}
	s.used = true
	return true
}

func (s *wsServer) readFrames(ctx context.Context, c *websocket.Conn) error {
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return err
		}
		u, err := parseFrame(data)
		if err != nil {
			return err
		}
		s.onUnit(u)
	}
}

// Frame: type (1 video, 2 sound), flags (1 key frame), PTS in µs big-endian, data.
func parseFrame(b []byte) (unit, error) {
	if len(b) <= frameHeaderSize || (b[0] != 1 && b[0] != 2) {
		return unit{}, errors.New("wrong frame from the extension")
	}
	u := unit{video: b[0] == 1, pts: int64(binary.BigEndian.Uint64(b[2:10])), data: b[frameHeaderSize:]}
	u.key = u.video && b[1]&1 != 0
	return u, nil
}

// An open WebSocket closes together with the process.
func (s *wsServer) close() { s.server.Close() }

func randomHex() string {
	b := make([]byte, 16)
	rand.Read(b) // returns no errors in Go 1.24+
	return hex.EncodeToString(b)
}
