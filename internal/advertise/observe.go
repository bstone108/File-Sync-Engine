package advertise

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"filesyncengine/internal/config"
	"filesyncengine/internal/routing"
	"filesyncengine/internal/structuredlog"
	"github.com/huin/goupnp/dcps/internetgateway2"
	natpmp "github.com/jackpal/go-nat-pmp"
)

// GUIHostHeader carries the browser Host that reached the local web GUI.
// The proxy sets it from the request that opened the console. Direct API
// clients cannot supply it.
const GUIHostHeader = "X-FSE-GUI-Host"

// Observations are reachable-address hints learned after startup.
// GUIHost is verified by a TCP dial. ObservedIPs were reported by peers.
// ExternalIP and ExternalPort come from a successful UPnP or NAT-PMP mapping.
type Observations struct {
	GUIHost      string
	ObservedIPs  []string
	ExternalIP   string
	ExternalPort int
	Probe        func(context.Context, string, int) error
}

var (
	observationMu sync.Mutex
	refreshMu     sync.Mutex
	guiHost       string
	learnedIPs    []string
	natIP         string
	natPort       int
	boundPath     string
	probeFn       func(context.Context, string, int) error
	changeFn      func(string)
	lastAttempt   time.Time
)

var mapExternalPort = discoverMappedPort

// BindConfigPath is the config file refreshed when a verified address appears.
func BindConfigPath(path string) {
	observationMu.Lock()
	boundPath = path
	observationMu.Unlock()
}

// SetOnChange receives a newly stored advertise URL.
func SetOnChange(fn func(string)) {
	observationMu.Lock()
	changeFn = fn
	observationMu.Unlock()
}

// SetReachabilityProbe replaces the GUI-host TCP check. Production uses a dial.
func SetReachabilityProbe(fn func(context.Context, string, int) error) {
	observationMu.Lock()
	probeFn = fn
	observationMu.Unlock()
	clearDialbackCache()
}

// CurrentObservations is the set Apply uses while choosing an advertise URL.
func CurrentObservations() Observations {
	observationMu.Lock()
	defer observationMu.Unlock()
	return Observations{
		GUIHost:      guiHost,
		ObservedIPs:  append([]string(nil), learnedIPs...),
		ExternalIP:   natIP,
		ExternalPort: natPort,
		Probe:        probeFn,
	}
}

// NoteGUIRequest records the console host only for requests that came through
// the local web GUI proxy. requestHost is the native request Host.
func NoteGUIRequest(requestHost, guiHostHeader string) {
	if !strings.EqualFold(strings.TrimSpace(requestHost), "fse-native") {
		return
	}
	NoteGUIHost(guiHostHeader)
}

// NoteGUIHost records the host the local GUI used. Loopback, bridge, and the
// in-process proxy name are ignored. A stored host-reachable URL is kept.
func NoteGUIHost(raw string) {
	host := hostname(raw)
	if !acceptableAutoHost(host) {
		return
	}
	observationMu.Lock()
	changed := guiHost != host
	guiHost = host
	observationMu.Unlock()
	scheduleRefresh(changed)
}

// NoteObservedIP records an address a remote peer observed for this node.
func NoteObservedIP(ip string) {
	ip = strings.TrimSpace(ip)
	if !acceptableAutoHost(ip) {
		return
	}
	observationMu.Lock()
	for _, existing := range learnedIPs {
		if existing == ip {
			observationMu.Unlock()
			scheduleRefresh(false)
			return
		}
	}
	learnedIPs = append(learnedIPs, ip)
	observationMu.Unlock()
	scheduleRefresh(true)
}

// NoteNAT records a mapping created by UPnP or NAT-PMP.
func NoteNAT(ip string, port int) {
	ip = strings.TrimSpace(ip)
	if port < 1 || port > 65535 || !acceptableAutoHost(ip) {
		return
	}
	observationMu.Lock()
	changed := natIP != ip || natPort != port
	natIP = ip
	natPort = port
	observationMu.Unlock()
	scheduleRefresh(changed)
}

