package discovery

import (
	"bytes"
	"errors"
	"fmt"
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
		relayLookupNext = time.Time{}
		discoverLogMu.Unlock()
	})
	discoverLogMu.Lock()
	discoverLogAt = map[string]time.Time{}
	relayLookupNext = time.Time{}
	relayDiscoverLogGap = time.Hour
	discoverLogMu.Unlock()
	for i := 0; i < 100; i++ {
		logDiscoveredRelay(fmt.Sprintf("relay-%d", i))
	}
	logRelayLookupFailed(errors.New("lookup failed"))
	if strings.Count(buf.String(), "libp2p.relay.discover") != 1 {
		t.Fatalf("discover lines = %q", buf.String())
	}
}
