package main

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func description(name, udn string) string {
	return `<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device><friendlyName>Box</friendlyName><UDN>uuid:box</UDN>
<deviceList><device><friendlyName>` + name + `</friendlyName><modelName>Model 1</modelName><UDN>` + udn + `</UDN><serviceList><service>
<serviceType>urn:schemas-upnp-org:service:AVTransport:1</serviceType><controlURL>/control</controlURL></service></serviceList></device></deviceList></device></root>`
}

// The description address is taken only if it leads to the one who answered.
func TestSearchAnswer(t *testing.T) {
	from := net.IPv4(192, 168, 1, 50)
	for location, want := range map[string]string{
		"http://192.168.1.50:9197/dmr":      "http://192.168.1.50:9197/dmr",
		"http://192.168.1.50/d.xml":         "http://192.168.1.50:80/d.xml",
		"http://192.168.1.51:9197/dmr":      "",
		"http://127.0.0.1:9197/dmr":         "",
		"http://tv.example/dmr":             "",
		"http://192.168.1.50@10.0.0.1/dmr":  "",
		"https://192.168.1.50:9197/dmr":     "",
		"file:///etc/passwd":                "",
		"http://192.168.1.50:99999/dmr.xml": "",
	} {
		got, err := answerLocation([]byte("HTTP/1.1 200 OK\r\nLOCATION: "+location+"\r\nST: x\r\n"), from)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q, %v", location, got, err)
		}
	}
	tv, err := parseTV(description("Living\nroom &lt;b&gt;"+strings.Repeat("x", 500), "uuid:tv"))
	if err != nil || tv.UDN != "uuid:tv" || tv.Model != "Model 1" || !strings.HasPrefix(tv.Name, "Livingroom <b>x") || len(tv.Name) != maxNameSize {
		t.Errorf("description: %+v, %v", tv, err)
	}
	if mac := parseARP("? (192.168.1.50) at 2:0:0:0:0:1 on en0 ifscope [ethernet]\n"); mac != "02:00:00:00:00:01" {
		t.Errorf("MAC %q", mac)
	}
}

// Another player answers at the old address and ours has moved: the show finds it by UDN and reports the new address.
func TestMovedTVIsFoundByUDN(t *testing.T) {
	stranger, tv := newFakeTV(time.Minute), newFakeTV(time.Minute)
	stranger.udn, tv.udn = "uuid:other", "uuid:tv"
	defer stranger.Close()
	defer tv.Close()
	defer func(f func(context.Context, net.IP, func(tvConfig) bool) ([]tvConfig, error)) { findTVs = f }(findTVs)
	moved := defaultLocation(loopback, tv.port())
	findTVs = func(context.Context, net.IP, func(tvConfig) bool) ([]tvConfig, error) {
		return []tvConfig{
			{IP: "127.0.0.1", UDN: "uuid:other", Location: defaultLocation(loopback, stranger.port())},
			{IP: "127.0.0.1", UDN: "uuid:tv", Location: moved, MAC: "02:00:00:00:00:02"},
		}, nil
	}
	statuses, stdout, _ := os.Pipe()
	statuses.SetReadDeadline(time.Now().Add(15 * time.Second))
	s, err := newSession(tvConfig{IP: "127.0.0.1", MAC: "02:00:00:00:00:01", UDN: "uuid:tv", Location: defaultLocation(loopback, stranger.port())},
		nil, &nativeWriter{w: stdout}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	// No packets into the real network.
	s.mac = nil
	s.hub.push(unit{video: true, key: true, data: []byte{0, 0, 0, 1, 0x65}})
	s.hub.push(unit{data: []byte{0xFF, 0xF1}})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- s.run(ctx) }()
	var told *tvConfig
	for {
		m, err := readOut(statuses)
		if err != nil {
			t.Fatal(err)
		}
		if m.TV != nil {
			told = m.TV
		}
		if m.State == "playing" {
			break
		}
	}
	cancel()
	<-finished
	if told == nil || told.Location != moved || told.MAC != "02:00:00:00:00:02" || told.UDN != "uuid:tv" {
		t.Errorf("new address: %+v", told)
	}
	if stranger.count("Play") != 0 {
		t.Error("the show started on another player")
	}
}
