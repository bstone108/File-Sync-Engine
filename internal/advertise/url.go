// Package advertise chooses the URL other engines use to reach this node's API.
package advertise

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"filesyncengine/internal/config"
	"filesyncengine/internal/routing"
	"filesyncengine/internal/structuredlog"
)

// EnvVar overrides auto-detection. Set it at install or first start.
const EnvVar = "FSE_ADVERTISE_URL"

// EnvVarList is a comma- or whitespace-separated list of extra reachable API
// URLs. The first usable entry is the advertise URL when EnvVar is empty.
const EnvVarList = "FSE_ADVERTISE_URLS"

// EnvPublishedAPIPort is the host port mapped to the API listener. The web GUI
// combines it with the host name the browser used to open the console.
const EnvPublishedAPIPort = "FSE_PUBLISHED_API_PORT"

// Ensure persists the reachable API URL when it is missing, overridden, or
// still a container-internal address. An empty FSE_ADVERTISE_URL keeps a
// stored URL that peers can already reach.
func Ensure(configPath string) (config.Config, error) {
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		return config.Config{}, err
	}
	before := cfg.API.AdvertiseURL
	applyErr := Apply(&cfg, os.Getenv(EnvVar))
	if cfg.API.AdvertiseURL == before {
		return cfg, applyErr
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return config.Config{}, err
	}
	if err := config.WriteFileAtomic(configPath, append(data, '\n'), 0o600); err != nil {
		return config.Config{}, err
	}
	return cfg, applyErr
}

// Apply sets cfg.API.AdvertiseURL from an explicit override, a saved
// host-reachable URL, published port mappings, a verified learned address,
// or a detected address. A stored Docker bridge URL is cleared when nothing
// better is available.
func Apply(cfg *config.Config, envOverride string) error {
	resolved, err := resolve(*cfg, envOverride, DetectHost(), CurrentObservations())
	if err != nil {
		if ContainerInternalURL(cfg.API.AdvertiseURL) {
			cfg.API.AdvertiseURL = ""
		}
		return err
	}
	cfg.API.AdvertiseURL = resolved
	return nil
}

// ResolveWithHost picks the reachable API URL. An explicit override wins, then
// FSE_ADVERTISE_URLS, then a stored URL, then a published host port, then
// detectedHost. Docker bridge and other container-internal addresses are skipped.
// Learned observations are applied by Apply and ResolveWithObservations.
func ResolveWithHost(cfg config.Config, envOverride, detectedHost string) (string, error) {
	return resolve(cfg, envOverride, detectedHost, Observations{})
}

// ResolveWithObservations applies the same order as ResolveWithHost and, before
// the locally detected address, accepts verified GUI, peer-observed, and NAT
// candidates from obs.
func ResolveWithObservations(cfg config.Config, envOverride, detectedHost string, obs Observations) (string, error) {
	return resolve(cfg, envOverride, detectedHost, obs)
}

func stalePrivatePin(saved, detectedHost string) bool {
	savedHost := hostOf(saved)
	ip := net.ParseIP(savedHost)
	if ip == nil || !ip.IsPrivate() || ip.IsLoopback() {
		return false
	}
	detectedHost = strings.TrimSpace(hostOf(detectedHost))
	// Docker bridge containers often cannot see the host LAN address, so
	// DetectHost returns "". An empty detection is not evidence that a
	// pinned private LAN address is stale.
	if detectedHost == "" {
		return false
	}
	return !strings.EqualFold(savedHost, detectedHost)
}

func hostOf(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := parsed.Hostname()
	return host
}

var pinWarn struct {
	mu  sync.Mutex
	key string
}

func resetPinWarning() {
	pinWarn.mu.Lock()
	pinWarn.key = ""
	pinWarn.mu.Unlock()
}

func structuredlogWarnPinned(saved, detected string) {
	key := saved + "\x00" + detected
	pinWarn.mu.Lock()
	if pinWarn.key == key {
		pinWarn.mu.Unlock()
		return
	}
	pinWarn.key = key
	pinWarn.mu.Unlock()
	structuredlog.Event("warn", "advertise.pin.stale", "pinned LAN advertise address does not match the detected address", map[string]any{
		"pinned": saved, "detected": detected,
	})
}

