package foldershare

import (
	"bytes"
	"context"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"filesyncengine/internal/config"
)

func TestLocalIndexAdvancesWhenNoPeerIsReachable(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{
		NodeName: "kiki",
		Folders: []config.FolderConfig{{
			ID: "shared", Path: root, Enabled: true, Mode: config.ModeSendReceive,
		}},
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	Reconcile(cfg, configPath, nil)
	if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("local-only"), 0o644); err != nil {
		t.Fatal(err)
	}
	RequestFullScan("shared")
	Reconcile(cfg, configPath, nil)
	entries, err := LoadJournal(configPath, "shared")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if entry.Path == "new.txt" && !entry.Deleted && string(entry.SHA256) != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("local file was not indexed without a peer: %+v", entries)
	}
}

func TestLocalIndexAdvancesWhilePeerDialIsStuck(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() { _, _ = conn.Read(make([]byte, 1)) }()
		}
	}()
	root := t.TempDir()
	cfg := localConfig(root, "https://"+listener.Addr().String(), "pin")
	cfg.Peers[0].APIKey = "secret"
	configPath := filepath.Join(t.TempDir(), "config.json")
	dialPath := filepath.Join(t.TempDir(), "dial.json")
	go func() {
		_, _, _, _ = fetchRemoteJournal(context.Background(), dialPath, cfg.Peers[0], "shared")
	}()
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(root, "arrived.txt"), []byte("while-dialing"), 0o644); err != nil {
		t.Fatal(err)
	}
	RequestFullScan("shared")
	done := make(chan struct{})
	go func() {
		_ = reconcileFolder(cfg, configPath, cfg.Folders[0])
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("local scan waited for the stuck peer dial")
	}
	entries, err := LoadJournal(configPath, "shared")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Path == "arrived.txt" && !entry.Deleted && entry.SHA256 != "" {
			return
		}
	}
	t.Fatalf("file added while the peer was unreachable was not indexed: %+v", entries)
}

