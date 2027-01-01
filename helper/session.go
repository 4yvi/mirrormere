package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	wakeTimeout   = 45 * time.Second
	remoteTimeout = 3 * time.Minute
	mediaTimeout  = 20 * time.Second
	pollInterval  = time.Second
)

// Variables for the sake of tests.
var (
	idleLimit = 10 * time.Second // how long to wait for the TV to start taking the stream
	offLimit  = 30 * time.Second // how long the player is silent before the TV counts as turned off
	// The site's stream: how long the position on the TV may stand still.
	startLimit = 40 * time.Second // while it has not grown even once
	stallLimit = 20 * time.Second
	endLimit   = 5 * time.Second // after everything was sent
)

var (
	errTVOff = because("tvOff", "the TV was turned off")
	errEnded = errors.New("the recording is over")

	errOtherDevice  = because("otherDevice", "another device answers at the address of the TV")
	errBadTVAddress = because("badTVAddress", "wrong TV address")
)

// session is one show: from turning the TV on to stopping.
type session struct {
	out       *nativeWriter
	known     tvConfig         // what we know about the TV
	mac       net.HardwareAddr // nil if unknown
	stranger  bool             // something else answered at the address of the TV
	local     net.IP
	broadcast net.IP
	player    string // address and port of the player
	dlna      *dlna
	hub       *hub
	color     colorFix // for the frames from the extension
	ws        *wsServer
	tv        *tvServer
	source    *source       // the site's stream, nil if it was not found
	site      *tvServer     // serves source
	now       *tvServer     // what the TV is given now: site or tv
	pause     chan struct{} // a request to pause
	resume    chan struct{} // a request to resume after a pause

	mu       sync.Mutex
	started  bool // the TV was given our address, so it needs a Stop
	position string
}

func newSession(tv tvConfig, site *siteRequest, out *nativeWriter, playerPort int) (*session, error) {
	ip := net.ParseIP(tv.IP).To4()
	if ip == nil || !(ip.IsPrivate() || ip.IsLoopback()) {
		return nil, errBadTVAddress
	}
	s := &session{out: out, known: tv, mac: parseMAC(tv.MAC), pause: make(chan struct{}, 1), resume: make(chan struct{}, 1)}
	s.hub = newHub(func() { out.send(outMessage{Type: "needKey"}) })
	var err error
	if s.ws, err = newWSServer(func(u unit) { s.hub.push(s.color.apply(u)) }); err != nil {
		return nil, err
	}
	if site != nil {
		if s.source, err = newSource(*site); err != nil {
			s.close()
			return nil, err
		}
	}
	location := defaultLocation(ip, playerPort)
	if u, err := ownAddress(tv.Location, ip); err == nil {
		location = u.String()
	}
	// The TV could have moved to another network together with the router, then wake looks for it by UDN.
	if err := s.aim(ip, location); err != nil && (err != errNotHome || tv.UDN == "") {
		s.close()
		return nil, err
	}
	out.send(outMessage{Type: "ready", Port: s.ws.port(), Token: s.ws.token})
	return s, nil
}

func parseMAC(text string) net.HardwareAddr {
	mac, err := net.ParseMAC(text)
	if err != nil || len(mac) != 6 {
		return nil
	}
	return mac
}

// aim prepares a show on the TV at this address. The TV could have got a new address, so until
// the show starts it may be called again.
func (s *session) aim(ip net.IP, location string) error {
	u, err := ownAddress(location, ip)
	if err != nil {
		return err
	}
	local, broadcast, err := localAddress(ip)
	if err != nil {
		return err
	}
	tv, err := newTVServer(s.hub, local, ip)
	if err != nil {
		return err
	}
	var site *tvServer
	if s.source != nil {
		if site, err = newTVServer(s.source, local, ip); err != nil {
			tv.close()
			return err
		}
	}
	s.closeTVServers()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.local, s.broadcast, s.player, s.dlna = local, broadcast, u.Host, newDLNA(u.String())
	s.tv, s.site, s.now = tv, site, tv
	log.Printf("showing on %s, serving from %s", ip, local)
	return nil
}