func resolve(cfg config.Config, envOverride, detectedHost string, obs Observations) (string, error) {
	stalePin := false
	if cfg.API.AdvertisePinned {
		saved := strings.TrimSpace(cfg.API.AdvertiseURL)
		if stalePrivatePin(saved, detectedHost) {
			stalePin = true
			structuredlogWarnPinned(saved, detectedHost)
		} else if saved != "" && !ContainerInternalURL(saved) && !skipTailscale(saved) {
			return Normalize(saved, cfg)
		}
	}
	for _, candidate := range explicitCandidates(envOverride) {
		if skipTailscale(candidate) || !HostReachable(candidate) {
			continue
		}
		return Normalize(candidate, cfg)
	}
	for _, candidate := range PublishedAPIURLs(cfg) {
		if skipTailscale(candidate) || !HostReachable(candidate) {
			continue
		}
		return Normalize(candidate, cfg)
	}
	if saved := strings.TrimSpace(cfg.API.AdvertiseURL); !stalePin && savedAdvertiseOK(saved) {
		return Normalize(saved, cfg)
	}
	if candidate, ok := publishedPortCandidate(detectedHost); ok && HostReachable(candidate) {
		return Normalize(candidate, cfg)
	}
	for _, candidate := range observationURLs(cfg, obs) {
		if skipTailscale(candidate) || !HostReachable(candidate) {
			continue
		}
		return Normalize(candidate, cfg)
	}
	if strings.TrimSpace(detectedHost) != "" && !skipTailscale(detectedHost) && HostReachable(detectedHost) {
		return Normalize(detectedHost, cfg)
	}
	if PublishedAPIPort() > 0 {
		return "", ErrPendingHost
	}
	return "", errors.New("could not detect a host-reachable address; set FSE_ADVERTISE_URL")
}

// ErrPendingHost means FSE_PUBLISHED_API_PORT is set and a LAN, Tailscale, or
// GUI host is not known yet. The URL is stored when one of those appears.
var ErrPendingHost = errors.New("host-reachable address is not known yet; the published API port will be used when one is detected")

// StartupMessage is the stderr line for advertise detection. A published port
// with no host yet is pending, so startup does not claim the URL is unconfigured.
func StartupMessage(url string, err error) string {
	if err != nil {
		if errors.Is(err, ErrPendingHost) {
			if port := PublishedAPIPort(); port > 0 {
				return fmt.Sprintf("reachable API URL pending; published port %d", port)
			}
			return "reachable API URL pending"
		}
		return fmt.Sprintf("reachable API URL not configured: %v", err)
	}
	if strings.TrimSpace(url) != "" {
		return fmt.Sprintf("reachable API URL %s", url)
	}
	return ""
}

func explicitCandidates(envOverride string) []string {
	out := []string{envOverride}
	return append(out, ListFromEnv(os.Getenv(EnvVarList))...)
}

func configuredCandidates(cfg config.Config, envOverride string) []string {
	out := explicitCandidates(envOverride)
	out = append(out, cfg.API.AdvertiseURL)
	out = append(out, PublishedAPIURLs(cfg)...)
	return out
}

// savedAdvertiseOK keeps a stored URL that is a name, loopback, Tailscale, or
// an address on a local interface. A private address that is only the gateway
// or a container address that is not on this host is replaced.
func savedAdvertiseOK(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || skipTailscale(candidate) || !HostReachable(candidate) {
		return false
	}
	host := hostname(candidate)
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() {
		return true
	}
	if publicNeedsDialback(host) {
		return PublicDialbackOK(host, 0)
	}
	if isTailscaleIP(ip) {
		return true
	}
	if gw := defaultGateway(); gw != nil && ip.Equal(gw) {
		return false
	}
	return hostOnInterface(ip)
}

// Normalize turns a host or URL into scheme://host:port using the API listen port.
func Normalize(raw string, cfg config.Config) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("advertise URL is empty")
	}
	if !strings.Contains(raw, "://") {
		raw = schemeFor(cfg) + "://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return "", fmt.Errorf("advertise URL %q is not a valid http(s) URL", raw)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("advertise URL must be http or https")
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		port = apiPort(cfg.API.Listen)
	}
	return parsed.Scheme + "://" + net.JoinHostPort(host, port), nil
}

// DetectHost returns the best host-reachable address for this machine.
// Docker bridge and container-internal addresses are never returned.
func DetectHost() string {
	return SelectDetected(observedIPs())
}

// SelectDetected prefers the address on the default-route interface, then a
// LAN address, then Tailscale, then a public address. The default gateway and
// container-internal addresses are dropped, so a Docker host does not advertise
// the gateway in front of its own interface.
func SelectDetected(ips []string) string {
	gw := defaultGateway()
	filtered := make([]string, 0, len(ips))
	for _, raw := range ips {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip != nil && gw != nil && ip.Equal(gw) {
			continue
		}
		filtered = append(filtered, raw)
	}
	if prefer := routeInterfaceChoice(filtered); prefer != "" {
		return prefer
	}
	return firstDetected(filtered)
}

