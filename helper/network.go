package main

import (
	"bytes"
	"net"
	"time"
)

var errNotHome = because("notHome", "the TV is not on the same network as this Mac")

// localAddress finds the address of the Mac that connects to the TV, and the broadcast
// address of that network. A VPN address will not do: the TV is not in its network.
func localAddress(tv net.IP) (local, broadcast net.IP, err error) {
	var routed net.IP
	if c, err := net.Dial("udp4", net.JoinHostPort(tv.String(), "9")); err == nil { // sends nothing
		routed = c.LocalAddr().(*net.UDPAddr).IP
		c.Close()
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, nil, err
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.To4() == nil || !n.Contains(tv) {
			continue
		}
		if local == nil || n.IP.Equal(routed) {
			local = n.IP.To4()
			broadcast = broadcastOf(n)
		}
	}
	if local == nil {
		return nil, nil, errNotHome
	}
	return local, broadcast, nil
}

func broadcastOf(n *net.IPNet) net.IP {
	local, broadcast := n.IP.To4(), make(net.IP, 4)
	for i := range broadcast {
		broadcast[i] = local[i] | ^n.Mask[len(n.Mask)-4+i]
	}
	return broadcast
}

func sendWakeOnLAN(local, broadcast net.IP, mac net.HardwareAddr) error {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local})
	if err != nil {
		return err
	}
	defer c.Close()
	packet := append(bytes.Repeat([]byte{0xFF}, 6), bytes.Repeat(mac, 16)...)
	for _, dst := range []net.IP{broadcast, net.IPv4bcast} {
		for _, port := range []int{9, 7} {
			if _, e := c.WriteToUDP(packet, &net.UDPAddr{IP: dst, Port: port}); e != nil {
				err = e
			}
		}
	}
	return err
}

func portOpen(address string) bool {
	c, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
