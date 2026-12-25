package advertise

import (
	"bytes"
	"log"
	"net"
	"os"
	"strings"
	"testing"

	"filesyncengine/internal/config"
)

func TestPinnedPrivateAdvertiseYieldsToDetectedAddress(t *testing.T) {
	cfg := config.Config{
		NodeName: "kiki",
		API: config.APIConfig{
			Listen:          "0.0.0.0:22420",
			Key:             "secret",
			AdvertiseURL:    "https://192.168.86.154:22420",
			AdvertisePinned: true,
		},
	}
	got, err := ResolveWithHost(cfg, "", "192.168.86.15")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://192.168.86.15:22420" {
		t.Fatalf("advertise URL = %s", got)
	}
}

func TestPinnedPrivateAddressIsKeptWhenDetectionIsEmpty(t *testing.T) {
	cfg := config.Config{
		NodeName: "neko",
		API: config.APIConfig{
			Listen:          "0.0.0.0:22420",
			Key:             "secret",
			AdvertiseURL:    "https://192.168.1.206:22420",
			AdvertisePinned: true,
		},
	}
	got, err := ResolveWithHost(cfg, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://192.168.1.206:22420" {
		t.Fatalf("pinned LAN address was dropped when detection was empty: %s", got)
	}
}

func TestDetectHostUsesTheDefaultRouteInterface(t *testing.T) {
	previousAddrs := listHostAddrs
	previousRoute := readRouteTable
	previousFIB := readFIB
	previousDial := dialLocalSource
	listHostAddrs = func() []hostAddr {
		return []hostAddr{{Name: "eth0", IP: net.ParseIP("192.168.86.15")}}
	}
	readRouteTable = func() ([]byte, error) {
		return []byte("Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\neth0 00000000 0101A8C0 0003 0 0 0 00000000 0 0 0\n"), nil
	}
	readFIB = func() ([]byte, error) { return nil, os.ErrNotExist }
	dialLocalSource = func(net.IP) net.IP { return nil }
	t.Cleanup(func() {
		listHostAddrs = previousAddrs
		readRouteTable = previousRoute
		readFIB = previousFIB
		dialLocalSource = previousDial
	})
	if got := DetectHost(); got != "192.168.86.15" {
		t.Fatalf("detected = %q", got)
	}
	cfg := config.Config{API: config.APIConfig{
		Listen: "0.0.0.0:22420", Key: "secret",
		AdvertiseURL: "https://192.168.86.154:22420", AdvertisePinned: true,
	}}
	got, err := ResolveWithHost(cfg, "", DetectHost())
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://192.168.86.15:22420" {
		t.Fatalf("advertise URL = %s", got)
	}
}

func TestRouteSourceReplacesAnEmptyInterfaceList(t *testing.T) {
	previousAddrs := listHostAddrs
	previousRoute := readRouteTable
	previousFIB := readFIB
	previousDial := dialLocalSource
	listHostAddrs = func() []hostAddr {
		return []hostAddr{{Name: "eth0", IP: net.ParseIP("172.17.0.2")}}
	}
	readRouteTable = func() ([]byte, error) {
		return []byte("Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\neth0 00000000 0101A8C0 0003 0 0 0 00000000 0 0 0\n"), nil
	}
	readFIB = func() ([]byte, error) {
		return []byte("Main:\n |-- 192.168.86.15\n /32 host LOCAL\n"), nil
	}
	dialLocalSource = func(net.IP) net.IP { return net.ParseIP("192.168.86.15") }
	t.Cleanup(func() {
		listHostAddrs = previousAddrs
		readRouteTable = previousRoute
		readFIB = previousFIB
		dialLocalSource = previousDial
	})
	if got := DetectHost(); got != "192.168.86.15" {
		t.Fatalf("detected = %q", got)
	}
}

func TestStalePinWarningIsOnceUntilTheAddressChanges(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	resetPinWarning()
	t.Cleanup(func() {
		log.SetOutput(previous)
		resetPinWarning()
	})
	cfg := config.Config{API: config.APIConfig{
		Listen: "0.0.0.0:22420", Key: "secret",
		AdvertiseURL: "https://192.168.86.154:22420", AdvertisePinned: true,
	}}
	_, _ = ResolveWithHost(cfg, "", "")
	_, _ = ResolveWithHost(cfg, "", "")
	if strings.Count(buf.String(), "advertise.pin.stale") != 0 {
		t.Fatalf("empty detection warned about a pin: %q", buf.String())
	}
	_, _ = ResolveWithHost(cfg, "", "192.168.86.15")
	_, _ = ResolveWithHost(cfg, "", "192.168.86.15")
	if strings.Count(buf.String(), "advertise.pin.stale") != 1 {
		t.Fatalf("warnings = %q", buf.String())
	}
	_, _ = ResolveWithHost(cfg, "", "192.168.86.20")
	if strings.Count(buf.String(), "advertise.pin.stale") != 2 {
		t.Fatalf("warnings after a new detection = %q", buf.String())
	}
}

