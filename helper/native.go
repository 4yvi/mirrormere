package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// Native Messaging: 4 bytes of length (little-endian) and JSON.

const maxNativeMessage = 1 << 20

// tvConfig: the chosen TV. The extension keeps it.
type tvConfig struct {
	IP       string `json:"ip"`
	MAC      string `json:"mac"`      // empty until known: then the TV is turned on with the remote
	UDN      string `json:"udn"`      // the permanent name of the player, used to find it at a new address
	Location string `json:"location"` // address of the player's description
	Name     string `json:"name"`
	Model    string `json:"model"`
}

// A message from the extension.
type inMessage struct {
	Type string   `json:"type"` // start, stop, pause, resume, stats, note, find
	TV   tvConfig `json:"tv"`   // find needs only ip, if the user typed it in
	Text string   `json:"text"` // a ready line: the summary for stats, the mode or the reason for a refusal for note
	// Site is there if the extension found the site's stream on the page: it is tried first.
	Site *siteRequest `json:"site"`
}

// A message to the extension.
type outMessage struct {
	Type     string `json:"type"` // ready, status, needKey, tv, found
	Port     int    `json:"port,omitempty"`
	Token    string `json:"token,omitempty"`
	State    string `json:"state,omitempty"`
	Position string `json:"position,omitempty"`
	Asked    bool   `json:"asked,omitempty"` // paused at the request of the extension, not with the remote
	// Why it did not work out, from the general to the particular.
	Reasons []reason   `json:"reasons,omitempty"`
	TV      *tvConfig  `json:"tv,omitempty"`  // what is new about the TV
	TVs     []tvConfig `json:"tvs,omitempty"` // the ones found
	// The rest is only about the site's stream.
	Quality string  `json:"quality,omitempty"`
	Live    bool    `json:"live,omitempty"`
	Place   float64 `json:"place,omitempty"` // s, how far the TV got in the recording
}

func readNative(r io.Reader) (inMessage, error) {
	var m inMessage
	var size uint32
	if err := binary.Read(r, binary.LittleEndian, &size); err != nil {
		return m, err
	}
	if size > maxNativeMessage {
		return m, fmt.Errorf("message too long: %d bytes", size)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return m, err
	}
	return m, json.Unmarshal(body, &m)
}

type nativeWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (n *nativeWriter) send(m outMessage) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	packet := binary.LittleEndian.AppendUint32(nil, uint32(len(body)))
	n.mu.Lock()
	defer n.mu.Unlock()
	_, err = n.w.Write(append(packet, body...))
	return err
}
