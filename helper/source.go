package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxPlaylists   = 20
	resolveTimeout = 20 * time.Second
	endMargin      = 20.0 // s, this much of the end of the recording may still be in the TV's buffer
	// ffmpeg opens only the network. Without crypto it will not take encrypted segments either.
	protocols = "http,https,tls,tcp,httpproxy"
	// How long to wait for a silent server, in microseconds. The TV has about 8 seconds in reserve.
	networkTimeout = "10000000"
)

// ffmpegFile is next to the helper, install.sh puts it there. A variable for the sake of tests.
var ffmpegFile = func() string {
	self, _ := os.Executable()
	return filepath.Join(filepath.Dir(self), "ffmpeg")
}()

// What the extension found on the page. Lists go from newest to oldest.
type siteRequest struct {
	File      string   `json:"file"` // a plain mp4, then playlists are not needed
	Playlists []string `json:"playlists"`
	Segments  []string `json:"segments"`
	Width     int      `json:"width"` // the frame the player shows now
	Height    int      `json:"height"`
	Place     float64  `json:"place"`    // s
	Duration  float64  `json:"duration"` // s, 0 for a live video
	Languages []string `json:"languages"`
}

// source gives the TV the original stream of the site: every connection has its own ffmpeg, without re-encoding.
type source struct {
	*visits
	request siteRequest
	gate    *gate
	running sync.WaitGroup

	// Filled in by prepare.
	file         string    // mp4
	video, audio *playlist // an HLS recording; audio if the sound is separate
	live         string    // live: the address for ffmpeg, at our proxy
	liveList     string    // live: the video playlist
	quality      string

	mu      sync.Mutex
	current *visit  // the latest connection, earlier ones do not count
	target  float64 // the place in the recording to start from
	place   float64 // how far the TV got
	grown   bool    // the position has grown since the connection started
	last    float64 // the previous position of the TV
	asked   time.Time
	done    bool // ffmpeg sent everything to the end
	failure error
}

func newSource(request siteRequest) (*source, error) {
	g, err := newGate()
	if err != nil {
		return nil, err
	}
	return &source{visits: newVisits(), request: request, gate: g, target: request.Place, place: request.Place}, nil
}

// close waits for ffmpeg to finish: after the helper exits there is no one to kill it.
func (s *source) close() {
	s.end()
	s.gate.close()
	stopped := make(chan struct{})
	go func() {
		s.running.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		log.Print("ffmpeg did not finish in time")
	}
}

func (s *source) isLive() bool { return s.live != "" }

// prepare finds the stream that plays on the page and checks that it suits the TV.
func (s *source) prepare(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	if _, err := os.Stat(ffmpegFile); err != nil {
		return because("noFfmpeg", "there is no ffmpeg next to the helper")
	}
	if s.request.File != "" {
		if !isWebAddress(s.request.File) {
			return because("badVideoAddress", "wrong video address")
		}
		s.file = s.request.File
		return s.probe(ctx)
	}
	return s.prepareHLS(ctx)
}

func (s *source) prepareHLS(ctx context.Context) error {
	addresses := s.request.Playlists[:min(len(s.request.Playlists), maxPlaylists)]
	if len(addresses) == 0 {
		return because("streamNotFound", "no stream found")
	}
	lists, errs := make([]*playlist, len(addresses)), make([]error, len(addresses))
	var wg sync.WaitGroup
	for i, address := range addresses {
		wg.Go(func() { lists[i], errs[i] = s.gate.fetch(ctx, address) })
	}
	wg.Wait()

	var masters, medias []int
	var reason error
	for i, p := range lists {
		switch {
		case errs[i] != nil:
			reason = errs[i]
		case p.isMaster():
			masters = append(masters, i)
		default:
			medias = append(medias, i)
		}
	}
	// First the playlists whose segments were loaded recently. The rest stay in loading order.
	age := func(i int) int {
		for n, address := range s.request.Segments {
			if lists[i].has(address) {
				return n
			}
		}
		return len(s.request.Segments)
	}
	slices.SortStableFunc(medias, func(a, b int) int { return age(a) - age(b) })
	// A master that refers to a playing playlist is more reliable than the others.
	linked := func(i int) int {
		for n, m := range medias {
			if lists[i].has(addresses[m]) {
				return n
			}
		}
		return len(medias)
	}
	slices.SortStableFunc(masters, func(a, b int) int { return linked(a) - linked(b) })

	for _, i := range masters {
		playing := ""
		for _, m := range medias {
			if slices.ContainsFunc(lists[i].variants, func(v variant) bool { return v.url == addresses[m] }) {
				playing = addresses[m]
				break
			}
		}
		err := s.take(ctx, lists[i], playing)
		if err == nil {
			return nil
		}
		reason = err
	}
	if len(medias) > 0 {
		i := medias[0]
		if err := s.use(ctx, addresses[i], lists[i], "", nil); err != nil {
			if len(masters) == 0 {
				reason = err
			}
			return reason
		}
		return nil
	}
	return reason
}

