package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// Searching for players in the home network over SSDP. Anyone can answer, so only the address the answer
// came from is trusted, and only that address is visited.

const (
	answerTime  = 3 * time.Second // how long answers are collected
	searchTime  = 4 * time.Second // including reading the descriptions
	maxAnswers  = 64
	maxPerHost  = 8
	maxNameSize = 100
)

var ssdpGroup = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}

const searchRequest = "M-SEARCH * HTTP/1.1\r\n" +
	"HOST: 239.255.255.250:1900\r\n" +
	"MAN: \"ssdp:discover\"\r\n" +
	"MX: 2\r\n" +
	"ST: urn:schemas-upnp-org:device:MediaRenderer:1\r\n\r\n"

var errNoNetwork = because("noNetwork", "this Mac is not connected to a home network")

// findTVs searches for players. A variable for the sake of tests.
var findTVs = searchNetwork

// findOne looks for a TV at an address the user typed in.
func findOne(ctx context.Context, address string) ([]tvConfig, error) {
	ip := net.ParseIP(address).To4()
	if ip == nil || !ip.IsPrivate() {
		return nil, errBadTVAddress
	}
	if _, _, err := localAddress(ip); err != nil {
		return nil, err
	}
	same := func(tv tvConfig) bool { return tv.IP == ip.String() }
	tvs, err := findTVs(ctx, ip, same)
	return slices.DeleteFunc(tvs, func(tv tvConfig) bool { return !same(tv) }), err
}

// searchNetwork asks all home networks of this Mac and, if ask is given, that address as well.
// Ends early when enough agrees to a TV that was found.
func searchNetwork(ctx context.Context, ask net.IP, enough func(tvConfig) bool) ([]tvConfig, error) {
	networks := homeNetworks()
	if len(networks) == 0 {
		return nil, errNoNetwork
	}
	ctx, cancel := context.WithTimeout(ctx, searchTime)
	defer cancel()

	var work sync.WaitGroup
	var mu sync.Mutex
	var found []tvConfig
	var blocked error
	seen, perHost := map[string]bool{}, map[string]int{}
	check := func(ip net.IP, location string) {
		mu.Lock()
		defer mu.Unlock()
		host := ip.String()
		if seen[location] || len(seen) >= maxAnswers || perHost[host] >= maxPerHost {
			return
		}
		seen[location] = true
		perHost[host]++
		work.Go(func() {
			tv, err := readTV(ctx, ip, location)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("search: the description from %s did not fit: %v", host, err)
				}
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.ContainsFunc(found, func(other tvConfig) bool { return other.UDN == tv.UDN && other.IP == tv.IP }) {
				found = append(found, tv)
			}
			if enough != nil && enough(tv) {
				cancel()
			}
		})
	}
	if ask != nil {
		check(ask, defaultLocation(ask, defaultPlayerPort)) // a Samsung may not answer a request sent to it directly
	}
	for _, network := range networks {
		work.Go(func() {
			if err := askNetwork(ctx, network, ask, check); err != nil {
				log.Printf("search from %s: %v", network.IP, err)
				mu.Lock()
				blocked = err
				mu.Unlock()
			}
		})
	}
	work.Wait()
	log.Printf("search: %d players", len(found))
	if len(found) == 0 && blocked != nil {
		return nil, dueTo(blocked, "searchBlocked", "the request was not sent to the network")
	}
	return found, nil
}

// homeNetworks: IPv4 networks this Mac is connected to directly. IP in each is the address of the Mac. A VPN
// does not get here: its connection is point-to-point, and its addresses are often not private ones.
func homeNetworks() []*net.IPNet {
	var networks []*net.IPNet
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&(net.FlagPointToPoint|net.FlagLoopback) != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
				networks = append(networks, n)
			}
		}
	}
	return networks
}

// askNetwork sends the request to one network and passes the answers to check.
func askNetwork(ctx context.Context, network *net.IPNet, ask net.IP, check func(net.IP, string)) error {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: network.IP})
	if err != nil {
		return err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	// Without this the request would take the default route, that is, go into a VPN.
	if err := sendFrom(c, network.IP); err != nil {
		return err
	}
	send := func() error {
		if ask != nil && network.Contains(ask) {
			c.WriteToUDP([]byte(searchRequest), &net.UDPAddr{IP: ask, Port: ssdpGroup.Port})
		}
		_, err := c.WriteToUDP([]byte(searchRequest), ssdpGroup)
		return err
	}
	sent := send()
	// Packets get lost over Wi-Fi, so the request is repeated.
	for _, delay := range []time.Duration{400 * time.Millisecond, time.Second} {
		defer time.AfterFunc(delay, func() { send() }).Stop()
	}
	c.SetReadDeadline(time.Now().Add(answerTime))
	packet := make([]byte, 8<<10)
	for {
		n, from, err := c.ReadFromUDP(packet)
		if err != nil {
			return sent // time is up or the search is over
		}
		if !network.Contains(from.IP) {
			continue
		}
		if location, err := answerLocation(packet[:n], from.IP); err == nil {
			check(from.IP.To4(), location)
		}
	}
}

