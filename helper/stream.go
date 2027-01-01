package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// About 107 frames come per second: 60 of video and 47 of sound.
	maxBuffered    = 300 // since the last key frame, usually about 55
	maxClientQueue = 450 // about 4 seconds
	// A paused TV stops reading, so the limit has a margin.
	clientWriteTimeout = 30 * time.Second
)

// hub keeps the frames since the last key frame and gives them to new connections of the TV.
type hub struct {
	*visits
	needKey func()
	ready   chan struct{} // closed when there is a key frame and sound

	mu        sync.Mutex
	recent    []unit // if haveKey, starts with a key frame
	haveKey   bool
	haveAudio bool
	isReady   bool
	clients   map[*client]bool
	overflows int
}

type client struct {
	*visit
	queue   chan unit
	waitKey bool
}

func newHub(needKey func()) *hub {
	return &hub{visits: newVisits(), needKey: needKey, ready: make(chan struct{}), clients: map[*client]bool{}}
}

func (h *hub) push(u unit) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.haveAudio = h.haveAudio || !u.video
	switch {
	case u.key:
		// Sound may be ahead of the video: what belongs to the new frame is kept.
		kept := []unit{u}
		for _, old := range h.recent {
			if !old.video && old.pts >= u.pts {
				kept = append(kept, old)
			}
		}
		h.recent, h.haveKey = kept, true
	case u.video && !h.haveKey:
		// Without a key frame it is useless to a new connection.
	case len(h.recent) >= maxBuffered:
		if h.haveKey {
			h.needKey()
		}
		h.recent, h.haveKey = nil, false
	default:
		h.recent = append(h.recent, u)
	}
	if h.haveKey && h.haveAudio && !h.isReady {
		h.isReady = true
		close(h.ready)
	}

	for c := range h.clients {
		if !c.waitKey {
			h.enqueue(c, u)
		} else if u.key {
			c.waitKey = false
			for _, r := range h.recent {
				h.enqueue(c, r)
			}
		}
	}
}

// enqueue does not wait for a slow client: the queue is dropped up to the next key frame.
func (h *hub) enqueue(c *client, u unit) {
	if c.waitKey {
		return
	}
	select {
	case c.queue <- u:
		return
	default:
	}
	h.overflows++
	c.waitKey = true
	for len(c.queue) > 0 {
		select {
		case <-c.queue:
		default:
		}
	}
	h.needKey()
}

func (h *hub) join() *client {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := &client{queue: make(chan unit, maxClientQueue), waitKey: !h.haveKey}
	if h.haveKey {
		for _, u := range h.recent {
			c.queue <- u
		}
	}
	c.visit = h.enter()
	h.clients[c] = true
	return c
}

func (h *hub) drop(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.leave(c.visit)
	delete(h.clients, c)
}

func (h *hub) summary() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	queued := 0
	for c := range h.clients {
		queued = max(queued, len(c.queue))
	}
	return fmt.Sprintf("TV connections %d, queue to the TV %d, drops %d", len(h.clients), queued, h.overflows)
}

const dlnaFeatures = "DLNA.ORG_OP=00;DLNA.ORG_CI=1;DLNA.ORG_FLAGS=8D700000000000000000000000000000"

// The response is written by hand: net/http would add chunked, and the stream was not tested on a TV with it.
const streamResponse = "HTTP/1.1 200 OK\r\n" +
	"Content-Type: video/mpeg\r\n" +
	"Connection: close\r\n" +
	"transferMode.dlna.org: Streaming\r\n" +
	"contentFeatures.dlna.org: " + dlnaFeatures + "\r\n\r\n"

// feed is what the TV takes: the encoded tab (hub) or the site's stream (source).
type feed interface {
	serve(conn net.Conn) // sends the stream into one connection while it lives
	over() bool
	joined() int
	reopened(since int) bool
	idleFor() time.Duration
	dropClients()
}

// tvServer gives the stream only to the TV and only at a random path.
type tvServer struct {
	feed   feed
	tvIP   net.IP
	path   string
	url    string
	server *http.Server
}

func newTVServer(f feed, local, tv net.IP) (*tvServer, error) {
	l, err := net.Listen("tcp4", net.JoinHostPort(local.String(), "0"))
	if err != nil {
		return nil, err
	}
	s := &tvServer{feed: f, tvIP: tv, path: "/" + randomHex() + ".ts"}
	s.url = "http://" + l.Addr().String() + s.path
	s.server = &http.Server{Handler: s, ErrorLog: log.Default(), ReadHeaderTimeout: 10 * time.Second}
	go s.server.Serve(l)
	return s, nil
}

func (s *tvServer) close() { s.server.Close() }

func (s *tvServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	allowed := !s.feed.over() && s.tvIP.Equal(net.ParseIP(host)) && r.URL.Path == s.path &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead)
	log.Printf("HTTP: %s %s, Range %q, allowed: %v", host, r.Method, r.Header.Get("Range"), allowed)
	if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		log.Printf("HTTP: %v", err)
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(clientWriteTimeout))
	if _, err := conn.Write([]byte(streamResponse)); err != nil || r.Method == http.MethodHead {
		return
	}

	s.feed.serve(conn)
}

func (h *hub) serve(conn net.Conn) {
	c := h.join()
	defer h.drop(c)
	// A pause and the end of the show break off both waiting for a frame and a write that hangs.
	defer context.AfterFunc(c.ctx, func() { conn.Close() })()
	started, sent := time.Now(), 0
	m := newMuxer()
	for {
		var u unit
		select {
		case <-c.ctx.Done():
			log.Printf("HTTP: stream finished after %.1f s, %d bytes", time.Since(started).Seconds(), sent)
			return
		case u = <-c.queue:
		}
		conn.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
		n, err := conn.Write(m.write(u))
		sent += n
		if err != nil {
			log.Printf("HTTP: connection closed after %.1f s, %d bytes: %v", time.Since(started).Seconds(), sent, err)
			return
		}
	}
}