// take picks from a master playlist the variant the player plays, and its sound.
func (s *source) take(ctx context.Context, master *playlist, playing string) error {
	if master.encrypted {
		return errEncrypted
	}
	v, err := master.choose(playing, s.request.Width, s.request.Height)
	if err != nil {
		return err
	}
	video, err := s.gate.fetch(ctx, v.url)
	if err != nil {
		return err
	}
	address := master.soundtrack(v, s.request.Playlists, s.request.Languages)
	if address == "" || address == v.url {
		return s.use(ctx, v.url, video, "", nil)
	}
	audio, err := s.gate.fetch(ctx, address)
	if err != nil {
		return err
	}
	return s.use(ctx, v.url, video, address, audio)
}

// use settles on these playlists if they belong to the same video and ffmpeg can read them.
func (s *source) use(ctx context.Context, videoURL string, video *playlist, audioURL string, audio *playlist) error {
	if video.encrypted || audio != nil && audio.encrypted {
		return errEncrypted
	}
	if len(video.segments) == 0 || audio != nil && len(audio.segments) == 0 {
		return because("emptyPlaylist", "the playlist is empty")
	}
	s.video, s.audio, s.live, s.liveList = nil, nil, "", ""
	if video.ended {
		if math.Abs(video.total-s.request.Duration) > max(3, s.request.Duration*0.02) {
			return because("otherVideo", "the stream found belongs to another video")
		}
		s.video, s.audio = video, audio
	} else {
		// The address itself is not given to ffmpeg: its arguments are visible in the process list.
		s.live, s.liveList = s.gate.publish(masterFor(videoURL, audioURL)), videoURL
	}
	return s.probe(ctx)
}

// input builds the input for ffmpeg from the place target: arguments, address and the real start.
// skip: how much to cut off at the start so that the sound does not begin before the video.
func (s *source) input(target float64) (args []string, start, skip float64) {
	switch {
	case s.isLive():
		return []string{"-rw_timeout", networkTimeout, "-seg_max_retry", "2", "-live_start_index", "-4", "-i", s.live}, 0, 0
	case s.video != nil:
		i := s.video.at(target)
		start = s.video.segments[i].start
		address := s.gate.publish(s.video.from(i))
		if s.audio != nil {
			j := s.audio.at(start + 0.1)
			skip = start - s.audio.segments[j].start
			address = s.gate.publish(masterFor(address, s.gate.publish(s.audio.from(j))))
		}
		return []string{"-rw_timeout", networkTimeout, "-seg_max_retry", "2", "-i", address}, start, skip
	}
	args = []string{"-rw_timeout", networkTimeout, "-reconnect", "1", "-reconnect_delay_max", "4"}
	if target >= 1 {
		args, start = append(args, "-ss", fmt.Sprintf("%.3f", target)), target
	}
	return append(args, "-i", s.file), start, 0
}

// command prepares ffmpeg. The environment is empty except for the proxy that checks addresses.
func (s *source) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, ffmpegFile, args...)
	cmd.Env = []string{"http_proxy=" + s.gate.address()}
	cmd.WaitDelay = time.Second
	return cmd
}

var (
	videoLineRe = regexp.MustCompile(`Stream #0:\d+.*?: Video: (.*)`)
	audioLineRe = regexp.MustCompile(`Stream #0:\d+.*?: Audio: (.*)`)
	sizeRe      = regexp.MustCompile(`, (\d{2,5})x(\d{2,5})\b`)
	fpsRe       = regexp.MustCompile(`, ([\d.]+) fps`)
	addressRe   = regexp.MustCompile(`https?://[^\s'"]+`)
)

// probe looks at what is inside the stream: the playlist and the extension may not know it.
func (s *source) probe(ctx context.Context) error {
	input, _, _ := s.input(s.request.Place)
	args := append([]string{"-hide_banner", "-nostdin", "-protocol_whitelist", protocols}, input...)
	out, _ := s.command(ctx, args...).CombinedOutput() // without an output ffmpeg always ends with an error
	quality, err := describe(string(out))
	if err != nil {
		log.Printf("stream check: %v; %s", err, lastLines(string(out)))
		return err
	}
	s.quality = quality
	return nil
}

