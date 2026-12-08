package discovery

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
)

func TestRelayDiscoverLogsAreRateLimited(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() {
		log.SetOutput(previous)
		discoverLogMu.Lock()
		discoverLogAt = map[string]time.Time{}
		relayDiscoverLogGap = 30 * time.Second
		discoverLogMu.Unlock()
	})
	discoverLogMu.Lock()
	discoverLogAt = map[string]time.Time{}
	relayDiscoverLogGap = time.Hour
	discoverLogMu.Unlock()
	logDiscoveredRelay("relay-a")
	logDiscoveredRelay("relay-b")
	if strings.Count(buf.String(), "libp2p.relay.discover") != 1 {
		t.Fatalf("discover lines = %q", buf.String())
	}
}
