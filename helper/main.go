// The Mirrormere helper: takes an encoded tab from the Chrome extension and gives it
// to the built-in DLNA player of a TV. Chrome itself starts it.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const maxLogSize = 5 << 20

func main() {
	// Chrome could have crashed: writing to a closed stdout must not kill us before Stop reaches the TV.
	signal.Ignore(syscall.SIGPIPE)
	openLog()
	log.Print("helper started")

	messages := make(chan inMessage)
	go func() {
		defer close(messages)
		for {
			m, err := readNative(os.Stdin)
			if err != nil {
				log.Printf("stdin closed: %v", err)
				return
			}
			messages <- m
		}
	}()
	serve(messages, &nativeWriter{w: os.Stdout}, defaultPlayerPort)
	log.Print("helper finished")
}

// serve runs one show from start to stop.
func serve(messages <-chan inMessage, out *nativeWriter, playerPort int) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var s *session
	finished := make(chan error, 1)

	for {
		select {
		case m, ok := <-messages:
			if !ok {
				// Chrome kills the process 2 seconds after the channel closes, so Stop is short.
				cancel()
				if s != nil {
					s.stopTV(1500 * time.Millisecond)
				}
				return
			}
			switch m.Type {
			case "start":
				if s != nil {
					continue
				}
				var err error
				if s, err = newSession(m.TV, m.Site, out, playerPort); err != nil {
					log.Printf("start: %v", err)
					out.send(outMessage{Type: "status", State: "error", Reasons: reasonsOf(err)})
					return
				}
				defer s.close()
				go func() { finished <- s.run(ctx) }()
			case "find":
				if s != nil {
					continue
				}
				found := outMessage{Type: "found"}
				var err error
				if m.TV.IP != "" {
					found.TVs, err = findOne(ctx, m.TV.IP)
				} else {
					found.TVs, err = findTVs(ctx, nil, nil)
				}
				if err != nil {
					log.Printf("search: %v", err)
					found.Reasons = reasonsOf(err)
				}
				out.send(found)
				return
			case "stop":
				log.Print("stopped by the extension")
				cancel()
				if s == nil {
					out.send(outMessage{Type: "status", State: "stopped"})
					return
				}
			case "pause":
				if s != nil {
					s.askPause()
				}
			case "resume":
				if s != nil {
					s.askResume()
				}
			case "note":
				log.Printf("extension: %s", withoutAddresses(m.Text))
			case "stats":
				if s != nil {
					log.Printf("summary: %s; %s", m.Text, s.summary())
				}
			}
		case err := <-finished:
			s.stopTV(3 * time.Second)
			status := outMessage{Type: "status", State: "stopped"}
			if errors.Is(err, errTVOff) {
				status.State = "off"
			} else if errors.Is(err, errEnded) {
				status.State, status.Place = "ended", s.place()
			} else if !errors.Is(err, context.Canceled) {
				status.State, status.Reasons = "error", reasonsOf(err)
			}
			log.Printf("show ended: %s, %v", status.State, err)
			out.send(status)
			return
		}
	}
}

func openLog() {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	dir := filepath.Join(home, "Library", "Logs", "Mirrormere")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	path := filepath.Join(dir, "helper.log")
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(path); err == nil && info.Size() > maxLogSize {
		flags |= os.O_TRUNC
	}
	if f, err := os.OpenFile(path, flags, 0o600); err == nil {
		log.SetOutput(f)
	}
}