func (s *session) closeTVServers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tv != nil {
		s.tv.close()
	}
	if s.site != nil {
		s.site.close()
	}
}

func (s *session) close() {
	s.ws.close()
	// Serving first, so that the TV does not open a new connection while we wait for ffmpeg.
	s.closeTVServers()
	if s.source != nil {
		s.source.close()
	}
}

func (s *session) status(state string, why error, position string) {
	m := outMessage{Type: "status", State: state, Reasons: reasonsOf(why), Position: position, Place: s.place()}
	if s.now == s.site && s.site != nil { // before that prepare is not done yet
		m.Quality, m.Live = s.source.quality, s.source.isLive()
	}
	s.out.send(m)
}

// place: how far the TV got in the recording.
func (s *session) place() float64 {
	if s.source == nil {
		return 0
	}
	place, _, _ := s.source.state()
	return place
}

func (s *session) run(ctx context.Context) error {
	prepared := make(chan error, 1)
	if s.source != nil {
		go func() { prepared <- s.source.prepare(ctx) }() // while the TV wakes up
	}
	if err := s.wake(ctx); err != nil {
		return err
	}
	if s.source != nil {
		err := <-prepared
		if err == nil {
			err = s.showSite(ctx)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errTVOff) || errors.Is(err, errEnded) || errors.Is(err, errOtherDevice) {
			return err
		}
		// The site's stream did not work. From here on wait for frames from the extension, however it takes them.
		log.Printf("the site's stream did not work: %v", err)
		s.source.end()
		s.now = s.tv
		s.status("fallback", err, "")
		return s.showFrames(ctx)
	}
	return s.showFrames(ctx)
}

// showSite gives the TV the original stream of the site.
func (s *session) showSite(ctx context.Context) error {
	s.now = s.site
	log.Printf("the site's stream: %s, live: %v", s.source.quality, s.source.isLive())
	s.status("opening", nil, "")
	if err := s.connect(ctx); err != nil {
		return err
	}
	if err := s.startPlayer(ctx); err != nil {
		return dueTo(err, "tvDidNotStart", "the TV did not start playing")
	}
	log.Print("the TV was sent the address of the site's stream and Play")
	return s.watch(ctx)
}

// showFrames gives the TV the frames the extension encodes.
func (s *session) showFrames(ctx context.Context) error {
	// At this state the extension starts encoding and sending frames.
	s.status("connecting", nil, "")
	if err := s.connect(ctx); err != nil {
		return err
	}
	select {
	case <-s.hub.ready:
	case <-s.ws.gone:
		return because("extensionGone", "the extension disconnected")
	case <-time.After(mediaTimeout):
		return because("noMedia", "the extension sent no video or sound")
	case <-ctx.Done():
		return ctx.Err()
	}

	if err := s.startPlayer(ctx); err != nil {
		return dueTo(err, "tvDidNotStart", "the TV did not start playing")
	}
	log.Print("the TV was sent the address of the stream and Play")
	return s.watch(ctx)
}

// connect finds out how to control the player and remembers what was not yet known about the TV.
func (s *session) connect(ctx context.Context) error {
	if err := s.dlna.connect(ctx); err != nil {
		return dueTo(err, "playerSilent", "the TV player does not answer")
	}
	tv := s.known
	tv.Location = s.dlna.descriptionURL
	fresh, err := parseTV(s.dlna.description)
	if tv.UDN != "" && (err != nil || !s.same(fresh)) {
		return errOtherDevice // present may not have got the description and so missed a stranger
	}
	if err == nil {
		tv.UDN, tv.Name, tv.Model = fresh.UDN, fresh.Name, fresh.Model
	}
	if s.mac == nil {
		tv.MAC = macOf(ctx, net.ParseIP(tv.IP))
	}
	s.remember(tv)
	return nil
}

// remember passes new facts about the TV to the extension.
func (s *session) remember(tv tvConfig) {
	if tv == s.known {
		return
	}
	s.known = tv
	s.mac = parseMAC(tv.MAC)
	s.out.send(outMessage{Type: "tv", TV: &tv})
}

