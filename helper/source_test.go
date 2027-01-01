package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const masterSample = `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="hi",LANGUAGE="en",DEFAULT=YES,URI="en-hi.m3u8"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="hi",LANGUAGE="ru",URI="ru-hi.m3u8"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="lo",LANGUAGE="en",DEFAULT=YES,URI="en-lo.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=9000,RESOLUTION=2560x1440,CODECS="avc1.640033,mp4a.40.2",AUDIO="hi"
1440.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=6000,RESOLUTION=1920x1080,FRAME-RATE=59.94,CODECS="avc1.64002a,mp4a.40.2",AUDIO="hi"
1080.m3u8?a=1,2
#EXT-X-STREAM-INF:BANDWIDTH=4000,RESOLUTION=1280x720,CODECS="hvc1.1.6.L93,mp4a.40.2",AUDIO="hi"
720-hevc.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=1000,RESOLUTION=640x360,CODECS="avc1.64001f,mp4a.40.2",AUDIO="lo"
360.m3u8
`

func TestChooseVariantAndSound(t *testing.T) {
	base, _ := url.Parse("https://video.example/a/master.m3u8")
	p, err := parsePlaylist(base, masterSample)
	if err != nil {
		t.Fatal(err)
	}
	const dir = "https://video.example/a/"
	for _, c := range []struct {
		name, playing string
		width, height int
		want          string
	}{
		{"by address, although the frame is still the old one", dir + "360.m3u8", 1920, 1080, "360.m3u8"},
		{"by size", "", 1920, 1080, "1080.m3u8?a=1,2"},
		{"the TV cannot play 1440p", dir + "1440.m3u8", 0, 0, "1080.m3u8?a=1,2"},
		{"the TV cannot play HEVC", "", 1280, 720, "360.m3u8"},
	} {
		if v, err := p.choose(c.playing, c.width, c.height); err != nil || v.url != dir+c.want {
			t.Errorf("%s: %q, %v", c.name, v.url, err)
		}
	}
	v, _ := p.choose("", 1920, 1080)
	for _, c := range []struct {
		name              string
		loaded, languages []string
		want              string
	}{
		{"loaded by the page", []string{dir + "ru-hi.m3u8"}, []string{"en-US"}, "ru-hi.m3u8"},
		{"by language", nil, []string{"ru-RU"}, "ru-hi.m3u8"},
		{"DEFAULT", nil, []string{"de"}, "en-hi.m3u8"},
	} {
		if got := p.soundtrack(v, c.loaded, c.languages); got != dir+c.want {
			t.Errorf("sound, %s: %q", c.name, got)
		}
	}
	p, err = parsePlaylist(base, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"k\"\n#EXTINF:4,\n1.ts\n")
	if err != nil || !p.encrypted {
		t.Errorf("encryption not noticed: %v", err)
	}
}

// Neither a direct address nor the proxy for ffmpeg leads into this Mac or the home network.
func TestGateRefusesHomeNetwork(t *testing.T) {
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a request reached the internal server")
	}))
	defer inside.Close()
	g, err := newGate()
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	if _, err := g.fetch(context.Background(), inside.URL+"/a.m3u8"); err == nil {
		t.Error("a playlist from this Mac was loaded")
	}
	proxy, _ := url.Parse(g.address())
	client := &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return proxy, nil }}}
	if resp, err := client.Get(inside.URL); err != nil || resp.StatusCode != http.StatusBadGateway {
		t.Errorf("http through the proxy: %v, %v", resp, err)
	}
	if _, err := client.Get(strings.Replace(inside.URL, "http:", "https:", 1)); err == nil {
		t.Error("https went through the proxy")
	}
	for address, want := range map[string]bool{
		"192.168.1.50": false, "10.0.0.1": false, "169.254.1.1": false, "100.64.0.1": false, "::1": false,
		"fd00::1": false, "0.0.0.0": false, "8.8.8.8": true, "240.0.2.1": true,
		"64:ff9b::c0a8:132": false, "2002:c0a8:132::1": false, "2606:4700::1111": true,
	} {
		if got := allowAddress(netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: %v", address, got)
		}
	}
}

// siteSample makes a 24 s recording: a key frame every 4 s, an mp4 and HLS with separate sound.
func siteSample(t *testing.T) string {
	ffmpegFile = ffmpegPath(t)
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command(ffmpegFile, append([]string{"-v", "error"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v %s", err, out)
		}
	}
	run("-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30", "-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "24",
		"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-g", "120", "-sc_threshold", "0", "-c:a", "aac", "-ac", "2", "a.mp4")
	run("-i", "a.mp4", "-map", "0:v", "-map", "0:a", "-c", "copy", "-f", "hls", "-hls_time", "4", "-hls_playlist_type", "vod",
		"-hls_segment_type", "fmp4", "-var_stream_map", "v:0,agroup:a a:0,agroup:a,default:yes",
		"-master_pl_name", "master.m3u8", "-hls_segment_filename", "s%v_%d.m4s", "list%v.m3u8")
	return dir
}

func startSite(t *testing.T, tv *fakeTV, request siteRequest) (s *session, next func() outMessage, finished chan error) {
	allowed := allowAddress
	allowAddress = func(netip.Addr) bool { return true }
	statuses, stdout, _ := os.Pipe()
	statuses.SetReadDeadline(time.Now().Add(40 * time.Second))
	s, err := newSession(tvConfig{IP: "127.0.0.1", MAC: "02:00:00:00:00:01"}, &request, &nativeWriter{w: stdout}, tv.port())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		s.close()
		allowAddress = allowed
	})
	finished = make(chan error, 1)
	go func() { finished <- s.run(ctx) }()
	return s, func() outMessage {
		t.Helper()
		m, err := readOut(statuses)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}, finished
}