// sendFrom sets which address of the Mac the request is sent from.
func sendFrom(c *net.UDPConn, local net.IP) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var failed error
	err = raw.Control(func(fd uintptr) {
		failed = syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, [4]byte(local.To4()))
	})
	return errors.Join(err, failed)
}

// answerLocation takes the address of the player's description from a search answer.
func answerLocation(packet []byte, from net.IP) (string, error) {
	// Some devices forget the end of the headers.
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(append(bytes.Clone(packet), "\r\n\r\n"...))), nil)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("refused")
	}
	u, err := ownAddress(resp.Header.Get("Location"), from)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// ownAddress parses an address and checks that it leads to ip. The result always has a port.
func ownAddress(address string, ip net.IP) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.User != nil || !ip.Equal(net.ParseIP(u.Hostname())) {
		return nil, errors.New("the description address does not lead to the TV")
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, errors.New("wrong port")
	}
	u.Host = net.JoinHostPort(u.Hostname(), port)
	return u, nil
}

// defaultLocation: where Samsung TVs keep the description.
func defaultLocation(ip net.IP, port int) string {
	return "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(port)) + "/dmr"
}

// readTV reads the description of a player and finds out its MAC.
func readTV(ctx context.Context, ip net.IP, location string) (tvConfig, error) {
	body, err := newDLNA(location).describe(ctx, 2*time.Second)
	if err != nil {
		return tvConfig{}, err
	}
	tv, err := parseTV(body)
	if err != nil {
		return tvConfig{}, err
	}
	tv.IP, tv.Location = ip.String(), location
	tv.MAC = macOf(ctx, ip)
	return tv, nil
}

type upnpDevice struct {
	Name     string `xml:"friendlyName"`
	Model    string `xml:"modelName"`
	UDN      string `xml:"UDN"`
	Services []struct {
		Type string `xml:"serviceType"`
	} `xml:"serviceList>service"`
	Devices []upnpDevice `xml:"deviceList>device"`
}

// parseTV finds the device with AVTransport in a description.
func parseTV(description string) (tvConfig, error) {
	var root struct {
		Device upnpDevice `xml:"device"`
	}
	if err := xml.Unmarshal([]byte(description), &root); err != nil {
		return tvConfig{}, err
	}
	d := root.Device.player()
	if d == nil {
		return tvConfig{}, errNoAVTransport
	}
	tv := tvConfig{UDN: clean(d.UDN), Name: clean(d.Name), Model: clean(d.Model)}
	if tv.UDN == "" {
		return tvConfig{}, errors.New("the description has no UDN")
	}
	return tv, nil
}

func (d *upnpDevice) player() *upnpDevice {
	for _, s := range d.Services {
		if strings.Contains(s.Type, ":AVTransport:") {
			return d
		}
	}
	for i := range d.Devices {
		if p := d.Devices[i].player(); p != nil {
			return p
		}
	}
	return nil
}

// clean removes line breaks and invisible characters from a foreign string and limits its length.
func clean(s string) string {
	runes := []rune(strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)))
	return string(runes[:min(len(runes), maxNameSize)])
}

var arpRe = regexp.MustCompile(` at ([0-9a-f]{1,2}(?::[0-9a-f]{1,2}){5}) on `)

// macOf takes the MAC from the neighbour table of this Mac. Empty if the TV is not there.
func macOf(ctx context.Context, ip net.IP) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/arp", "-n", ip.String()).Output()
	if err != nil {
		return ""
	}
	return parseARP(string(out))
}

// parseARP: arp leaves out leading zeros, “2:0:0:0:0:1”.
func parseARP(out string) string {
	m := arpRe.FindStringSubmatch(out)
	if m == nil {
		return ""
	}
	mac := make(net.HardwareAddr, 0, 6)
	for part := range strings.SplitSeq(m[1], ":") {
		n, _ := strconv.ParseUint(part, 16, 8)
		mac = append(mac, byte(n))
	}
	return mac.String()
}