// describe reads the quality from ffmpeg's output and refuses what the TV cannot play.
func describe(out string) (string, error) {
	video, audio := videoLineRe.FindStringSubmatch(out), audioLineRe.FindStringSubmatch(out)
	if video == nil && audio == nil {
		return "", because("videoServerNoVideo", "the server did not give the video to the helper")
	}
	if video == nil || audio == nil {
		return "", because("noVideoOrAudio", "the stream has no video or no sound")
	}
	size := sizeRe.FindStringSubmatch(video[1])
	if !strings.HasPrefix(video[1], "h264") || !strings.HasPrefix(audio[1], "aac") || size == nil ||
		!strings.Contains(video[1], "yuv420p") && !strings.Contains(video[1], "yuvj420p") ||
		strings.Contains(video[1], "yuv420p1") { // 10 and 12 bit
		return "", errNoVariant
	}
	width, _ := strconv.Atoi(size[1])
	height, _ := strconv.Atoi(size[2])
	fps := 0.0
	if m := fpsRe.FindStringSubmatch(video[1]); m != nil {
		fps, _ = strconv.ParseFloat(m[1], 64)
	}
	if !playable(variant{width: width, height: height, fps: fps}) {
		return "", errNoVariant
	}
	// A wide film of 1920x800 is still 1080p.
	quality := fmt.Sprintf("%dp", max(height, int(math.Round(float64(width)*9/16))))
	if fps > 31 {
		quality += strconv.Itoa(int(math.Round(fps)))
	}
	return quality, nil
}

// serve runs ffmpeg for one connection of the TV.
func (s *source) serve(conn net.Conn) {
	s.running.Add(1)
	defer s.running.Done()
	v := s.enter()
	defer s.leave(v)
	target, more := s.begin(v)
	if !more {
		log.Print("the recording was sent to the end, the TV opened it again: nothing more to send")
		return
	}
	input, start, skip := s.input(target)
	s.shift(v, start-target)

	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-stats_period", "0.5", "-progress", "pipe:3",
		"-protocol_whitelist", protocols}
	if !s.isLive() {
		// 8 seconds in reserve are enough for the TV, after that send at playback speed.
		args = append(args, "-readrate", "1", "-readrate_initial_burst", "8")
	}
	args = append(args, input...)
	if skip > 0.3 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", skip-0.1))
	}
	args = append(args, "-map", "0:v:0", "-map", "0:a:0", "-c", "copy", "-muxdelay", "0", "-muxpreload", "0",
		"-flush_packets", "1", "-f", "mpegts", "pipe:1")
	seeks := s.file != "" && start > 0
	if seeks {
		// An mp4 starts from a key frame before start. How far before is seen from the timestamp of the first frame.
		args = append(args, "-map", "0:v:0", "-c", "copy", "-frames:v", "1", "-flush_packets", "1", "-f", "framecrc", "pipe:4")
	}
	cmd := s.command(v.ctx, args...)
	var stderr tail
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		s.fail(v, err)
		return
	}
	var sent float64
	var readers sync.WaitGroup
	pipes := []func(io.Reader){func(r io.Reader) { sent = readProgress(r) }}
	if seeks {
		pipes = append(pipes, func(r io.Reader) { readFirstFrame(r, func(delta float64) { s.shift(v, delta) }) })
	}
	for _, read := range pipes {
		r, w, err := os.Pipe()
		if err != nil {
			s.fail(v, err)
			return
		}
		defer w.Close()
		cmd.ExtraFiles = append(cmd.ExtraFiles, w)
		readers.Go(func() {
			defer r.Close()
			read(r)
		})
	}
	if err := cmd.Start(); err != nil {
		s.fail(v, dueTo(err, "ffmpegFailed", "ffmpeg did not start"))
		return
	}
	for _, w := range cmd.ExtraFiles {
		w.Close()
	}
	// A pause and the end of the show also break off a write to the TV that hangs.
	defer context.AfterFunc(v.ctx, func() { conn.Close() })()

	began, bytesSent := time.Now(), 0
	var refused error // the TV closed the connection
	buffer := make([]byte, 64<<10)
	for {
		n, err := stdout.Read(buffer)
		if n > 0 && refused == nil {
			conn.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
			written, e := conn.Write(buffer[:n])
			bytesSent += written
			if refused = e; e != nil {
				v.cancel() // ends ffmpeg
			}
		}
		if err != nil {
			break
		}
	}
	err = cmd.Wait()
	readers.Wait()
	ours := refused == nil && v.ctx.Err() == nil
	log.Printf("stream: connection %.1f s, %d bytes, sent %.1f s of video, ffmpeg finished by itself: %v",
		time.Since(began).Seconds(), bytesSent, sent, ours)
	if !ours {
		return
	}
	if s.reachedEnd(start+sent, stderr.String()) {
		s.finish(v)
		return
	}
	log.Printf("ffmpeg: %v; %s", err, lastLines(stderr.String()))
	s.fail(v, because("videoServerStopped", "the server stopped sending the video"))
}