func awaitState(t *testing.T, next func() outMessage, state string) outMessage {
	t.Helper()
	for {
		m := next()
		if m.State == state {
			return m
		}
		if m.State == "fallback" {
			t.Fatalf("waiting for %s, but the stream did not work: %v", state, m.Reasons)
		}
	}
}

// A recording from 9.9 s: ffmpeg starts at the key frame at 8 s. A pause from the remote keeps the place,
// the end of the recording ends the show without switching to frames from the extension.
func TestSiteRecordPausesAndEnds(t *testing.T) {
	files := httptest.NewServer(http.FileServer(http.Dir(siteSample(t))))
	defer files.Close()
	tv := newFakeTV(time.Minute)
	tv.clock = true
	defer tv.Close()
	s, next, finished := startSite(t, tv, siteRequest{File: files.URL + "/a.mp4", Place: 9.9, Duration: 24})

	if m := awaitState(t, next, "opening"); m.Quality != "360p" || m.Live {
		t.Errorf("opening %+v", m)
	}
	if m := awaitState(t, next, "playing"); m.Place < 8 || m.Place > 11 {
		t.Errorf("place at the start %.1f", m.Place)
	}
	awaitState(t, next, "playing")
	tv.setState("PAUSED_PLAYBACK")
	before := awaitState(t, next, "paused").Place
	<-tv.closed
	go tv.watch(s.site.url) // Play on the remote
	awaitState(t, next, "resumed")
	// Back no further than the key frame, never skipping ahead.
	after := awaitState(t, next, "playing").Place
	if want := math.Floor(before/4) * 4; after < want || after > before+3 {
		t.Errorf("before the pause %.1f, after it %.1f", before, after)
	}
	for {
		select {
		case err := <-finished:
			if err != errEnded {
				t.Errorf("end of the recording: %v", err)
			}
			return
		case <-time.After(20 * time.Second):
			t.Fatal("the show did not end with the recording")
		}
	}
}

// The TV opens the address again by itself after the end of the recording: the tail is not sent twice.
func TestSiteTailIsNotRepeated(t *testing.T) {
	files := httptest.NewServer(http.FileServer(http.Dir(siteSample(t))))
	defer files.Close()
	tv := newFakeTV(time.Minute)
	tv.clock, tv.again = true, true
	defer tv.Close()
	_, _, finished := startSite(t, tv, siteRequest{File: files.URL + "/a.mp4", Place: 12, Duration: 24})
	select {
	case err := <-finished:
		if err != errEnded {
			t.Errorf("end of the recording: %v", err)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("the show did not end with the recording")
	}
	<-tv.closed
	if tv.repeats > 0 {
		t.Errorf("the tail was sent again: %d", tv.repeats)
	}
}

func TestBreakAndAddressesInLog(t *testing.T) {
	s, err := newSource(siteRequest{File: "https://video.example/a.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if s.reachedEnd(30, "") {
		t.Error("a break with an unknown duration was taken for the end")
	}
	got := withoutAddresses("no access to \"https://Video.example/a?token=1\"\n2027 someone else's line")
	if want := `no access to "video.example" 2027 someone else's line`; got != want {
		t.Errorf("the log would get %q", got)
	}
}

// The server stopped sending segments during the show: the extension gets the place and the reason,
// and no ffmpeg is left behind.
func TestSiteBreakFallsBack(t *testing.T) {
	var broken atomic.Bool
	handler := http.FileServer(http.Dir(siteSample(t)))
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() {
			http.Error(w, "expired", http.StatusForbidden)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer files.Close()
	tv := newFakeTV(time.Minute)
	tv.clock = true
	defer tv.Close()
	s, next, _ := startSite(t, tv, siteRequest{
		Playlists: []string{files.URL + "/master.m3u8"}, Width: 640, Height: 360, Place: 5, Duration: 24,
	})
	awaitState(t, next, "playing")
	broken.Store(true)
	for {
		m := next()
		if m.State == "ended" {
			t.Fatal("a break was taken for the end of the recording")
		}
		if m.State == "fallback" {
			if m.Place < 4 || m.Place > 20 || len(m.Reasons) == 0 {
				t.Errorf("fallback: %+v", m)
			}
			break
		}
	}
	s.close()
	out, _ := exec.Command("pgrep", "-P", fmt.Sprint(os.Getpid()), "ffmpeg").Output()
	if len(out) > 0 {
		t.Errorf("ffmpeg was left behind: %s", out)
	}
}