func firstDetected(ips []string) string {
	var lan192, lan, vpn, public []string
	for _, raw := range ips {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil || !usableIP(ip) || routing.IsContainerBridgeIP(ip) {
			continue
		}
		if ip.To4() == nil {
			switch {
			case isTailscaleIP(ip):
				if !ExcludeTailscale() {
					vpn = append(vpn, ip.String())
				}
			case ip.IsPrivate():
				lan = append(lan, ip.String())
			default:
				public = append(public, ip.String())
			}
			continue
		}
		ip = ip.To4()
		switch {
		case isTailscaleIP(ip):
			if ExcludeTailscale() {
				continue
			}
			vpn = append(vpn, ip.String())
		case ip[0] == 192 && ip[1] == 168:
			lan192 = append(lan192, ip.String())
		case ip.IsPrivate():
			lan = append(lan, ip.String())
		default:
			public = append(public, ip.String())
		}
	}
	for _, group := range [][]string{lan192, lan, vpn, public} {
		if len(group) == 0 {
			continue
		}
		sort.Strings(group)
		return group[0]
	}
	return ""
}

// ListFromEnv splits a comma- or whitespace-separated advertise URL list.
func ListFromEnv(raw string) []string {
	raw = strings.ReplaceAll(raw, ",", " ")
	return strings.Fields(raw)
}

// PublishedAPIURLs returns host-reachable URLs from published port mappings
// for this API listener. Bridge host IPs are omitted.
func PublishedAPIURLs(cfg config.Config) []string {
	listenPort := listenPortNumber(cfg.API.Listen)
	out := []string{}
	for _, mapping := range cfg.Discovery.NetworkHints.PublishedPortMappings {
		if mapping.HostPort <= 0 || strings.TrimSpace(mapping.HostIP) == "" {
			continue
		}
		if mapping.ContainerPort > 0 && listenPort > 0 && mapping.ContainerPort != listenPort {
			continue
		}
		if !HostReachable(mapping.HostIP) {
			continue
		}
		out = append(out, net.JoinHostPort(strings.TrimSpace(mapping.HostIP), strconv.Itoa(mapping.HostPort)))
	}
	return out
}

// publishedPortCandidate is a detected LAN or Tailscale address on the host
// port mapped to the API. Startup can learn a Tailscale address from the
// local API when the container cannot see the tailscale interface.
func publishedPortCandidate(detectedHost string) (string, bool) {
	port := PublishedAPIPort()
	if port <= 0 {
		return "", false
	}
	host := strings.TrimSpace(detectedHost)
	if host == "" || !HostReachable(host) || skipTailscale(host) {
		if ExcludeTailscale() {
			return "", false
		}
		host = SelectDetected(tailscaleIPs(context.Background()))
	}
	if host == "" || !HostReachable(host) || skipTailscale(host) {
		return "", false
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), true
}

var tailscaleIPs = TailscaleHosts

// PublishedAPIPort reads FSE_PUBLISHED_API_PORT. Zero means unset or invalid.
func PublishedAPIPort() int {
	raw := strings.TrimSpace(os.Getenv(EnvPublishedAPIPort))
	if raw == "" {
		return 0
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

// HostReachable reports whether raw is a hostname or an IP peers can be told
// to dial. Docker bridge addresses are not reachable from other hosts.
func HostReachable(raw string) bool {
	host := hostname(raw)
	if host == "" {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return true
	}
	if routing.IsContainerBridgeIP(ip) {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	return usableIP(ip)
}

// ContainerInternalURL reports whether raw uses a Docker bridge address.
func ContainerInternalURL(raw string) bool {
	ip := net.ParseIP(hostname(raw))
	return ip != nil && routing.IsContainerBridgeIP(ip)
}

func hostname(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		return parsed.Hostname()
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return host
	}
	return strings.Trim(raw, "[]")
}

type hostAddr struct {
	Name string
	IP   net.IP
}

var (
	listHostAddrs      = defaultListHostAddrs
	listInterfaceAddrs = defaultInterfaceAddrs
	readFIB            = readFIBTrie
	dialLocalSource    = defaultDialLocalSource
)

func defaultListHostAddrs() []hostAddr {
	return listInterfaceAddrs(false)
}

func defaultInterfaceAddrs(includeLoopback bool) []hostAddr {
	ifaces, err := net.Interfaces()
	if err != nil {
		return procInterfaceAddrs(includeLoopback)
	}
	var out []hostAddr
	for _, iface := range ifaces {
		if !includeLoopback && iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		// Keep every other interface. Unraid's LAN address is on eth0 or br0
		// inside a macvlan or host network, and a name filter was dropping it.
		// A container interface can hold the LAN address before FlagUp is set.
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		if iface.Flags&net.FlagUp == 0 && len(addrs) == 0 {
			continue
		}
		for _, addr := range addrs {
			if ip := addrIP(addr); ip != nil {
				out = append(out, hostAddr{Name: iface.Name, IP: ip})
			}
		}
	}
	if len(out) == 0 {
		return procInterfaceAddrs(includeLoopback)
	}
	return out
}

// procInterfaceAddrs reads local addresses from the FIB trie when the
// process cannot list interfaces. Docker and Unraid containers still expose
// /proc/net/fib_trie, including the Local table that names the container IP.
func procInterfaceAddrs(includeLoopback bool) []hostAddr {
	var out []hostAddr
	for _, raw := range fibLocalIPs() {
		ip := net.ParseIP(raw)
		if ip == nil {
			continue
		}
		if !includeLoopback && ip.IsLoopback() {
			continue
		}
		out = append(out, hostAddr{Name: "fib", IP: ip})
	}
	return out
}

func defaultDialLocalSource(gw net.IP) net.IP {
	targets := []net.IP{}
	if gw != nil {
		targets = append(targets, gw)
	}
	targets = append(targets, net.ParseIP("192.0.2.1"))
	for _, target := range targets {
		if target == nil {
			continue
		}
		conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: target, Port: 80})
		if err != nil {
			continue
		}
		ua, ok := conn.LocalAddr().(*net.UDPAddr)
		conn.Close()
		if ok && ua != nil && ua.IP != nil {
			return ua.IP
		}
	}
	return nil
}

