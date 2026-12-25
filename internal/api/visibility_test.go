package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filesyncengine/internal/config"
	"filesyncengine/internal/foldershare"
	"filesyncengine/internal/link"
	"filesyncengine/internal/nat"
	"filesyncengine/internal/transferprogress"
)

func TestStoppedPeerShowsOffline(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Peers:    []config.PeerConfig{{ID: "neko", APIKey: "remote"}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	link.MarkOffline("neko", true)
	t.Cleanup(func() { link.MarkOffline("neko", false) })
	server := NewServer(State{
		NodeName:   "kiki",
		ConfigPath: configPath,
		PeersState: []PeerState{{ID: "neko", Status: "configured"}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/peers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var peers []PeerState
	if err := json.Unmarshal(w.Body.Bytes(), &peers); err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || peers[0].Status != "offline" {
		t.Fatalf("peers = %+v", peers)
	}
}

func TestPeerMetadataUsesTheJournalHash(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Folders:  []config.FolderConfig{{ID: "docs", Path: "/data", Enabled: true}},
		Peers:    []config.PeerConfig{{ID: "neko", APIKey: "remote"}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "docs.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"entries\":[{\"path\":\"a.txt\",\"sha256\":\"abc\",\"size\":4,\"blocks\":[{\"index\":0,\"offset\":0,\"size\":4,\"hash\":\"abc\"}]}]}\n")
	if err := os.WriteFile(journal, body, 0o644); err != nil {
		t.Fatal(err)
	}
	hash := foldershare.JournalHash(configPath, "docs")
	if hash == "" || hash == emptyStateHash {
		t.Fatalf("journal hash = %s", hash)
	}
	server := NewServer(State{
		NodeName:   "kiki",
		ConfigPath: configPath,
		PeersState: []PeerState{{
			ID: "neko", Status: "connected",
			Metadata: PeerMetadataState{Folders: []PeerFolderMetadataStatus{{
				FolderID: "docs", LocalStateHash: emptyStateHash, PeerStateHash: hash,
			}}},
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/peers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var peers []PeerState
	if err := json.Unmarshal(w.Body.Bytes(), &peers); err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || len(peers[0].Metadata.Folders) != 1 {
		t.Fatalf("peers = %+v", peers)
	}
	folder := peers[0].Metadata.Folders[0]
	if folder.LocalStateHash != hash || !folder.InSync || folder.PeerStateHash != hash {
		t.Fatalf("metadata = %+v", folder)
	}
}

func TestPeerMetadataListsEverySharedFolder(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Folders: []config.FolderConfig{
			{ID: "fse-test", Path: "/data/big", Enabled: true},
			{ID: "live-1208b", Path: "/data/b", Enabled: true},
		},
		Peers: []config.PeerConfig{{ID: "neko", APIKey: "remote"}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "live-1208b.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"entries\":[{\"path\":\"a.txt\",\"sha256\":\"abc\",\"size\":4,\"blocks\":[{\"index\":0}]} ]}\n")
	if err := os.WriteFile(journal, body, 0o644); err != nil {
		t.Fatal(err)
	}
	hash := foldershare.JournalHash(configPath, "live-1208b")
	server := NewServer(State{
		NodeName:   "kiki",
		ConfigPath: configPath,
		PeersState: []PeerState{{
			ID: "neko", Status: "connected",
			Metadata: PeerMetadataState{Folders: []PeerFolderMetadataStatus{{
				FolderID: "fse-test", LocalStateHash: "old", PeerStateHash: "old", InSync: true,
			}}},
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/peers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var peers []PeerState
	if err := json.Unmarshal(w.Body.Bytes(), &peers); err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 {
		t.Fatalf("peers = %+v", peers)
	}
	var found bool
	for _, folder := range peers[0].Metadata.Folders {
		if folder.FolderID != "live-1208b" {
			continue
		}
		found = true
		if folder.InSync || folder.LocalStateHash != hash {
			t.Fatalf("folder = %+v", folder)
		}
	}
	if !found {
		t.Fatalf("folders = %+v", peers[0].Metadata.Folders)
	}
}

func TestRuntimeFolderMetadataConvergesWhenHashesMatch(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Folders:  []config.FolderConfig{{ID: "live-1211a", Path: "/data/live", Enabled: true}},
		Peers:    []config.PeerConfig{{ID: "neko", APIKey: "remote"}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "live-1211a.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"cursor\":4,\"entries\":[{\"path\":\"a.txt\",\"sha256\":\"abc\",\"size\":4,\"cursor\":4,\"blocks\":[{\"index\":0,\"offset\":0,\"size\":4,\"hash\":\"abc\"}]}]}\n")
	if err := os.WriteFile(journal, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal+".cursors", []byte("{\"neko\":4}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hash := foldershare.JournalHash(configPath, "live-1211a")
	server := NewServer(State{
		NodeName:   "kiki",
		ConfigPath: configPath,
		PeersState: []PeerState{{
			ID: "neko", Status: "connected",
			Metadata: PeerMetadataState{Folders: []PeerFolderMetadataStatus{{
				FolderID: "live-1211a", PeerCursor: 4, PeerStateHash: hash, LocalStateHash: hash,
			}}},
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/peers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var peers []PeerState
	if err := json.Unmarshal(w.Body.Bytes(), &peers); err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || len(peers[0].Metadata.Folders) != 1 {
		t.Fatalf("peers = %+v", peers)
	}
	folder := peers[0].Metadata.Folders[0]
	if folder.PeerCursor != 4 || folder.PeerStateHash != hash || folder.LocalStateHash != hash || !folder.InSync {
		t.Fatalf("runtime folder metadata = %+v", folder)
	}
}

func TestFolderStatusIsNotUpToDateWhenPeerCountsDiffer(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	folderPath := filepath.Join(dir, "share")
	if err := os.MkdirAll(folderPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folderPath, "a.txt"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Folders:  []config.FolderConfig{{ID: "docs", Path: folderPath, Enabled: true, SharedWith: []string{"neko"}}},
		Peers:    []config.PeerConfig{{ID: "neko", APIKey: "remote"}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "docs.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"entries\":[{\"path\":\"a.txt\",\"sha256\":\"abc\",\"size\":4,\"blocks\":[{\"index\":0,\"offset\":0,\"size\":4,\"hash\":\"abc\"}]}]}\n")
	if err := os.WriteFile(journal, body, 0o644); err != nil {
		t.Fatal(err)
	}
	hash := foldershare.JournalHash(configPath, "docs")
	server := NewServer(State{
		ConfigPath: configPath,
		FoldersState: []FolderState{{
			ID: "docs", ProgressLabel: "Up to date", SyncPercent: 100,
			Index: FolderIndexState{TotalFiles: 1, VerifiedFiles: 1, KnownBlocks: 1},
			Sync:  FolderSyncState{LocalStateHash: hash},
		}},
		PeersState: []PeerState{{
			ID: "neko", Status: "connected",
			Metadata: PeerMetadataState{Folders: []PeerFolderMetadataStatus{{
				FolderID: "docs", LocalStateHash: hash, PeerStateHash: "ffff", InSync: false,
			}}},
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/folders", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var folders []FolderState
	if err := json.Unmarshal(w.Body.Bytes(), &folders); err != nil {
		t.Fatal(err)
	}
	if len(folders) != 1 || folders[0].ProgressLabel == "Up to date" {
		t.Fatalf("folder status = %+v", folders)
	}
}

func TestPeersRouteOmitsSelfStaleAndRemoved(t *testing.T) {
	nat.DefaultPaths.Reset()
	t.Cleanup(nat.DefaultPaths.Reset)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Listen: "127.0.0.1:22420", Key: "secret"},
		Peers: []config.PeerConfig{{
			ID: "neko", APIKey: "remote",
		}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	nat.DefaultPaths.Observe("neko", "https://138.199.21.250:22420", nat.PathDirect)
	nat.DefaultPaths.Forget("neko")
	server := NewServer(State{
		NodeName:          "kiki",
		IdentityPublicKey: "kiki-public",
		ConfigPath:        configPath,
		PeersState: []PeerState{
			{ID: "kiki", Status: "configured", ConnectionPath: "direct"},
			{ID: "kiki-public", Status: "configured"},
			{ID: "stale-restart", Status: "configured", ConnectionPath: "direct"},
			{ID: "removed", Status: "configured"},
			{ID: "neighbor", Status: "discovered", Endpoint: "discovered:https://65.109.35.170:4001"},
			{ID: "neko", Status: "configured", ConnectionPath: "direct"},
		},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/peers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var peers []PeerState
	if err := json.Unmarshal(w.Body.Bytes(), &peers); err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || peers[0].ID != "neko" || peers[0].ConnectionPath != "" {
		t.Fatalf("peers = %+v body=%s", peers, w.Body.String())
	}
}

func TestConfiguredPeerKeepsDHTPathWhenDiscoveryTaggedTheEndpoint(t *testing.T) {
	nat.DefaultPaths.Reset()
	t.Cleanup(nat.DefaultPaths.Reset)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	const dhtID = "12D3KooWPjceQrSwdWXPyLLeABRXmuqt69Rg3sBYbU1Nft9HyQ6X"
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Listen: "127.0.0.1:22420", Key: "secret"},
		Peers: []config.PeerConfig{{
			ID:        "neko",
			DHTPeerID: dhtID,
			Endpoints: []config.EndpointConfig{{Kind: "manual", Address: "https://neko.local:22420", Authenticated: true}},
		}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	nat.DefaultPaths.Observe(dhtID, "https://neko.local:22420", nat.PathDirect)
	server := NewServer(State{
		NodeName:   "kiki",
		ConfigPath: configPath,
		PeersState: []PeerState{{
			ID: "neko", Status: "discovered", Endpoint: "discovered:https://neko.local:22420",
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/peers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var peers []PeerState
	if err := json.Unmarshal(w.Body.Bytes(), &peers); err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || peers[0].ID != "neko" || peers[0].Status != "configured" {
		t.Fatalf("peers = %+v", peers)
	}
	if peers[0].ConnectionPath != "" || strings.HasPrefix(peers[0].Endpoint, "discovered") {
		t.Fatalf("configured peer stayed hidden: %+v", peers[0])
	}
}

func TestFolderTotalFilesComesFromTheJournal(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Listen: "127.0.0.1:22420", Key: "secret"},
		Folders:  []config.FolderConfig{{ID: "docs", Path: filepath.Join(dir, "docs"), Enabled: true, Mode: config.ModeSendReceive}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "docs.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"cursor\":2,\"entries\":[{\"path\":\"a.txt\",\"size\":1,\"revision\":1},{\"path\":\"b.txt\",\"deleted\":true,\"revision\":2}]}\n")
	if err := os.WriteFile(journal, body, 0o644); err != nil {
		t.Fatal(err)
	}
	server := NewServer(State{
		ConfigPath:   configPath,
		FoldersState: []FolderState{{ID: "docs", Index: FolderIndexState{TotalFiles: 0}}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/folders", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var folders []FolderState
	if err := json.Unmarshal(w.Body.Bytes(), &folders); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if len(folders) != 1 || folders[0].Index.TotalFiles != 1 {
		t.Fatalf("folders = %+v", folders)
	}
}

func TestFolderJournalReplacesEmptyScan(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Listen: "127.0.0.1:22420", Key: "secret"},
		Folders:  []config.FolderConfig{{ID: "docs", Path: filepath.Join(dir, "docs"), Enabled: true, Mode: config.ModeSendReceive}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "docs.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"entries\":[{\"path\":\"a.txt\",\"sha256\":\"abc\",\"size\":4,\"blocks\":[{\"index\":0,\"offset\":0,\"size\":4,\"hash\":\"abc\"}]}]}\n")
	if err := os.WriteFile(journal, body, 0o644); err != nil {
		t.Fatal(err)
	}
	server := NewServer(State{
		ConfigPath: configPath,
		FoldersState: []FolderState{{
			ID:            "docs",
			ProgressLabel: "Not scanned",
			Sync:          FolderSyncState{LocalStateHash: emptyStateHash},
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/folders", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var folders []FolderState
	if err := json.Unmarshal(w.Body.Bytes(), &folders); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if len(folders) != 1 {
		t.Fatalf("folders = %+v", folders)
	}
	folder := folders[0]
	if folder.Index.VerifiedFiles != 1 || folder.Index.KnownBlocks != 1 || folder.LocalBytes != 4 {
		t.Fatalf("index = %+v bytes=%d", folder.Index, folder.LocalBytes)
	}
	if folder.Sync.LocalStateHash == "" || folder.Sync.LocalStateHash == emptyStateHash {
		t.Fatalf("state hash = %s", folder.Sync.LocalStateHash)
	}
	if folder.ProgressLabel != "Up to date" {
		t.Fatalf("progress = %q", folder.ProgressLabel)
	}
}

func TestLimitedRelayPathIsVisibleToTheGUI(t *testing.T) {
	nat.DefaultPaths.Reset()
	t.Cleanup(nat.DefaultPaths.Reset)
	nat.DefaultPaths.Observe("circuit-only", "/ip4/198.51.100.8/tcp/4001/p2p/relay/p2p-circuit", nat.PathDirect)
	nat.DefaultPaths.ObserveLimited("neko", "/ip4/198.51.100.8/tcp/4001/p2p/relay/p2p-circuit")
	configured := peersVisibleToGUI(State{PeersState: []PeerState{{
		ID: "circuit-only", Status: "configured", Endpoint: "/ip4/198.51.100.8/tcp/4001/p2p/relay/p2p-circuit",
	}}})
	if len(configured) != 1 || configured[0].ConnectionPath != "" {
		t.Fatalf("circuit endpoint reported as a live path: %+v", configured)
	}
	peers := peersVisibleToGUI(State{PeersState: []PeerState{{ID: "neko", Status: "configured"}}})
	if len(peers) != 1 || peers[0].ConnectionPath != "limited-relay" {
		t.Fatalf("peers = %+v", peers)
	}
	if len(peers[0].NetworkDiagnostics) != 1 || peers[0].NetworkDiagnostics[0].Code != "limited-relay" || peers[0].NetworkDiagnostics[0].Guidance == "" {
		t.Fatalf("diagnostics = %+v", peers[0].NetworkDiagnostics)
	}
}

func TestTransfersReportLiveBytesWithoutInventingARoute(t *testing.T) {
	transferprogress.Reset()
	t.Cleanup(transferprogress.Reset)
	transferprogress.Note("neko", 1000, 5000)
	time.Sleep(20 * time.Millisecond)
	transferprogress.Note("neko", 1000, 4000)
	server := NewServer(State{NodeName: "kiki"}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/transfers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var response TransferReadModel
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.ByteProgressAvailable || !response.LiveRatesAvailable {
		t.Fatalf("live progress flags = %+v", response)
	}
	if len(response.Active) != 1 || response.Active[0].PeerID != "neko" {
		t.Fatalf("active = %+v", response.Active)
	}
	item := response.Active[0]
	if item.ReceivedBytes != 2000 || item.RemainingBytes != 4000 || item.BytesPerSecond <= 0 || item.RoutePath != "" {
		t.Fatalf("item = %+v", item)
	}
}

func TestTransferCountsDoNotClaimDirectWhenNothingMoved(t *testing.T) {
	server := NewServer(State{NodeName: "kiki"}, "secret")
	server.Publish(Event{Type: "peer.sync.finished", FolderID: "docs", PeerID: "neko", Message: "writes=2 deletes=0 moves=0 blocksFetched=3 blocksReused=4 routePath=relay"})
	req := httptest.NewRequest(http.MethodGet, "/v1/transfers", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var response TransferReadModel
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.History) != 1 {
		t.Fatalf("history = %+v", response.History)
	}
	item := response.History[0]
	if item.Writes != 2 || item.BlocksFetched != 3 || item.BlocksReused != 4 || item.RoutePath != "relay" {
		t.Fatalf("item = %+v", item)
	}
}

func TestFoldersBecomeIdleWhenJournalHashesMatchPeers(t *testing.T) {
	transferprogress.Reset()
	t.Cleanup(transferprogress.Reset)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	fseTest := filepath.Join(dir, "fse-test")
	live := filepath.Join(dir, "live-1225a")
	for _, folderPath := range []string{fseTest, live} {
		if err := os.MkdirAll(folderPath, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folderPath, "a.txt"), []byte("abc"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Folders: []config.FolderConfig{
			{ID: "fse-test", Path: fseTest, Enabled: true, SharedWith: []string{"neko"}},
			{ID: "live-1225a", Path: live, Enabled: true, SharedWith: []string{"neko"}},
		},
		Peers: []config.PeerConfig{{
			ID: "neko", APIKey: "remote",
			Endpoints: []config.EndpointConfig{{Kind: "manual", Address: "https://neko.local:22420", Authenticated: true}},
		}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journalDir := filepath.Join(dir, "sync-journals")
	if err := os.MkdirAll(journalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"cursor\":4,\"entries\":[{\"path\":\"a.txt\",\"sha256\":\"abc\",\"size\":4,\"cursor\":4,\"blocks\":[{\"index\":0,\"offset\":0,\"size\":4,\"hash\":\"abc\"}]}]}\n")
	for _, id := range []string{"fse-test", "live-1225a"} {
		if err := os.WriteFile(filepath.Join(journalDir, id+".json"), body, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(journalDir, id+".json.cursors"), []byte("{\"neko\":4}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fseHash := foldershare.JournalHash(configPath, "fse-test")
	liveHash := foldershare.JournalHash(configPath, "live-1225a")
	server := NewServer(State{
		NodeName:   "kiki",
		ConfigPath: configPath,
		FoldersState: []FolderState{
			{ID: "fse-test", Status: "syncing", ProgressLabel: "Syncing", SyncPercent: 0, Sync: FolderSyncState{LocalStateHash: emptyStateHash}},
			{ID: "live-1225a", Status: "syncing", ProgressLabel: "Syncing", SyncPercent: 0, Sync: FolderSyncState{LocalStateHash: emptyStateHash}},
		},
		PeersState: []PeerState{{
			ID: "neko", Status: "connected",
			Metadata: PeerMetadataState{Folders: []PeerFolderMetadataStatus{
				{FolderID: "fse-test", PeerCursor: 4, PeerStateHash: fseHash, LocalStateHash: emptyStateHash, InSync: false},
				{FolderID: "live-1225a", PeerCursor: 4, PeerStateHash: liveHash, LocalStateHash: emptyStateHash, InSync: false},
			}},
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/folders", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var folders []FolderState
	if err := json.Unmarshal(w.Body.Bytes(), &folders); err != nil {
		t.Fatal(err)
	}
	if len(folders) != 2 {
		t.Fatalf("folders = %+v", folders)
	}
	for _, folder := range folders {
		if folder.Status != "idle" || folder.ProgressLabel != "Up to date" || folder.SyncPercent != 100 {
			t.Fatalf("folder %s stayed syncing after peers matched: %+v", folder.ID, folder)
		}
	}
}

func TestFolderStatusStaysSyncingWhenLocalFilesAreMissing(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	folderPath := filepath.Join(dir, "share")
	if err := os.MkdirAll(folderPath, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Folders:  []config.FolderConfig{{ID: "docs", Path: folderPath, Enabled: true, SharedWith: []string{"neko"}}},
		Peers: []config.PeerConfig{{
			ID: "neko", APIKey: "remote",
			Endpoints: []config.EndpointConfig{{Kind: "manual", Address: "https://neko.local:22420", Authenticated: true}},
		}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "docs.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("{\"entries\":[]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	server := NewServer(State{
		ConfigPath: configPath,
		FoldersState: []FolderState{{
			ID: "docs", Status: "syncing", ProgressLabel: "Syncing", SyncPercent: 0,
			Index: FolderIndexState{Scanned: true},
			Sync:  FolderSyncState{LocalStateHash: emptyStateHash},
		}},
		PeersState: []PeerState{{
			ID: "neko", Status: "connected",
			Metadata: PeerMetadataState{Folders: []PeerFolderMetadataStatus{{
				FolderID: "docs", PeerStateHash: "ffff", LocalStateHash: emptyStateHash, InSync: false,
			}}},
		}},
	}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/folders", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	var folders []FolderState
	if err := json.Unmarshal(w.Body.Bytes(), &folders); err != nil {
		t.Fatal(err)
	}
	if len(folders) != 1 || folders[0].ProgressLabel == "Up to date" || folders[0].Status == "idle" {
		t.Fatalf("missing files reported up to date: %+v", folders)
	}
}

func TestEmptyPeerStateHashDoesNotFlipIdleFolderToSyncing(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	folderPath := filepath.Join(dir, "share")
	if err := os.MkdirAll(folderPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folderPath, "a.txt"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		NodeName: "kiki",
		API:      config.APIConfig{Key: "secret"},
		Folders:  []config.FolderConfig{{ID: "live-1225v2", Path: folderPath, Enabled: true, SharedWith: []string{"neko"}}},
		Peers:    []config.PeerConfig{{ID: "neko", APIKey: "remote"}},
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "live-1225v2.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("{\"cursor\":5295,\"entries\":[{\"path\":\"a.txt\",\"sha256\":\"abc\",\"size\":4,\"cursor\":5295,\"blocks\":[{\"index\":0,\"offset\":0,\"size\":4,\"hash\":\"abc\"}]}]}\n")
	if err := os.WriteFile(journal, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal+".cursors", []byte("{\"neko\":5295}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hash := foldershare.JournalHash(configPath, "live-1225v2")
	server := NewServer(State{
		NodeName:   "kiki",
		ConfigPath: configPath,
		FoldersState: []FolderState{{
			ID: "live-1225v2", Status: "idle", ProgressLabel: "Up to date", SyncPercent: 100,
			Index: FolderIndexState{Scanned: true, TotalFiles: 1, VerifiedFiles: 1},
			Sync:  FolderSyncState{LocalCursor: 5295, LocalStateHash: hash},
		}},
		PeersState: []PeerState{{
			ID: "neko", Status: "connected",
			Metadata: PeerMetadataState{Folders: []PeerFolderMetadataStatus{{
				FolderID: "live-1225v2", PeerCursor: 5295, PeerStateHash: emptyStateHash, LocalCursor: 5295, LocalStateHash: hash,
			}}},
		}},
	}, "secret")

	peerReq := httptest.NewRequest(http.MethodGet, "/v1/peers", nil)
	peerReq.Header.Set("X-FSE-API-Key", "secret")
	peerW := httptest.NewRecorder()
	server.Router().ServeHTTP(peerW, peerReq)
	var peers []PeerState
	if err := json.Unmarshal(peerW.Body.Bytes(), &peers); err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || len(peers[0].Metadata.Folders) != 1 {
		t.Fatalf("peers = %+v", peers)
	}
	folder := peers[0].Metadata.Folders[0]
	if folder.PeerStateHash != hash || !folder.InSync {
		t.Fatalf("empty peer hash flipped idle metadata: %+v", folder)
	}

	folderReq := httptest.NewRequest(http.MethodGet, "/v1/folders", nil)
	folderReq.Header.Set("X-FSE-API-Key", "secret")
	folderW := httptest.NewRecorder()
	server.Router().ServeHTTP(folderW, folderReq)
	var folders []FolderState
	if err := json.Unmarshal(folderW.Body.Bytes(), &folders); err != nil {
		t.Fatal(err)
	}
	if len(folders) != 1 || folders[0].ProgressLabel != "Up to date" || folders[0].SyncPercent != 100 {
		t.Fatalf("idle folder flickered to syncing: %+v", folders)
	}
}

func TestPinnedAdvertiseURLReplacesTheLiveStatusImmediately(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	cfg := config.Config{NodeName: "kiki", API: config.APIConfig{Listen: "127.0.0.1:22420", Key: "secret", AdvertiseURL: "https://kiki.example:22420", AdvertisePinned: true}}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	server := NewServer(State{ConfigPath: configPath, AdvertiseURL: "https://192.168.1.101:22420"}, "secret")
	req := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
	req.Header.Set("X-FSE-API-Key", "secret")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), "192.168.1.101") || !strings.Contains(w.Body.String(), "https://kiki.example:22420") {
		t.Fatalf("status = %s", w.Body.String())
	}
}