// wake turns the TV on if its player does not answer, and finds it if its address changed.
func (s *session) wake(ctx context.Context) error {
	if s.dlna == nil && len(homeNetworks()) == 0 {
		return errNotHome
	}
	if s.dlna == nil && s.mac == nil { // the old address is not in the network of this Mac, and there is nothing to wake the TV with
		tvs, err := findTVs(ctx, nil, s.same)
		for _, tv := range tvs {
			if s.same(tv) {
				return s.move(tv)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log.Printf("search: %v", err)
		}
		return errNotHome
	}
	if s.dlna != nil {
		if s.present(ctx) {
			return nil
		}
		// The first request sometimes fails with “No route to host” although the TV is on.
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
		if s.present(ctx) {
			return nil
		}
	}
	found := make(chan tvConfig)
	if s.known.UDN != "" {
		searching, stop := context.WithCancel(ctx)
		defer stop()
		go search(searching, s.known.UDN, found)
	}
	if s.mac != nil {
		s.status("waking", nil, "")
		log.Print("the player does not answer, sending Wake-on-LAN")
		sendFailed := false
		ok, err := s.await(ctx, wakeTimeout, found, func() {
			if err := s.sendWake(); err != nil && !sendFailed {
				sendFailed = true
				log.Printf("Wake-on-LAN: %v", err)
			}
		})
		if ok || err != nil {
			return err
		}
	}
	if s.dlna == nil {
		return errNotHome
	}
	s.status("waiting", nil, "")
	log.Print("the TV did not wake up, waiting for the remote")
	ok, err := s.await(ctx, remoteTimeout, found, func() {})
	if ok || err != nil {
		return err
	}
	if s.stranger {
		return errOtherDevice
	}
	return because("tvNotOn", "the TV did not turn on")
}

// sendWake wakes the TV in its network or, if that is unknown, in all home networks of this Mac.
func (s *session) sendWake() error {
	if s.dlna != nil {
		return sendWakeOnLAN(s.local, s.broadcast, s.mac)
	}
	var failed error
	for _, n := range homeNetworks() {
		failed = errors.Join(failed, sendWakeOnLAN(n.IP.To4(), broadcastOf(n), s.mac))
	}
	return failed
}

// await repeats try once a second and checks whether the player showed up at the old or a new address.
func (s *session) await(ctx context.Context, limit time.Duration, found <-chan tvConfig, try func()) (bool, error) {
	started := time.Now()
	for time.Since(started) < limit {
		try()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(time.Second):
		case tv := <-found:
			if s.dlna != nil && tv.Location == s.dlna.descriptionURL {
				break
			}
			if err := s.move(tv); err != nil {
				log.Printf("the new address of the TV did not fit: %v", err)
			}
		}
		if s.present(ctx) {
			log.Printf("the player opened after %.1f s", time.Since(started).Seconds())
			return true, nil
		}
	}
	return false, nil
}

// search looks for the TV by UDN until cancelled and gives it to found.
func search(ctx context.Context, udn string, found chan<- tvConfig) {
	same := func(tv tvConfig) bool { return tv.UDN == udn }
	for {
		tvs, _ := findTVs(ctx, nil, same)
		for _, tv := range tvs {
			if !same(tv) {
				continue
			}
			select {
			case found <- tv:
			case <-ctx.Done():
			}
		}
		if sleep(ctx, time.Second) != nil {
			return
		}
	}
}

func (s *session) same(tv tvConfig) bool { return tv.UDN == s.known.UDN }

// move takes the show to the new address of the TV.
func (s *session) move(tv tvConfig) error {
	if err := s.aim(net.ParseIP(tv.IP).To4(), tv.Location); err != nil {
		return err
	}
	if tv.MAC == "" {
		tv.MAC = s.known.MAC
	}
	log.Print("the TV was found at a new address")
	s.remember(tv)
	return nil
}

// present: the player answers, and it is that very TV: its address could have gone to another device.
func (s *session) present(ctx context.Context) bool {
	s.stranger = false
	if s.dlna == nil || !portOpen(s.player) {
		return false
	}
	if s.known.UDN == "" {
		return true
	}
	body, err := s.dlna.describe(ctx, 2*time.Second)
	if err != nil {
		return true // just turning on, connect will wait
	}
	if tv, err := parseTV(body); err != nil || !s.same(tv) {
		log.Print(errOtherDevice)
		s.stranger = true
		return false
	}
	return true
}