func scheduleRefresh(force bool) {
	observationMu.Lock()
	path := boundPath
	if path == "" {
		observationMu.Unlock()
		return
	}
	if !force && time.Since(lastAttempt) < 2*time.Second {
		observationMu.Unlock()
		return
	}
	lastAttempt = time.Now()
	observationMu.Unlock()
	go func() { _ = RefreshNow(path) }()
}

// Notify tells the running daemon that the advertise URL changed. A user pin
// has to update status and libp2p announcements without waiting for hot reload.
func Notify(url string) {
	url = strings.TrimSpace(url)
	if url == "" {
		return
	}
	observationMu.Lock()
	fn := changeFn
	observationMu.Unlock()
	if fn != nil {
		fn(url)
	}
}

// RefreshNow stores a better advertise URL when the current one is empty or a
// Docker bridge address. An explicit override and a saved host-reachable URL win.
func RefreshNow(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	refreshMu.Lock()
	url, err := persistRefreshedURL(path)
	refreshMu.Unlock()
	if url == "" {
		return err
	}
	observationMu.Lock()
	fn := changeFn
	observationMu.Unlock()
	if fn != nil {
		fn(url)
	}
	return err
}

func persistRefreshedURL(path string) (string, error) {
	var written string
	var applyErr error
	err := config.UpdateFile(path, func(cfg *config.Config) error {
		before := cfg.API.AdvertiseURL
		applyErr = Apply(cfg, os.Getenv(EnvVar))
		if cfg.API.AdvertiseURL == before {
			return config.ErrUnchanged
		}
		written = cfg.API.AdvertiseURL
		return nil
	})
	if errors.Is(err, config.ErrUnchanged) {
		return "", applyErr
	}
	if err != nil {
		return "", err
	}
	return written, applyErr
}

type portMapping struct {
	service  string
	internal int
	external int
}

// portMappingTargets is the API port and the libp2p port. The names match
// FSE_LIBP2P_PORT and FSE_PUBLISHED_LIBP2P_PORT. This package does not import
// discovery.
func portMappingTargets(cfg config.Config) []portMapping {
	internal := listenPortNumber(cfg.API.Listen)
	if internal == 0 {
		internal = 22420
	}
	external := PublishedAPIPort()
	if external == 0 {
		external = internal
	}
	targets := []portMapping{{service: "api", internal: internal, external: external}}
	libp2pInternal := envPort("FSE_LIBP2P_PORT", 22421)
	libp2pExternal := envPort("FSE_PUBLISHED_LIBP2P_PORT", libp2pInternal)
	if libp2pInternal != internal || libp2pExternal != external {
		targets = append(targets, portMapping{service: "libp2p", internal: libp2pInternal, external: libp2pExternal})
	}
	return targets
}

func envPort(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return fallback
	}
	return port
}

// StartAutoDetect asks the local gateway to map the API port and the libp2p
// port. Each NAT-PMP and UPnP attempt is logged. STUN runs separately, on the
// libp2p QUIC socket, including when a gateway mapping succeeds. A mapped
// STUN port is not stored as the API port.
func StartAutoDetect(ctx context.Context, cfg config.Config) {
	targets := portMappingTargets(cfg)
	go func() {
		if ctx == nil {
			ctx = context.Background()
		}
		detectCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		for _, target := range targets {
			ip, port, err := mapExternalPort(detectCtx, target.internal, target.external)
			fields := map[string]any{
				"service":  target.service,
				"internal": target.internal,
				"external": target.external,
			}
			if err == nil && ip != "" && port != 0 {
				fields["ip"] = ip
				fields["mapped"] = port
				structuredlog.Event("info", "nat.mapping.ok", "gateway mapped a local port", fields)
				if target.service == "api" {
					NoteNAT(ip, port)
				}
				if mappingHook != nil {
					mappingHook(ip, port)
				}
				continue
			}
			if err != nil {
				fields["error"] = err.Error()
			}
			structuredlog.Event("warn", "nat.mapping.failed", "gateway did not map a local port", fields)
		}
	}()
}

var mappingHook func(string, int)

// SetExternalMappingHook receives a successful UPnP or NAT-PMP mapping.
func SetExternalMappingHook(fn func(ip string, port int)) {
	mappingHook = fn
}

