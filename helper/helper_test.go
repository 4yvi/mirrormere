package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var loopback = net.IPv4(127, 0, 0, 1)

func TestNativeFraming(t *testing.T) {
	var buf bytes.Buffer
	for _, body := range []string{`{"type":"start","tv":{"ip":"192.168.1.50","mac":"x"}}`, `{"type":"stop"}`} {
		binary.Write(&buf, binary.LittleEndian, uint32(len(body)))
		buf.WriteString(body)
	}
	m, err := readNative(&buf)
	if err != nil || m.Type != "start" || m.TV.IP != "192.168.1.50" {
		t.Fatalf("first message: %+v, %v", m, err)
	}
	if m, err = readNative(&buf); err != nil || m.Type != "stop" {
		t.Fatalf("second message: %+v, %v", m, err)
	}
	if _, err = readNative(&buf); err != io.EOF {
		t.Fatalf("end of the stream: %v", err)
	}

	(&nativeWriter{w: &buf}).send(outMessage{Type: "status", State: "wait"})
	if size := binary.LittleEndian.Uint32(buf.Bytes()); int(size) != buf.Len()-4 {
		t.Fatalf("length %d, body %d", size, buf.Len()-4)
	}
}

func dialWS(s *wsServer, origin, token string) (*websocket.Conn, int) {
	url := fmt.Sprintf("ws://127.0.0.1:%d/?token=%s", s.port(), token)
	c, resp, err := websocket.Dial(context.Background(), url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}})
	if err != nil {
		if resp == nil {
			return nil, 0
		}
		return nil, resp.StatusCode
	}
	return c, resp.StatusCode
}

func TestWebSocketAdmission(t *testing.T) {
	units := make(chan unit, 1)
	s, err := newWSServer(func(u unit) { units <- u })
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if _, code := dialWS(s, "https://example.com", s.token); code != 403 {
		t.Errorf("foreign Origin: code %d", code)
	}
	if _, code := dialWS(s, extensionOrigin, "wrong"); code != 403 {
		t.Errorf("wrong secret: code %d", code)
	}
	c, code := dialWS(s, extensionOrigin, s.token)
	if c == nil {
		t.Fatalf("our own was refused: code %d", code)
	}
	defer c.CloseNow()
	if _, code := dialWS(s, extensionOrigin, s.token); code != 403 {
		t.Errorf("repeated secret: code %d", code)
	}
	c.Write(context.Background(), websocket.MessageBinary, []byte{1, 1, 0, 0, 0, 0, 0, 0, 1, 2, 0xAA})
	if u := <-units; !u.video || !u.key || u.pts != 258 || !bytes.Equal(u.data, []byte{0xAA}) {
		t.Errorf("frame parsed wrong: %+v", u)
	}
}

func TestTVServerRefusesStrangers(t *testing.T) {
	s, err := newTVServer(newHub(func() {}), loopback, net.IPv4(192, 168, 1, 73))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	resp, err := http.Get(s.url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("a foreign address got %d", resp.StatusCode)
	}
}

// A new GET starts with PAT, PMT and the last key frame, without older ones.
func TestNewConnectionStartsWithKeyframe(t *testing.T) {
	h := newHub(func() {})
	s, err := newTVServer(h, loopback, loopback)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	frame := func(mark byte) []byte { return []byte{0, 0, 0, 1, 0x65, mark, mark, mark} }
	h.push(unit{video: true, key: true, pts: 0, data: frame(0x11)})
	h.push(unit{pts: 1000, data: []byte{0xFF, 0xF1, 0x22}})
	h.push(unit{video: true, key: true, pts: 500_000, data: frame(0x33)})
	h.push(unit{video: true, pts: 533_333, data: frame(0x44)})

	for range 2 { // the TV drops the first GET and opens a second one
		resp, err := http.Get(s.url)
		if err != nil {
			t.Fatal(err)
		}
		if resp.ContentLength != -1 || len(resp.TransferEncoding) > 0 || !resp.Close {
			t.Errorf("headers: %+v", resp)
		}
		p := make([]byte, 4*tsPacketSize)
		if _, err := io.ReadFull(resp.Body, p); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		for i, pid := range []uint16{pidPAT, pidPMT, pidVideo, pidVideo} {
			if got := binary.BigEndian.Uint16(p[i*tsPacketSize+1:]) & 0x1FFF; got != pid {
				t.Errorf("packet %d: PID %#x, want %#x", i, got, pid)
			}
		}
		if !bytes.Contains(p[2*tsPacketSize:3*tsPacketSize], frame(0x33)) || bytes.Contains(p, frame(0x11)) {
			t.Error("the stream did not start with the last key frame")
		}
	}
}