func TestEmptyDetectionDoesNotMarkAPinnedLANAddressStale(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	resetPinWarning()
	t.Cleanup(func() {
		log.SetOutput(previous)
		resetPinWarning()
	})
	if stalePrivatePin("https://192.168.1.206:22420", "") {
		t.Fatal("empty detection treated a pinned LAN address as stale")
	}
	if stalePrivatePin("https://192.168.1.206:22420", "192.168.1.206") {
		t.Fatal("matching detection treated a pinned LAN address as stale")
	}
	if !stalePrivatePin("https://192.168.1.206:22420", "192.168.1.50") {
		t.Fatal("mismatched detection did not treat a pinned LAN address as stale")
	}
	cfg := config.Config{API: config.APIConfig{
		Listen: "0.0.0.0:22420", Key: "secret",
		AdvertiseURL: "https://192.168.1.206:22420", AdvertisePinned: true,
	}}
	got, err := ResolveWithHost(cfg, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://192.168.1.206:22420" {
		t.Fatalf("advertise URL = %s", got)
	}
	if strings.Contains(buf.String(), "advertise.pin.stale") {
		t.Fatalf("empty detection logged a stale pin: %q", buf.String())
	}
	got, err = ResolveWithHost(cfg, "", "192.168.1.50")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://192.168.1.50:22420" {
		t.Fatalf("mismatched pin was kept: %s", got)
	}
	if !strings.Contains(buf.String(), `"detected":"192.168.1.50"`) {
		t.Fatalf("mismatch warning = %q", buf.String())
	}
}

func TestContainerLANDetectedWhenInterfacesAreHidden(t *testing.T) {
	previousAddrs := listHostAddrs
	previousRoute := readRouteTable
	previousFIB := readFIB
	previousDial := dialLocalSource
	listHostAddrs = func() []hostAddr { return nil }
	readRouteTable = func() ([]byte, error) {
		return []byte("Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\neth0 00000000 0101A8C0 0003 0 0 0 00000000 0 0 0\n"), nil
	}
	readFIB = func() ([]byte, error) {
		return []byte("Main:\n  +-- 0.0.0.0/0\nLocal:\n  +-- 192.168.86.0/24\n     |-- 192.168.86.15\n        /32 host LOCAL\n     |-- 192.168.86.255\n        /32 link BROADCAST\n"), nil
	}
	dialLocalSource = func(net.IP) net.IP { return nil }
	t.Cleanup(func() {
		listHostAddrs = previousAddrs
		readRouteTable = previousRoute
		readFIB = previousFIB
		dialLocalSource = previousDial
	})
	if got := DetectHost(); got != "192.168.86.15" {
		t.Fatalf("detected = %q", got)
	}
	cfg := config.Config{API: config.APIConfig{
		Listen: "0.0.0.0:22420", Key: "secret",
		AdvertiseURL: "https://192.168.86.154:22420", AdvertisePinned: true,
	}}
	got, err := ResolveWithHost(cfg, "", DetectHost())
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://192.168.86.15:22420" {
		t.Fatalf("advertise URL = %s", got)
	}
}

func TestBridgeNamedInterfaceStillDetectsTheLAN(t *testing.T) {
	previousAddrs := listHostAddrs
	previousRoute := readRouteTable
	previousFIB := readFIB
	previousDial := dialLocalSource
	listHostAddrs = func() []hostAddr {
		return []hostAddr{{Name: "br0", IP: net.ParseIP("192.168.86.15")}, {Name: "docker0", IP: net.ParseIP("172.17.0.1")}}
	}
	readRouteTable = func() ([]byte, error) {
		return []byte("Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\nbr0 00000000 0101A8C0 0003 0 0 0 00000000 0 0 0\n"), nil
	}
	readFIB = func() ([]byte, error) { return nil, os.ErrNotExist }
	dialLocalSource = func(net.IP) net.IP { return nil }
	t.Cleanup(func() {
		listHostAddrs = previousAddrs
		readRouteTable = previousRoute
		readFIB = previousFIB
		dialLocalSource = previousDial
	})
	if got := DetectHost(); got != "192.168.86.15" {
		t.Fatalf("detected = %q", got)
	}
}

func TestLinkLocalOnTheLoopbackInterfaceIsNotRemoteProof(t *testing.T) {
	previous := listInterfaceAddrs
	listInterfaceAddrs = func(includeLoopback bool) []hostAddr {
		if !includeLoopback {
			return nil
		}
		return []hostAddr{{Name: "lo0", IP: net.ParseIP("fe80::1")}}
	}
	t.Cleanup(func() { listInterfaceAddrs = previous })
	if DialbackProvesRemoteReachability("fe80::1") {
		t.Fatal("fe80::1 on lo0 counted as remote reachability")
	}
}

func TestObservedForeignLANIsNotAdopted(t *testing.T) {
	urls := observationURLs(config.Config{API: config.APIConfig{Listen: "0.0.0.0:22420"}}, Observations{
		ObservedIPs: []string{"192.168.1.101"},
	})
	for _, raw := range urls {
		if strings.Contains(raw, "192.168.1.101") {
			t.Fatalf("foreign LAN address was adopted: %v", urls)
		}
	}
}