// watch follows the show until it is stopped. Stop and Pause on the remote pause the show
// with no time limit: the tab stays captured, encoding goes on, the TV may come back.
// A show of the site's stream ends with an error if it stopped playing.
func (s *session) watch(ctx context.Context) error {
	feed := s.now.feed
	site := s.site != nil && s.now == s.site
	moved := time.Now() // when the position of the site's stream last grew
	var logged time.Time
	last := ""
	paused, played := false, false
	settling := false // Pause was sent, but the player may still answer PLAYING
	asked := false    // pause was pressed on the page, but the player has not started yet
	clicked := false  // asked to resume
	onPause := func() { asked = !paused }
	onResume := func() { // without a pause this is a cancel: the page plays again
		clicked = paused
		asked = false
	}
	foreign := false       // the TV took up other video during the pause
	stops := 0             // how many polls in a row the player is stopped
	started := time.Now()  // when the TV was given Play
	answered := time.Now() // when the player last answered
	joins := feed.joined() // how many times the stream was opened before the pause
	for {
		state, err := s.dlna.state(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			answered = time.Now()
		} else {
			state = "no answer"
			if time.Since(answered) > offLimit {
				s.forgetTV()
				return errTVOff
			}
		}
		if state != last {
			log.Printf("player: %s", state)
			last = state
		}
		if state == "STOPPED" || state == "NO_MEDIA_PRESENT" {
			stops++
		} else {
			stops = 0
		}
		// A stop may flash by for one poll, a pause from the remote is unambiguous.
		halted := stops >= 2 || state == "PAUSED_PLAYBACK"

		position, grew := "", false
		if site {
			if state == "PLAYING" && !paused {
				position, _ = s.dlna.position(ctx)
				grew = s.source.moved(position)
			}
			if grew || err != nil || paused {
				moved = time.Now()
			}
			if err := s.siteTrouble(time.Since(moved), played, stops >= 2 && !paused); err != nil && state != "PAUSED_PLAYBACK" {
				return err
			}
		}

		if err == nil && state != "PLAYING" && state != "TRANSITIONING" {
			settling = false
		}
		select {
		case <-s.pause:
			onPause()
		default:
		}
		select {
		case <-s.resume:
			onResume()
		default:
		}

		switch {
		case asked && !site && !paused && (played || state == "PLAYING"):
			asked = false
			if err := s.dlna.pause(ctx); err != nil {
				log.Printf("pause from the page: the TV refused: %v", err)
				break
			}
			log.Print("paused, from the page")
			paused, settling = true, true
			joins = feed.joined()
			feed.dropClients()
			s.out.send(outMessage{Type: "status", State: "paused", Asked: true})
		case paused && (clicked || !settling && (state == "PLAYING" || state == "TRANSITIONING")):
			// The player could have opened the stream again by itself, it started from the current place. Otherwise
			// it plays out the old part, and the address has to be given once more.
			reopened := !clicked && feed.reopened(joins)
			if !clicked && !reopened && state == "TRANSITIONING" {
				break // it is about to open the stream
			}
			if !clicked && !reopened && !s.playsOurs(ctx) {
				if !foreign {
					foreign = true
					s.forgetTV() // and do not stop other video at the end of the show
					log.Print("the TV plays other video, waiting for a click")
				}
				break
			}
			log.Printf("resuming, click: %v, stream opened again: %v", clicked, reopened)
			if !reopened {
				if err := s.replay(ctx); err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					log.Printf("could not resume: %v", err)
					s.status("paused", because("tvSilent", "the TV did not answer"), "")
					break
				}
			}
			s.status("resumed", nil, "")
			paused, played, settling, foreign, started = false, false, false, false, time.Now()
			moved = time.Now()
		case paused:
		case site && state == "PLAYING":
			// The TV answers PLAYING to an empty stream too, so only the position is trusted.
			if grew {
				played = true
				s.setPosition(position)
				s.status("playing", nil, position)
				if time.Since(logged) > 10*time.Second {
					logged = time.Now()
					log.Printf("the site's stream: TV position %q, place in the recording %.1f s", position, s.place())
				}
			}
		case state == "PLAYING":
			played = true
			position, _ := s.dlna.position(ctx)
			s.setPosition(position)
			s.status("playing", nil, position)
		case halted && played, site && state == "PAUSED_PLAYBACK",
			!site && err == nil && time.Since(started) > idleLimit && (halted || s.hub.idleFor() > idleLimit):
			log.Print("paused")
			paused = true
			joins = feed.joined()
			feed.dropClients()
			s.status("paused", nil, "")
		}

		clicked = false
		select {
		case <-s.ws.gone:
			return because("extensionGone", "the extension disconnected")
		case <-time.After(pollInterval):
		case <-s.pause:
			onPause()
		case <-s.resume:
			onResume()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// siteTrouble decides whether it is time to end a show of the site's stream: still, how long the position
// on the TV has not moved, played, whether it ever grew, stopped, whether the player is stopped.
func (s *session) siteTrouble(still time.Duration, played, stopped bool) error {
	limit := startLimit
	if played {
		limit = stallLimit
	}
	place, done, failure := s.source.state()
	switch {
	case failure != nil:
		return failure
	case done && s.source.nearEnd(place) && (stopped || still > endLimit):
		return errEnded
	case still > limit:
		return because("tvShowsNothing", "the TV does not play this stream")
	}
	return nil
}

func (s *session) setPosition(position string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.position = position
}

// replay gives the TV the address of the stream again: a new connection starts from the current place.
func (s *session) replay(ctx context.Context) error {
	s.now.feed.dropClients()
	return s.startPlayer(ctx)
}

// startPlayer gives the TV the address of the stream and Play.
func (s *session) startPlayer(ctx context.Context) error {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	joins := s.now.feed.joined()
	if err := s.dlna.setURI(ctx, s.now.url); err != nil {
		return err
	}
	err := retry(ctx, 3, func() error {
		err := s.dlna.play(ctx)
		if isBusy(err) {
			if state, _ := s.dlna.state(ctx); state == "PLAYING" || state == "TRANSITIONING" {
				return nil // started by itself when it got the address
			}
		}
		return err
	})
	if isBusy(err) && s.now.feed.reopened(joins) {
		return nil
	}
	return err
}

// playsOurs: the player has our stream open. The path is random and will not match another address.
func (s *session) playsOurs(ctx context.Context) bool {
	uri, err := s.dlna.currentURI(ctx)
	if err != nil {
		log.Printf("could not find out what the TV plays: %v", err)
	}
	return strings.HasSuffix(uri, s.now.path)
}

// askPause: pause was pressed on the page.
func (s *session) askPause() {
	select {
	case s.pause <- struct{}{}:
	default:
	}
}

// askResume: the extension asked to resume.
func (s *session) askResume() {
	select {
	case s.resume <- struct{}{}:
	default:
	}
}

// forgetTV: the player does not answer or plays other video, it does not need a Stop.
func (s *session) forgetTV() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = false
}

// stopTV stops the player if a show was started on it. The stream is closed before Stop:
// a player waiting for new data from it does not answer Stop.
func (s *session) stopTV(timeout time.Duration) {
	s.mu.Lock()
	started := s.started
	s.started = false
	s.mu.Unlock()
	s.hub.end()
	if s.source != nil {
		s.source.end()
	}
	if !started {
		return
	}
	// The show is already cancelled, but Stop is needed. The TV may be silent, so both attempts share one time limit.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := retry(ctx, 2, func() error { return s.dlna.stop(ctx, timeout) }); err != nil {
		log.Printf("Stop did not reach the TV: %v", err)
		return
	}
	log.Print("Stop sent to the TV")
}

func (s *session) summary() string {
	s.mu.Lock()
	position := s.position
	s.mu.Unlock()
	return fmt.Sprintf("%s, TV position %q", s.hub.summary(), position)
}