func TestSlowClientResumesAtKeyframe(t *testing.T) {
	asked := 0
	h := newHub(func() { asked++ })
	h.push(unit{video: true, key: true})
	c := h.join()
	for i := 1; i <= maxClientQueue; i++ {
		h.push(unit{pts: int64(i)})
	}
	h.push(unit{video: true, pts: 900})
	h.push(unit{video: true, key: true, pts: 1000})
	if u := <-c.queue; !u.key || u.pts != 1000 {
		t.Errorf("first after the reset came %+v", u)
	}
	if asked == 0 {
		t.Error("no key frame was requested")
	}
}

// fakeTV behaves like a TV: after Play it makes a HEAD, a short GET, a HEAD and a long GET.
type fakeTV struct {
	*httptest.Server
	mu      sync.Mutex
	actions []string
	uri     string
	state   string
	hold    time.Duration
	stream  bytes.Buffer
	// Answers Stop only after the stream is closed.
	stopWaits bool
	noPause   bool // refuses Pause
	// The position grows from this moment; without it, it stays at one second.
	playing time.Time
	clock   bool
	closed  chan struct{} // the long connection is closed
	// After the stream ends opens the address again while there is something in it. How many times:
	again   bool
	repeats int
	udn     string // if set, the description is like that of a real player
}

func newFakeTV(hold time.Duration) *fakeTV {
	tv := &fakeTV{state: "NO_MEDIA_PRESENT", hold: hold, closed: make(chan struct{}, 8)}
	tv.Server = httptest.NewServer(http.HandlerFunc(tv.handle))
	return tv
}

func (tv *fakeTV) port() int { return tv.Listener.Addr().(*net.TCPAddr).Port }

func (tv *fakeTV) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/dmr" && tv.udn != "" {
		io.WriteString(w, description("TV", tv.udn))
		return
	}
	if r.URL.Path == "/dmr" {
		io.WriteString(w, `<root><service><serviceType>urn:schemas-upnp-org:service:RenderingControl:1</serviceType><controlURL>/rc</controlURL></service>
<service><serviceType>urn:schemas-upnp-org:service:AVTransport:1</serviceType><controlURL>/upnp/control/AVTransport1</controlURL></service></root>`)
		return
	}
	body, _ := io.ReadAll(r.Body)
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	tv.mu.Lock()
	defer tv.mu.Unlock()
	tv.actions = append(tv.actions, action)
	switch action {
	case "SetAVTransportURI":
		tv.uri = regexp.MustCompile(`<CurrentURI>(.*?)<`).FindStringSubmatch(string(body))[1]
		if tv.state == "PLAYING" { // a playing player moves to the new address by itself
			tv.state = "TRANSITIONING"
			go tv.watch(tv.uri)
		}
	case "Play":
		if tv.state == "TRANSITIONING" || tv.state == "PLAYING" {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, "<errorCode>701</errorCode>")
			return
		}
		go tv.watch(tv.uri)
	case "GetMediaInfo":
		fmt.Fprintf(w, "<CurrentURI>%s</CurrentURI>", tv.uri)
	case "Pause":
		if tv.noPause {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, "<errorCode>701</errorCode>")
			return
		}
		tv.state = "PAUSED_PLAYBACK"
	case "Stop":
		tv.state = "STOPPED"
		if tv.stopWaits { // a real player does not answer while it waits for data from the stream
			tv.mu.Unlock()
			<-tv.closed
			tv.mu.Lock()
		}
	case "GetTransportInfo":
		fmt.Fprintf(w, "<CurrentTransportState>%s</CurrentTransportState>", tv.state)
	case "GetPositionInfo":
		seconds := 1
		if tv.clock {
			seconds = int(time.Since(tv.playing).Seconds())
		}
		fmt.Fprintf(w, "<RelTime>0:00:%02d</RelTime>", seconds)
	}
}

func (tv *fakeTV) setState(s string) {
	tv.mu.Lock()
	defer tv.mu.Unlock()
	tv.state = s
	tv.playing = time.Now()
}