func observationURLs(cfg config.Config, obs Observations) []string {
	port := reachPort(cfg)
	probe := activeProbe(obs)
	out := []string{}
	consider := func(host string, hostPort int) {
		if !acceptableAutoHost(host) {
			return
		}
		if hostPort < 1 || hostPort > 65535 {
			hostPort = port
		}
		if publicNeedsDialback(host) {
			ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			err := probe(ctx, host, hostPort)
			cancel()
			if err != nil {
				return
			}
		} else if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() && !hostOnInterface(ip) {
			// Another peer's LAN address is not this node's advertise URL.
			return
		}
		out = append(out, net.JoinHostPort(host, strconv.Itoa(hostPort)))
	}
	consider(hostname(obs.GUIHost), port)
	for _, ip := range obs.ObservedIPs {
		consider(ip, port)
	}
	if obs.ExternalPort > 0 && obs.ExternalPort <= 65535 {
		consider(obs.ExternalIP, obs.ExternalPort)
	}
	return out
}

func activeProbe(obs Observations) func(context.Context, string, int) error {
	if obs.Probe != nil {
		return obs.Probe
	}
	observationMu.Lock()
	fn := probeFn
	observationMu.Unlock()
	if fn != nil {
		return fn
	}
	return dialProbe
}

// NeedsPublicDialback reports whether host is a global address. LAN and
// Tailscale addresses are not dialed back by this check.
func NeedsPublicDialback(host string) bool {
	return publicNeedsDialback(host)
}

// ForeignPrivateHost reports a private address that is not on this machine.
// Loopback and DNS names are not foreign.
func ForeignPrivateHost(host string) bool {
	ip := net.ParseIP(hostname(host))
	if ip == nil || ip.IsLoopback() || !ip.IsPrivate() {
		return false
	}
	return !hostOnInterface(ip)
}

// MayAnnounceLibp2p reports whether host may be published on the libp2p port.
// A public address is announced only after a TCP dial-back to that port
// succeeds. A private address is announced when it is on a local interface
// and is not the default gateway.
func MayAnnounceLibp2p(host string, port int) bool {
	host = hostname(host)
	if host == "" || !HostReachable(host) {
		return false
	}
	if publicNeedsDialback(host) {
		if port < 1 || port > 65535 {
			port = 22421
		}
		return PublicDialbackOK(host, port)
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() {
		return true
	}
	if gw := defaultGateway(); gw != nil && ip.Equal(gw) {
		return false
	}
	if isTailscaleIP(ip) {
		return true
	}
	if ip.IsPrivate() {
		return hostOnInterface(ip)
	}
	return false
}

// publicNeedsDialback is true for a global address that is not a LAN or
// Tailscale address. Those addresses are advertised only after a TCP dial-back
// to the API port succeeds. AutoNAT reachability of the libp2p port is not
// the same as a forwarded API port.
func publicNeedsDialback(host string) bool {
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || isTailscaleIP(ip) || routing.IsContainerBridgeIP(ip) {
		return false
	}
	return ip.IsGlobalUnicast()
}

// dialbackTTL is how long a dial-back result is reused before a refresh.
// Announce and the GUI config poll call this for every public candidate.
// Dialing again on each call stacked multi-second stalls onto the browser
// connection pool and the identity-package request never got a socket.
const dialbackTTL = 30 * time.Second

type dialbackEntry struct {
	ok    bool
	until time.Time
}

type dialbackFlight struct {
	done chan struct{}
	ok   bool
}

var (
	dialbackMu       sync.Mutex
	dialbackGen      uint64
	dialbackCache    = map[string]dialbackEntry{}
	dialbackInflight = map[string]*dialbackFlight{}
)

// DialbackProvesRemoteReachability reports whether a TCP dial to host can show
// that another network reached this process. A hostname that only resolves to
// an address on a local interface just proves the process is listening.
func DialbackProvesRemoteReachability(host string) bool {
	host = hostname(host)
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback() && !hostOnInterface(ip)
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return true
	}
	for _, ip := range ips {
		if ip.IsLoopback() || hostOnInterface(ip) {
			continue
		}
		return true
	}
	return false
}