func observedIPs() []string {
	ips := []string{}
	if ip := dialLocalSource(defaultGateway()); ip != nil {
		ips = append(ips, ip.String())
	}
	for _, addr := range listHostAddrs() {
		if addr.IP == nil {
			continue
		}
		ips = append(ips, addr.IP.String())
	}
	ips = append(ips, fibLocalIPs()...)
	return ips
}

func readFIBTrie() ([]byte, error) {
	data, err := os.ReadFile("/proc/net/fib_trie")
	if err == nil && len(data) > 0 {
		return data, nil
	}
	return os.ReadFile("/proc/self/net/fib_trie")
}

func fibLocalIPs() []string {
	data, err := readFIB()
	if err != nil || len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	sawLocalTable := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "Local:" {
			sawLocalTable = true
			break
		}
	}
	inLocal := !sawLocalTable
	var out []string
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "Local:" {
			inLocal = true
			continue
		}
		if trimmed == "Main:" {
			inLocal = !sawLocalTable
			continue
		}
		if !inLocal {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "|--" {
			continue
		}
		ip := net.ParseIP(fields[1])
		if ip == nil {
			continue
		}
		local := false
		for _, next := range lines[i+1:] {
			if strings.TrimSpace(next) == "" {
				continue
			}
			local = strings.Contains(next, "host LOCAL")
			break
		}
		if local && usableIP(ip) && !routing.IsContainerBridgeIP(ip) {
			out = append(out, ip.String())
		}
	}
	return out
}

func addrIP(addr net.Addr) net.IP {
	switch value := addr.(type) {
	case *net.IPNet:
		return value.IP
	case *net.IPAddr:
		return value.IP
	default:
		return nil
	}
}

// IsTailscaleHost reports CGNAT 100.64.0.0/10 and the Tailscale IPv6 ULA.
func IsTailscaleHost(host string) bool {
	ip := net.ParseIP(hostname(host))
	return ip != nil && isTailscaleIP(ip)
}

func skipTailscale(raw string) bool {
	return ExcludeTailscale() && IsTailscaleHost(raw)
}

func isTailscaleIP(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 != nil {
		return ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
	}
	ip16 := ip.To16()
	if ip16 == nil {
		return false
	}
	return ip16[0] == 0xfd && ip16[1] == 0x7a && ip16[2] == 0x11 && ip16[3] == 0x5c && ip16[4] == 0xa1 && ip16[5] == 0xe0
}

func listenPortNumber(listen string) int {
	port, err := strconv.Atoi(apiPort(listen))
	if err != nil {
		return 0
	}
	return port
}

func schemeFor(cfg config.Config) string {
	if cfg.API.RequiresTLS() {
		return "https"
	}
	return "http"
}

func apiPort(listen string) string {
	listen = strings.TrimSpace(listen)
	if listen == "" {
		return "22420"
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		trimmed := strings.TrimPrefix(listen, ":")
		if trimmed != "" && trimmed != listen {
			return trimmed
		}
		return "22420"
	}
	if port == "" {
		return "22420"
	}
	return port
}

func usableIP(ip net.IP) bool {
	return ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsMulticast()
}