func (tv *fakeTV) watch(uri string) {
	defer func() { tv.closed <- struct{}{} }()
	fetch := func(hold time.Duration) []byte {
		if resp, err := http.Head(uri); err == nil {
			resp.Body.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), hold)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", uri, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return data
	}
	fetch(100 * time.Millisecond)
	tv.setState("PLAYING")
	data := fetch(tv.hold)
	tv.stream.Write(data)
	for tv.again && len(data) > 0 {
		if data = fetch(tv.hold); len(data) > 0 {
			tv.repeats++
		}
	}
	tv.setState("STOPPED")
}

// showOnFake starts a show on a fake TV.
func showOnFake(t *testing.T, tv *fakeTV, out io.Writer) (*session, context.CancelFunc, chan error) {
	s, err := newSession(tvConfig{IP: "127.0.0.1", MAC: "02:00:00:00:00:01"}, nil, &nativeWriter{w: out}, tv.port())
	if err != nil {
		t.Fatal(err)
	}
	s.hub.push(unit{video: true, key: true, data: []byte{0, 0, 0, 1, 0x65}})
	s.hub.push(unit{data: []byte{0xFF, 0xF1}})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- s.run(ctx) }()
	return s, cancel, finished
}

// Stopped from the extension: frames no longer come, and the player waits for them and does not answer Stop.
func TestStopWhilePlayerWaitsForData(t *testing.T) {
	tv := newFakeTV(time.Minute)
	tv.stopWaits = true
	defer tv.Close()
	statuses, stdout, _ := os.Pipe()
	s, cancel, finished := showOnFake(t, tv, stdout)
	defer s.close()
	waitStatus(t, statuses, map[string]int{})("playing")
	go io.Copy(io.Discard, statuses)
	cancel()
	<-finished

	started := time.Now()
	s.stopTV(2 * time.Second)
	if d := time.Since(started); d > time.Second {
		t.Errorf("Stop waited for %v", d)
	}
}

// A pause on the page reaches the TV at once. If the TV refuses, the show goes on.
func TestPagePause(t *testing.T) {
	tv := newFakeTV(time.Minute)
	tv.noPause = true
	defer tv.Close()
	statuses, stdout, _ := os.Pipe()
	s, cancel, finished := showOnFake(t, tv, stdout)
	defer s.close()
	seen := map[string]int{}
	await := waitStatus(t, statuses, seen)
	await("playing")
	s.askPause()
	await("playing")
	await("playing")
	if seen["paused"] != 0 || tv.count("Pause") != 1 {
		t.Errorf("after the refusal: %v, Pause %d", seen, tv.count("Pause"))
	}

	tv.mu.Lock()
	tv.noPause = false
	tv.mu.Unlock()
	asked := time.Now()
	s.askPause()
	await("paused")
	if d := time.Since(asked); d > 500*time.Millisecond {
		t.Errorf("the pause took %v", d)
	}
	// The player has not started yet: the request waits for it, and play on the page cancels it.
	s.askResume()
	await("resumed")
	s.askPause()
	await("paused")
	s.askResume()
	await("resumed")
	s.askPause()
	time.Sleep(20 * time.Millisecond)
	s.askResume()
	await("playing")
	await("playing")
	if seen["paused"] != 2 {
		t.Errorf("a cancelled pause went through: %v", seen)
	}
	go io.Copy(io.Discard, statuses)
	cancel()
	<-finished
}

