package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// pagesHost: a made-up name ffmpeg uses to get the playlists we built.
const pagesHost = "mirrormere.invalid"

const maxPlaylist = 8 << 20

var errPrivate = because("notInternet", "the address is not on the internet")

var closedNets = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // internal networks of providers and Tailscale
	// These IPv6 addresses have an IPv4 one inside, possibly a home one.
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2002::/16"),
}

// allowAddress: for video the helper goes only to the internet. A variable for the sake of tests.
// 240.0.0.0/4 is not blocked: a VPN may give out such addresses in place of real ones.
var allowAddress = func(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() &&
		!slices.ContainsFunc(closedNets, func(n netip.Prefix) bool { return n.Contains(ip) })
}

// gate is a proxy on this Mac that ffmpeg goes through. The address is checked on every
// connection, so neither a redirect nor a playlist can lead it into the home network.
type gate struct {
	listener net.Listener
	server   *http.Server
	dialer   *net.Dialer
	client   *http.Client

	mu    sync.Mutex
	pages map[string]string // path and text of a playlist
}

func newGate() (*gate, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	g := &gate{listener: l, pages: map[string]string{}}
	g.dialer = &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		// What comes here is an address already resolved, not a name.
		a, err := netip.ParseAddrPort(address)
		if err != nil || !allowAddress(a.Addr().Unmap()) {
			return errPrivate
		}
		return nil
	}}
	transport := &http.Transport{Proxy: nil, DialContext: g.dialer.DialContext, TLSHandshakeTimeout: 10 * time.Second}
	g.client = &http.Client{Transport: transport}
	forward := &httputil.ReverseProxy{
		Rewrite:       func(*httputil.ProxyRequest) {}, // in a request to a proxy the address is already full
		Transport:     transport,
		FlushInterval: -1,
		ErrorHandler:  func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodConnect:
			g.tunnel(w, r)
		case r.URL.Hostname() == pagesHost:
			g.servePage(w, r)
		case r.URL.Scheme == "http" && r.URL.Host != "":
			forward.ServeHTTP(w, r)
		default: // an ordinary request, for example from a page in the browser
			http.Error(w, "forbidden", http.StatusForbidden)
		}
	}
	// Server errors are not logged: they sometimes contain full addresses.
	g.server = &http.Server{Handler: http.HandlerFunc(handler), ErrorLog: log.New(io.Discard, "", 0)}
	go g.server.Serve(l)
	return g, nil
}

func (g *gate) address() string { return "http://" + g.listener.Addr().String() }

func (g *gate) close() { g.server.Close() }

// tunnel connects ffmpeg to a site over https.
func (g *gate) tunnel(w http.ResponseWriter, r *http.Request) {
	site, err := g.dialer.DialContext(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	defer site.Close()
	conn, buffered, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
	go func() {
		io.Copy(site, buffered)
		site.Close()
	}()
	io.Copy(conn, site)
}

func (g *gate) servePage(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	text, ok := g.pages[r.URL.Path]
	g.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	io.WriteString(w, text)
}

// publish gives ffmpeg a playlist we built and returns its address.
func (g *gate) publish(text string) string {
	path := "/" + randomHex() + ".m3u8"
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pages[path] = text
	return "http://" + pagesHost + path
}

// fetch loads a playlist without cookies and other headers of the site.
func (g *gate) fetch(ctx context.Context, address string) (*playlist, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil || !isWebAddress(address) {
		return nil, because("badVideoAddress", "wrong video address")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		var full *url.Error // its text has the full address, with tokens
		if errors.As(err, &full) {
			err = full.Err
		}
		return nil, dueTo(err, "videoServerSilent", "the video server did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, because("videoServerRefused", "the video server refused, HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlaylist))
	if err != nil {
		return nil, because("playlistNotLoaded", "the playlist did not load")
	}
	return parsePlaylist(resp.Request.URL, string(body))
}

func isWebAddress(address string) bool {
	u, err := url.Parse(address)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

// hostOf: only the server name goes to the log, addresses sometimes contain tokens.
func hostOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return "?"
	}
	return strings.ToLower(u.Hostname())
}