// PublicDialbackOK reports whether a learned public host may be announced.
// LAN, Tailscale, and empty hosts are left to the caller's other checks.
// The first lookup dials. Later lookups reuse that result, and an expired
// result is returned immediately while one refresh runs in the background.
func PublicDialbackOK(host string, port int) bool {
	host = hostname(host)
	if host == "" || !publicNeedsDialback(host) {
		return host != ""
	}
	if port < 1 || port > 65535 {
		port = 22420
	}
	key := net.JoinHostPort(host, strconv.Itoa(port))
	now := time.Now()
	dialbackMu.Lock()
	if entry, ok := dialbackCache[key]; ok && now.Before(entry.until) {
		dialbackMu.Unlock()
		return entry.ok
	}
	if entry, ok := dialbackCache[key]; ok {
		if _, busy := dialbackInflight[key]; !busy {
			flight := &dialbackFlight{done: make(chan struct{})}
			dialbackInflight[key] = flight
			gen := dialbackGen
			dialbackMu.Unlock()
			go finishDialback(key, host, port, flight, gen)
		} else {
			dialbackMu.Unlock()
		}
		return entry.ok
	}
	if flight, ok := dialbackInflight[key]; ok {
		dialbackMu.Unlock()
		<-flight.done
		return flight.ok
	}
	flight := &dialbackFlight{done: make(chan struct{})}
	dialbackInflight[key] = flight
	gen := dialbackGen
	dialbackMu.Unlock()
	return finishDialback(key, host, port, flight, gen)
}

func finishDialback(key, host string, port int, flight *dialbackFlight, gen uint64) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	ok := activeProbe(Observations{})(ctx, host, port) == nil
	cancel()
	flight.ok = ok
	dialbackMu.Lock()
	if dialbackGen == gen {
		dialbackCache[key] = dialbackEntry{ok: ok, until: time.Now().Add(dialbackTTL)}
		if dialbackInflight[key] == flight {
			delete(dialbackInflight, key)
		}
	}
	dialbackMu.Unlock()
	close(flight.done)
	return ok
}

// ForcePublicDialback dials host even when an earlier check is cached.
// Router startup dials before the libp2p socket is listening, and that
// closed result must not decide reachability after the port is open.
func ForcePublicDialback(host string, port int) bool {
	host = hostname(host)
	if host == "" || !publicNeedsDialback(host) {
		return host != ""
	}
	if port < 1 || port > 65535 {
		port = 22420
	}
	key := net.JoinHostPort(host, strconv.Itoa(port))
	dialbackMu.Lock()
	delete(dialbackCache, key)
	gen := dialbackGen
	dialbackMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	ok := activeProbe(Observations{})(ctx, host, port) == nil
	cancel()
	dialbackMu.Lock()
	if dialbackGen == gen {
		dialbackCache[key] = dialbackEntry{ok: ok, until: time.Now().Add(dialbackTTL)}
	}
	dialbackMu.Unlock()
	return ok
}

func clearDialbackCache() {
	dialbackMu.Lock()
	dialbackGen++
	dialbackCache = map[string]dialbackEntry{}
	dialbackInflight = map[string]*dialbackFlight{}
	dialbackMu.Unlock()
}

func reachPort(cfg config.Config) int {
	if port := PublishedAPIPort(); port > 0 {
		return port
	}
	if port := listenPortNumber(cfg.API.Listen); port > 0 {
		return port
	}
	return 22420
}

func acceptableAutoHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || strings.EqualFold(host, "fse-native") {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return HostReachable(host)
	}
	if ip.IsLoopback() || !usableIP(ip) || routing.IsContainerBridgeIP(ip) {
		return false
	}
	return true
}

func dialProbe(ctx context.Context, host string, port int) error {
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return conn.Close()
}

func validMappingPorts(internalPort, externalPort int) error {
	if internalPort < 1 || internalPort > 65535 || externalPort < 1 || externalPort > 65535 {
		return fmt.Errorf("NAT port mapping %d->%d is outside 1-65535", internalPort, externalPort)
	}
	return nil
}