// reachedEnd: ffmpeg finished because the video is over, not because of a break.
func (s *source) reachedEnd(sent float64, messages string) bool {
	if s.isLive() {
		p, err := s.gate.fetch(s.ended, s.liveList)
		return err == nil && p.ended
	}
	total := s.request.Duration
	if s.video != nil {
		total = s.video.total
	}
	if total <= 0 {
		return false // where the end is, is unknown
	}
	if sent > total-1.5 {
		return true
	}
	// Segment lengths in a playlist are sometimes rounded. But ffmpeg skips segments it cannot get
	// and also finishes without an error, so what it complained about is checked too.
	return sent > total-max(5, total*0.005) && !strings.Contains(messages, "rror") && !strings.Contains(messages, "ailed")
}

// begin marks a new connection and tells where to start it. The TV opens the stream
// twice in a row, so the place changes only if it has had time to show something.
// more is false if the TV has already taken the recording to the end: otherwise the tail would go in circles.
func (s *source) begin(v *visit) (target float64, more bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done && s.grown && s.nearEnd(s.place) {
		return 0, false
	}
	if s.grown {
		s.target = s.place
	}
	s.current, s.place, s.grown = v, s.target, false
	s.last, s.asked = 0, time.Now()
	s.done, s.failure = false, nil
	return s.target, true
}

// dropClients: after a pause the TV will need again what it took but has not shown.
func (s *source) dropClients() {
	s.mu.Lock()
	s.done = false
	s.mu.Unlock()
	s.visits.dropClients()
}

// shift: the stream started delta seconds after the place that was asked for.
func (s *source) shift(v *visit, delta float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == v {
		s.place = max(0, s.place+delta)
	}
}

func (s *source) finish(v *visit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = s.done || s.current == v
}

func (s *source) fail(v *visit, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == v {
		s.failure = err
	}
}

// moved takes in a position from the TV and tells whether it has grown. The increments are added up:
// what number the player starts counting from in a new connection is not known in advance.
func (s *source) moved(position string) bool {
	now, ok := parsePosition(position)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || s.current == nil {
		return false
	}
	step, limit := now-s.last, time.Since(s.asked).Seconds()+3
	s.last, s.asked = now, time.Now()
	if step <= 0 || step > limit {
		return false
	}
	s.place += step
	s.grown = true
	return true
}

func (s *source) state() (place float64, done bool, failure error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.place, s.done, s.failure
}

// nearEnd: no more is left to the end of the recording than lies in the TV's buffer.
func (s *source) nearEnd(place float64) bool {
	total := s.request.Duration
	return s.isLive() || place > total-endMargin
}

// parsePosition turns 0:01:02 or 0:01:02.500 into seconds.
func parsePosition(position string) (float64, bool) {
	parts := strings.Split(position, ":")
	if len(parts) != 3 {
		return 0, false
	}
	seconds := 0.0
	for _, part := range parts {
		n, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0, false
		}
		seconds = seconds*60 + n
	}
	return seconds, true
}

// readProgress returns the last timestamp ffmpeg wrote, in seconds.
func readProgress(r io.Reader) float64 {
	sent := 0.0
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		if value, ok := strings.CutPrefix(lines.Text(), "out_time_us="); ok {
			if n, err := strconv.ParseFloat(value, 64); err == nil {
				sent = max(sent, n/1e6)
			}
		}
	}
	return sent
}

// readFirstFrame waits in framecrc output for the timestamp of the first frame relative to the place sought.
func readFirstFrame(r io.Reader, found func(float64)) {
	num, den := 1.0, 0.0
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "#tb 0:") {
			fmt.Sscanf(line, "#tb 0: %f/%f", &num, &den)
		}
		if fields := strings.Split(line, ","); !strings.HasPrefix(line, "#") && len(fields) > 2 && den > 0 {
			pts, _ := strconv.ParseFloat(strings.TrimSpace(fields[2]), 64)
			found(pts * num / den)
		}
	}
}

// tail keeps only the end of ffmpeg's output.
type tail struct{ bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	if t.Len() > 64<<10 {
		t.Reset()
	}
	return t.Buffer.Write(p)
}

// lastLines prepares the end of ffmpeg's output for the log: only server names instead of addresses.
func lastLines(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	lines = lines[max(0, len(lines)-4):]
	return withoutAddresses(strings.Join(lines, " | "))
}

// withoutAddresses prepares foreign text for the log: one line, server names instead of addresses.
func withoutAddresses(text string) string {
	return addressRe.ReplaceAllStringFunc(strings.Join(strings.Fields(text), " "), hostOf)
}