// The remote: after Stop the show waits with no time limit, the connection is closed. Play opens
// the stream again, a click in the extension gives the TV the address once more. Other video is left alone.
// A TV that was turned off ends the show.
func TestRemotePauseResumeAndOff(t *testing.T) {
	defer func(idle, off time.Duration) { idleLimit, offLimit = idle, off }(idleLimit, offLimit)
	idleLimit, offLimit = 500*time.Millisecond, time.Second
	tv := newFakeTV(time.Minute)
	defer tv.Close()
	statuses, stdout, _ := os.Pipe()
	s, cancel, finished := showOnFake(t, tv, stdout)
	defer s.close()
	defer cancel()
	seen := map[string]int{}
	await := waitStatus(t, statuses, seen)
	await("playing")

	tv.setState("STOPPED") // the connection hangs, the TV does not read from it
	await("paused")
	<-tv.closed
	time.Sleep(3 * time.Second)
	select {
	case err := <-finished:
		t.Fatalf("the show did not wait: %v", err)
	default:
	}

	go tv.watch(s.tv.url) // Play on the remote
	await("resumed")
	await("playing")
	if n := tv.count("Play"); n != 1 {
		t.Errorf("Play after the remote: %d", n)
	}

	tv.setState("PAUSED_PLAYBACK")
	await("paused")
	s.askResume()
	await("resumed")
	await("playing")
	if n := tv.count("SetAVTransportURI"); n != 2 {
		t.Errorf("SetAVTransportURI after the click: %d", n)
	}

	// The player goes on from its own buffer without a new GET and answers Play with 701.
	tv.setState("PAUSED_PLAYBACK")
	await("paused")
	<-tv.closed
	<-tv.closed
	tv.setState("PLAYING")
	await("resumed")
	await("playing")
	if sets, plays := tv.count("SetAVTransportURI"), tv.count("Play"); sets != 3 || plays != 3 {
		t.Errorf("after 701: SetAVTransportURI %d, Play %d", sets, plays)
	}

	tv.setState("STOPPED")
	await("paused")
	<-tv.closed
	tv.mu.Lock()
	tv.uri, tv.state = "http://127.0.0.1/other.mp4", "PLAYING"
	tv.mu.Unlock()
	time.Sleep(2500 * time.Millisecond)
	if n := tv.count("SetAVTransportURI"); n != 3 {
		t.Errorf("other video was interrupted: SetAVTransportURI %d", n)
	}
	s.askResume()
	await("resumed")
	await("playing")
	if seen["paused"] != 4 || seen["resumed"] != 4 {
		t.Errorf("states: %v", seen)
	}

	tv.Listener.Close()
	go io.Copy(io.Discard, statuses)
	select {
	case err := <-finished:
		if err != errTVOff {
			t.Errorf("the show ended: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a TV that was turned off did not end the show")
	}
}

// waitStatus returns a function that reads messages of the helper up to the given state
// and counts all states in seen.
func waitStatus(t *testing.T, r io.Reader, seen map[string]int) func(string) {
	return func(state string) {
		t.Helper()
		for {
			m, err := readOut(r)
			if err != nil {
				t.Fatalf("waiting for %s: %v", state, err)
			}
			seen[m.State]++
			if m.State == state {
				return
			}
		}
	}
}

func (tv *fakeTV) count(action string) int {
	tv.mu.Lock()
	defer tv.mu.Unlock()
	n := 0
	for _, a := range tv.actions {
		if a == action {
			n++
		}
	}
	return n
}

// ffmpegPath: FFMPEG from the environment or ffmpeg from PATH.
func ffmpegPath(t *testing.T) string {
	path := os.Getenv("FFMPEG")
	if path == "" {
		path, _ = exec.LookPath("ffmpeg")
	}
	if path == "" {
		t.Skip("no ffmpeg: set FFMPEG=/path/to/ffmpeg")
	}
	return path
}

// encodeSample makes 6 seconds of H.264 and AAC the way the extension sends them.
func encodeSample(t *testing.T, ff, dir string) []unit {
	video, audio := filepath.Join(dir, "v.h264"), filepath.Join(dir, "a.aac")
	out, err := exec.Command(ff, "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30", "-f", "lavfi", "-i", "sine=sample_rate=48000",
		"-t", "6", "-map", "0:v", "-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency", "-pix_fmt", "yuv420p",
		"-g", "15", "-b:v", "6M", "-x264-params", "aud=1", "-f", "h264", video,
		"-t", "6", "-map", "1:a", "-c:a", "aac", "-ac", "2", "-f", "adts", audio).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	v, _ := os.ReadFile(video)
	a, _ := os.ReadFile(audio)

	var units []unit
	aud := []byte{0, 0, 0, 1, 9}
	frames := bytes.Split(v, aud)[1:]
	sample := 0
	for i, f := range frames {
		pts := int64(i) * 1_000_000 / 30
		for len(a) > 7 && int64(sample)*1_000_000/48000 <= pts {
			n := int(a[3]&3)<<11 | int(a[4])<<3 | int(a[5])>>5
			units = append(units, unit{pts: int64(sample) * 1_000_000 / 48000, data: a[:n]})
			a, sample = a[n:], sample+1024
		}
		// The access unit delimiter is removed: the muxer has to put it back.
		units = append(units, unit{video: true, key: i%15 == 0, pts: pts, data: f[1:]})
	}
	return units
}

// A full show on a fake TV; ffmpeg checks the stream it received.
func TestFullShow(t *testing.T) {
	ff := ffmpegPath(t)
	dir := t.TempDir()
	units := encodeSample(t, ff, dir)

	tv := newFakeTV(4 * time.Second)
	defer tv.Close()

	toHelper := make(chan inMessage, 4)
	fromHelper, stdout := io.Pipe()
	served := make(chan struct{})
	go func() {
		serve(toHelper, &nativeWriter{w: stdout}, tv.port())
		stdout.Close()
		close(served)
	}()
	toHelper <- inMessage{Type: "start", TV: tvConfig{IP: "127.0.0.1", MAC: "02:00:00:00:00:01"}}

	var ready outMessage
	states := ""
	r := bufio.NewReader(fromHelper)
	for {
		m, err := readOut(r)
		if err != nil {
			break
		}
		if m.Type == "ready" {
			ready = m
		}
		if m.Type != "status" {
			continue
		}
		if !strings.HasSuffix(states, m.State+" ") {
			states += m.State + " "
		}
		if m.State == "connecting" {
			go sendUnits(ready, units)
		}
		if m.State == "paused" { // the TV closed the stream
			toHelper <- inMessage{Type: "stop"}
		}
	}
	<-served
	<-tv.closed

	if states != "connecting playing paused stopped " {
		t.Errorf("states: %s", states)
	}
	tv.mu.Lock()
	actions := strings.Join(tv.actions, " ")
	tv.mu.Unlock()
	if !strings.HasPrefix(actions, "SetAVTransportURI Play ") || !strings.HasSuffix(actions, " Stop") {
		t.Errorf("commands: %s", actions)
	}

	file := filepath.Join(dir, "tv.ts")
	// The break fell in the middle of a packet, cut off the tail of the last frame.
	data := tv.stream.Bytes()
	cut := bytes.LastIndex(data, []byte{0x47, 0x40, 0x00})
	for cut > 0 && cut%tsPacketSize != 0 {
		cut = bytes.LastIndex(data[:cut], []byte{0x47, 0x40, 0x00})
	}
	if cut <= 0 {
		t.Fatalf("the TV received %d bytes", len(data))
	}
	os.WriteFile(file, data[:cut], 0o600)
	if out, err := exec.Command(ff, "-v", "error", "-i", file, "-f", "null", "-").CombinedOutput(); err != nil || len(out) > 0 {
		t.Errorf("ffmpeg reads it with errors: %v %s", err, out)
	}
	video, audio := firstPTS(t, ff, file, "v"), firstPTS(t, ff, file, "a")
	t.Logf("received %d bytes, first frame %.3f s, first sound %.3f s", cut, video, audio)
	if d := video - audio; d > 0.1 || d < -0.1 {
		t.Errorf("sound and video start %.3f s apart", d)
	}
}

func readOut(r io.Reader) (outMessage, error) {
	var m outMessage
	var size uint32
	if err := binary.Read(r, binary.LittleEndian, &size); err != nil {
		return m, err
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return m, err
	}
	return m, json.Unmarshal(body, &m)
}

func sendUnits(ready outMessage, units []unit) {
	url := fmt.Sprintf("ws://127.0.0.1:%d/?token=%s", ready.Port, ready.Token)
	ctx := context.Background()
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {extensionOrigin}}})
	if err != nil {
		return
	}
	started := time.Now()
	for _, u := range units {
		time.Sleep(time.Until(started.Add(time.Duration(u.pts) * time.Microsecond)))
		b := make([]byte, 2, frameHeaderSize+len(u.data))
		b[0] = 2
		if u.video {
			b[0] = 1
		}
		if u.key {
			b[1] = 1
		}
		b = binary.BigEndian.AppendUint64(b, uint64(u.pts))
		if c.Write(ctx, websocket.MessageBinary, append(b, u.data...)) != nil {
			return
		}
	}
}

func firstPTS(t *testing.T, ff, file, stream string) float64 {
	out, _ := exec.Command(ff, "-v", "error", "-copyts", "-i", file, "-map", "0:"+stream, "-c", "copy", "-f", "framecrc", "-").Output()
	tb := regexp.MustCompile(`#tb 0: (\d+)/(\d+)`).FindSubmatch(out)
	line := regexp.MustCompile(`(?m)^0,\s*-?\d+,\s*(-?\d+)`).FindSubmatch(out)
	if tb == nil || line == nil {
		t.Fatalf("no track %s: %s", stream, out)
	}
	num, _ := strconv.ParseFloat(string(tb[1]), 64)
	den, _ := strconv.ParseFloat(string(tb[2]), 64)
	pts, _ := strconv.ParseFloat(string(line[1]), 64)
	return pts * num / den
}