func discoverMappedPort(ctx context.Context, internalPort, externalPort int) (string, int, error) {
	if ip, port, err := natPMPMap(ctx, internalPort, externalPort); err == nil {
		return ip, port, nil
	}
	return upnpMap(ctx, internalPort, externalPort)
}

func logMappingAttempt(protocol string, internalPort, externalPort int, ip string, port int, err error) {
	fields := map[string]any{"internal": internalPort, "external": externalPort}
	if err != nil {
		fields["error"] = err.Error()
		structuredlog.Event("warn", "nat."+protocol+".failed", protocol+" port mapping failed", fields)
		return
	}
	fields["ip"] = ip
	fields["mapped"] = port
	structuredlog.Event("info", "nat."+protocol+".ok", protocol+" port mapping succeeded", fields)
}

func natPMPMap(ctx context.Context, internalPort, externalPort int) (string, int, error) {
	ip, port, err := natPMPMapOnce(ctx, internalPort, externalPort)
	logMappingAttempt("pmp", internalPort, externalPort, ip, port, err)
	return ip, port, err
}

func natPMPMapOnce(ctx context.Context, internalPort, externalPort int) (string, int, error) {
	if err := validMappingPorts(internalPort, externalPort); err != nil {
		return "", 0, err
	}
	gateway := defaultGateway()
	if gateway == nil {
		return "", 0, errNoGateway
	}
	timeout := 2 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
	}
	client := natpmp.NewClientWithTimeout(gateway, timeout)
	type mapped struct {
		ip   string
		port int
		err  error
	}
	ch := make(chan mapped, 1)
	go func() {
		ext, err := client.GetExternalAddress()
		if err != nil {
			ch <- mapped{err: err}
			return
		}
		result, err := client.AddPortMapping("tcp", internalPort, externalPort, 3600)
		if err != nil {
			ch <- mapped{err: err}
			return
		}
		port := externalPort
		if result != nil && result.MappedExternalPort > 0 {
			port = int(result.MappedExternalPort)
		}
		ip := net.IPv4(ext.ExternalIPAddress[0], ext.ExternalIPAddress[1], ext.ExternalIPAddress[2], ext.ExternalIPAddress[3]).String()
		ch <- mapped{ip: ip, port: port}
	}()
	select {
	case <-ctx.Done():
		return "", 0, ctx.Err()
	case result := <-ch:
		return result.ip, result.port, result.err
	}
}

func upnpMap(ctx context.Context, internalPort, externalPort int) (string, int, error) {
	ip, port, err := upnpMapOnce(ctx, internalPort, externalPort)
	logMappingAttempt("upnp", internalPort, externalPort, ip, port, err)
	return ip, port, err
}

func upnpMapOnce(ctx context.Context, internalPort, externalPort int) (string, int, error) {
	if err := validMappingPorts(internalPort, externalPort); err != nil {
		return "", 0, err
	}
	clients, _, err := internetgateway2.NewWANIPConnection1ClientsCtx(ctx)
	if err != nil && len(clients) == 0 {
		return "", 0, err
	}
	var last error = errNoGateway
	for _, client := range clients {
		if client == nil {
			continue
		}
		internal := ""
		if client.Location != nil {
			if dst := net.ParseIP(client.Location.Hostname()); dst != nil {
				internal = localIPToward(dst)
			}
		}
		if internal == "" {
			continue
		}
		// Reject values outside the protocol field before narrowing to uint16.
		if externalPort < 1 || externalPort > 65535 || internalPort < 1 || internalPort > 65535 {
			return "", 0, fmt.Errorf("NAT port mapping %d->%d is outside 1-65535", internalPort, externalPort)
		}
		mappedExternal := uint16(externalPort)
		mappedInternal := uint16(internalPort)
		if err := client.AddPortMappingCtx(ctx, "", mappedExternal, "TCP", mappedInternal, internal, true, "File Sync Engine", 3600); err != nil {
			last = err
			continue
		}
		ip, err := client.GetExternalIPAddressCtx(ctx)
		if err != nil {
			last = err
			continue
		}
		if net.ParseIP(strings.TrimSpace(ip)) == nil {
			continue
		}
		return strings.TrimSpace(ip), externalPort, nil
	}
	return "", 0, last
}