func TestPeerPassesStayOnTheClockWhenADialIsSlow(t *testing.T) {
	previousFn := passFn
	previousOffline := passOffline
	previousDeadline := passDeadline
	previousAsync := peerSyncAsync
	var mu sync.Mutex
	var starts []time.Time
	passFn = func(ctx context.Context, _ config.Config, _ string, _ config.FolderConfig) (bool, map[string]bool) {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		<-ctx.Done()
		return false, nil
	}
	passOffline = 200 * time.Millisecond
	passDeadline = 40 * time.Millisecond
	peerSyncAsync = true
	scheduleOnce = sync.Once{}
	scheduleOn.Store(false)
	t.Cleanup(func() {
		passFn = previousFn
		passOffline = previousOffline
		passDeadline = previousDeadline
		peerSyncAsync = previousAsync
		scheduleOn.Store(false)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	folder := t.TempDir()
	StartSchedulers(ctx, t.TempDir(), func() config.Config {
		return config.Config{Folders: []config.FolderConfig{{
			ID: "shared", Path: folder, Enabled: true, Mode: config.ModeSendReceive,
			SharedWith: []string{"neko"},
		}}, Peers: []config.PeerConfig{{ID: "neko", APIKey: "secret"}}}
	})
	time.Sleep(520 * time.Millisecond)
	cancel()
	mu.Lock()
	defer mu.Unlock()
	if len(starts) < 3 {
		t.Fatalf("passes = %d, want at least 3: %v", len(starts), starts)
	}
	if starts[1].Sub(starts[0]) > 350*time.Millisecond || starts[2].Sub(starts[1]) > 350*time.Millisecond {
		t.Fatalf("pass starts slipped: %v", starts)
	}
}

func TestEveryFolderIsVisitedWhenTheFirstUsesItsBudget(t *testing.T) {
	previousFn := passFn
	previousOffline := passOffline
	previousLive := passLive
	previousDeadline := passDeadline
	previousAsync := peerSyncAsync
	var mu sync.Mutex
	seen := map[string]int{}
	passFn = func(ctx context.Context, _ config.Config, _ string, folder config.FolderConfig) (bool, map[string]bool) {
		mu.Lock()
		seen[folder.ID]++
		mu.Unlock()
		<-ctx.Done()
		return true, map[string]bool{"neko": true}
	}
	passOffline = time.Second
	passLive = 50 * time.Millisecond
	passDeadline = 30 * time.Millisecond
	peerSyncAsync = true
	scheduleOnce = sync.Once{}
	scheduleOn.Store(false)
	t.Cleanup(func() {
		passFn = previousFn
		passOffline = previousOffline
		passLive = previousLive
		passDeadline = previousDeadline
		peerSyncAsync = previousAsync
		scheduleOn.Store(false)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	StartSchedulers(ctx, t.TempDir(), func() config.Config {
		return config.Config{Folders: []config.FolderConfig{
			{ID: "fse-test", Path: root, Enabled: true, Mode: config.ModeSendReceive},
			{ID: "live-1208b", Path: root, Enabled: true, Mode: config.ModeSendReceive},
		}, Peers: []config.PeerConfig{{ID: "neko", APIKey: "secret"}}}
	})
	time.Sleep(250 * time.Millisecond)
	cancel()
	mu.Lock()
	defer mu.Unlock()
	if seen["fse-test"] == 0 || seen["live-1208b"] == 0 {
		t.Fatalf("folder visits = %v", seen)
	}
}

func TestJournalReadsKeepTheLiveFloor(t *testing.T) {
	journalReadAt = sync.Map{}
	if !journalDue("live", "neko") {
		t.Fatal("the first journal read was held")
	}
	if journalDue("live", "neko") {
		t.Fatal("the same folder was read again inside the live interval")
	}
	if !journalDue("other", "neko") {
		t.Fatal("a different folder was held by the first folder's interval")
	}
}

func TestNewFolderIsScannedBeforeAnIndexedTree(t *testing.T) {
	journalMu.Lock()
	previous := forceScan
	forceScan = map[string]struct{}{"live": {}}
	journalMu.Unlock()
	t.Cleanup(func() {
		journalMu.Lock()
		forceScan = previous
		journalMu.Unlock()
	})
	ordered := scanOrder([]config.FolderConfig{{ID: "fse-test", Path: "/data/fse-test", Enabled: true}, {ID: "live", Path: "/data/live", Enabled: true}})
	if ordered[0].ID != "live" {
		t.Fatalf("scan order = %s, want the new folder first", ordered[0].ID)
	}
	forced := forcedFolders(ordered)
	if len(forced) != 1 || forced[0].ID != "live" {
		t.Fatalf("forced = %+v", forced)
	}
}

func TestDeletedPathDropsAStalledPartial(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "mid.bin")
	if err := os.WriteFile(target+".fse-sync-tmp", []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target+".fse-sync-state", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	clearAbandoned(target)
	releaseStalePartials(config.FolderConfig{ID: "live", Path: dir}, []Entry{{Path: "mid.bin", Deleted: true, Revision: 2}})
	if _, err := os.Stat(target + ".fse-sync-tmp"); !os.IsNotExist(err) {
		t.Fatal("stalled partial was left behind")
	}
	if _, err := os.Stat(target + ".fse-sync-state"); !os.IsNotExist(err) {
		t.Fatal("stalled block state was left behind")
	}
	if !downloadAbandoned(target) {
		t.Fatal("the in-flight download was not abandoned")
	}
}

func TestFileFailureBackoffLetsTheJournalContinue(t *testing.T) {
	previous := peerSyncAsync
	peerSyncAsync = true
	t.Cleanup(func() { peerSyncAsync = previous })
	clearFileFailure("live", "mid.bin")
	if !fileReady("live", "mid.bin") {
		t.Fatal("a new file was backed off")
	}
	noteFileFailure("live", "mid.bin")
	if fileReady("live", "mid.bin") {
		t.Fatal("a failed file was retried immediately")
	}
	if !fileReady("live", "small.bin") {
		t.Fatal("a failed file held the rest of the folder")
	}
	clearFileFailure("live", "mid.bin")
}

func TestScanIgnoresSyncTempFilesAndMissingPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "n-del.bin.fse-sync-state"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "n-del.bin.fse-sync-tmp"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	seen, err := scanFolder("live", root)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := seen["keep.txt"]; !ok {
		t.Fatalf("scanned = %+v", seen)
	}
	if _, ok := seen["n-del.bin.fse-sync-state"]; ok {
		t.Fatal("temp state file was indexed")
	}
	if err := os.Remove(filepath.Join(root, "n-del.bin.fse-sync-state")); err != nil {
		t.Fatal(err)
	}
	if _, err := scanFolder("live", root); err != nil {
		t.Fatalf("missing temp file failed the scan: %v", err)
	}
}

func TestDeferredLogDoesNotRepeatForTheSameFolder(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	deferLogAt.Delete("live-1208b\x00neko")
	logDeferred("live-1208b", "neko")
	logDeferred("live-1208b", "neko")
	if strings.Count(buf.String(), "folder.sync.deferred") != 1 {
		t.Fatalf("deferred lines = %q", buf.String())
	}
}