func localIPToward(dst net.IP) string {
	conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: dst, Port: 9})
	if err != nil {
		return ""
	}
	defer conn.Close()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || addr.IP == nil {
		return ""
	}
	return addr.IP.String()
}

// IsDefaultGateway reports the IPv4 default route's next hop.
func IsDefaultGateway(ip net.IP) bool {
	gw := defaultGateway()
	return ip != nil && gw != nil && ip.Equal(gw)
}

func defaultGateway() net.IP {
	data, err := readRouteTable()
	if err != nil {
		return nil
	}
	return gatewayFromRouteTable(string(data))
}

var readRouteTable = func() ([]byte, error) {
	return os.ReadFile("/proc/net/route")
}

func gatewayFromRouteTable(table string) net.IP {
	_, gw := defaultRouteFromTable(table)
	return gw
}

func defaultRouteIface() string {
	data, err := readRouteTable()
	if err != nil {
		return ""
	}
	iface, _ := defaultRouteFromTable(string(data))
	return iface
}

func defaultRouteFromTable(table string) (string, net.IP) {
	for _, line := range strings.Split(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "00000000" {
			continue
		}
		ip := parseLittleEndianIPv4(fields[2])
		if ip == nil || ip.IsUnspecified() {
			continue
		}
		return fields[0], ip
	}
	return "", nil
}

func hostOnInterface(ip net.IP) bool {
	if ip == nil {
		return false
	}
	// Include the loopback interface. macOS puts fe80::1 on lo0, and a
	// dial-back to that address is not proof that a remote peer reached us.
	for _, addr := range listInterfaceAddrs(true) {
		if addr.IP == nil || routing.ContainerInterface(addr.Name) {
			continue
		}
		if addr.IP.Equal(ip) {
			return true
		}
	}
	for _, raw := range fibLocalIPs() {
		if other := net.ParseIP(raw); other != nil && other.Equal(ip) {
			return true
		}
	}
	return false
}

func routeInterfaceChoice(ips []string) string {
	ifaceName := defaultRouteIface()
	if ifaceName == "" || len(ips) == 0 {
		return ""
	}
	onIface := map[string]struct{}{}
	for _, addr := range listHostAddrs() {
		if addr.Name == ifaceName && addr.IP != nil {
			onIface[addr.IP.String()] = struct{}{}
			if v4 := addr.IP.To4(); v4 != nil {
				onIface[v4.String()] = struct{}{}
			}
		}
	}
	if len(onIface) == 0 {
		iface, err := net.InterfaceByName(ifaceName)
		if err != nil {
			return ""
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return ""
		}
		for _, addr := range addrs {
			if ip := addrIP(addr); ip != nil {
				onIface[ip.String()] = struct{}{}
				if v4 := ip.To4(); v4 != nil {
					onIface[v4.String()] = struct{}{}
				}
			}
		}
	}
	var matches []string
	for _, raw := range ips {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil {
			continue
		}
		if _, ok := onIface[ip.String()]; ok {
			matches = append(matches, ip.String())
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			if _, ok := onIface[v4.String()]; ok {
				matches = append(matches, v4.String())
			}
		}
	}
	return firstDetected(matches)
}

func parseLittleEndianIPv4(hexword string) net.IP {
	if len(hexword) != 8 {
		return nil
	}
	var raw [4]byte
	for i := 0; i < 4; i++ {
		value, err := strconv.ParseUint(hexword[i*2:i*2+2], 16, 8)
		if err != nil {
			return nil
		}
		raw[3-i] = byte(value)
	}
	return net.IPv4(raw[0], raw[1], raw[2], raw[3])
}

var errNoGateway = errString("default gateway not found")

type errString string

func (e errString) Error() string { return string(e) }

func resetObservations() {
	observationMu.Lock()
	guiHost = ""
	learnedIPs = nil
	natIP = ""
	natPort = 0
	boundPath = ""
	probeFn = nil
	changeFn = nil
	lastAttempt = time.Time{}
	observationMu.Unlock()
	clearDialbackCache()
}
