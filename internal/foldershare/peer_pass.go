package foldershare

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filesyncengine/internal/access"
	"filesyncengine/internal/config"
	"filesyncengine/internal/discovery"
	"filesyncengine/internal/link"
	"filesyncengine/internal/nat"
	"filesyncengine/internal/structuredlog"
)

// discovery intervals are the production defaults. Tests replace passOffline.

// peerSyncAsync is false under go test so Reconcile stays synchronous for the
// existing transfer tests. Production starts the dial on another goroutine so
// a stuck peer cannot block the local scan.
var peerSyncAsync = !testing.Testing()

func startPeerSync(cfg config.Config, configPath string, folder config.FolderConfig) {
	if schedulerOn() || folder.Mode == config.ModeSendOnly || len(peersFor(cfg, configPath, folder)) == 0 {
		return
	}
	if !peerSyncAsync {
		ctx, cancel := context.WithTimeout(context.Background(), passDeadline)
		defer cancel()
		runPeerSync(ctx, cfg, configPath, folder)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), passDeadline)
		defer cancel()
		passFn(ctx, cfg, configPath, folder)
	}()
}

var (
	scheduleOnce      sync.Once
	scheduleOn        atomic.Bool
	passDeadline      = 22 * time.Second
	folderPassBudget  = 2 * time.Second
	journalReadBudget = 8 * time.Second
	folderTurn        atomic.Uint64
	// passOffline and passLive are the production defaults. Tests shorten them.
	passOffline = discovery.OfflineProbeInterval
	passLive    = discovery.LiveProbeInterval
	passFn      = runPeerSync
	peerWake    = make(chan struct{}, 1)
	peerDue     atomic.Bool
)

func init() {
	nat.SetNewAddrHook(WakePeerPassNow)
	nat.SetSessionHooks(func(peerID string) {
		link.ForgetStreamSession(peerID)
		link.ReleasePeer(peerID)
		link.MarkOffline(peerID, true)
		WakePeerPassNow()
	}, func(peerID, remote string, localInitiated bool) {
		link.NoteLiveSession(peerID, remote, localInitiated)
		link.MarkOffline(peerID, false)
	})
}

func schedulerOn() bool { return scheduleOn.Load() }

// SchedulersRunning reports that the daemon scan and peer loops are active.
// The main loop must not hash folders again while they are.
func SchedulersRunning() bool { return schedulerOn() }

// WakePeerPass records that a pass should run on the normal probe interval.
// It does not interrupt a wait, so journal polls cannot run faster than
// 5s live or 60s offline.
func WakePeerPass() {
	peerDue.Store(true)
}

// WakePeerPassNow runs the next peer pass without waiting out the probe
// interval. A disconnect and the first dial address use it. Journal reads
// still keep the 5s floor inside the pass.
func WakePeerPassNow() {
	peerDue.Store(true)
	select {
	case peerWake <- struct{}{}:
	default:
	}
}

var (
	identityExchange   func(config.PeerConfig)
	identityExchangeAt time.Time
	metadataCatchup    func()
	metadataCatchupAt  time.Time
)

// SetIdentityExchange pushes this engine's folder list to identity peers so a
// folder added here shows up as available on the others before any file sync.
func SetIdentityExchange(fn func(config.PeerConfig)) {
	identityExchange = fn
}

func SyncIdentityNow() {
	identityExchangeAt = time.Time{}
	WakePeerPassNow()
}

func exchangeIdentity(cfg config.Config, configPath string) {
	if identityExchange == nil || time.Since(identityExchangeAt) < 15*time.Second {
		return
	}
	identityExchangeAt = time.Now()
	groups := access.EnabledGroupIDs(cfg)
	fn := identityExchange
	for _, peer := range cfg.Peers {
		peer = withIdentityFromReplica(configPath, groups, peer)
		if access.RoleFor(groups, peer.IdentityGroupID) != access.RoleIdentity {
			continue
		}
		peer := peer
		go fn(peer)
	}
}

// SetMetadataCatchup runs index exchange over the libp2p session. The peer
// loop calls it so a blocked discovery poll cannot keep metadata.folders empty.
func SetMetadataCatchup(fn func()) {
	metadataCatchup = fn
}

func runMetadataCatchup() {
	if metadataCatchup == nil || time.Since(metadataCatchupAt) < 15*time.Second {
		return
	}
	metadataCatchupAt = time.Now()
	fn := metadataCatchup
	go fn()
}

var notePeerFolderFn func(peerID, folderID string, cursor int64, files int, hash string)

// SetPeerFolderRecorder stores a remote journal summary so /v1/peers metadata
// shows the folder once the libp2p session has exchanged an index.
func SetPeerFolderRecorder(fn func(peerID, folderID string, cursor int64, files int, hash string)) {
	notePeerFolderFn = fn
}

func notePeerFolder(peerID, folderID string, cursor int64, files int, hash string) {
	if notePeerFolderFn == nil || peerID == "" || folderID == "" {
		return
	}
	notePeerFolderFn(peerID, folderID, cursor, files, hash)
}

// StartSchedulers scans on its own clock and dials on a clock that does not
// slip when a dial is slow. The first dial pass starts immediately.
func StartSchedulers(ctx context.Context, configPath string, load func() config.Config) {
	if ctx == nil {
		ctx = context.Background()
	}
	if load == nil {
		load = func() config.Config { return config.Config{} }
	}
	nat.SetSessionHooks(func(peerID string) {
		link.ForgetStreamSession(peerID)
		link.ReleasePeer(peerID)
		link.MarkOffline(peerID, true)
		WakePeerPassNow()
	}, func(peerID, remote string, localInitiated bool) {
		link.NoteLiveSession(peerID, remote, localInitiated)
		link.MarkOffline(peerID, false)
	})
	scheduleOnce.Do(func() {
		scheduleOn.Store(true)
		go scanLoop(ctx, configPath, load)
		go peerLoop(ctx, configPath, load)
	})
}

func scanLoop(ctx context.Context, configPath string, load func() config.Config) {
	ticker := time.NewTicker(localScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-WakeChannel():
		case <-ticker.C:
		}
		cfg := load()
		// A folder added at runtime is hashed before an already indexed tree.
		// One large folder must not sit in front of a new one for the whole pass.
		folders := scanOrder(cfg.Folders)
		forced := forcedFolders(folders)
		if len(forced) == 0 {
			forced = folders
		}
		for _, folder := range forced {
			if !folder.Enabled || folder.Path == "" {
				continue
			}
			if err := reconcileFolder(cfg, configPath, folder); err != nil {
				structuredlog.Event("warn", "folder.scan.failed", "local folder was not indexed", map[string]any{
					"folder": folder.ID, "path": folder.Path, "error": err.Error(),
				})
			}
		}
	}
}

func peerLoop(ctx context.Context, configPath string, load func() config.Config) {
	interval := passOffline
	var next time.Time
	for {
		if wait := time.Until(next); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-peerWake:
				timer.Stop()
			}
		}
		if ctx.Err() != nil {
			return
		}
		peerDue.Store(false)
		cfg := load()
		exchangeIdentity(cfg, configPath)
		_ = PersistIdentityPeers(configPath)
		runMetadataCatchup()
		passStart := time.Now()
		folders := schedulableFolders(cfg.Folders)
		if n := len(folders); n > 1 {
			turn := int(folderTurn.Add(1)-1) % n
			folders = append(append([]config.FolderConfig{}, folders[turn:]...), folders[:turn]...)
		}
		// Journal reads are short and happen for every folder before anyone
		// waits on a download. A file transfer runs beside the next poll.
		live := false
		connected := map[string]bool{}
		seen := map[string]struct{}{}
		for _, folder := range folders {
			if ctx.Err() != nil {
				break
			}
			budget := journalReadBudget
			if passDeadline < budget {
				budget = passDeadline
			}
			passCtx, cancel := context.WithTimeout(ctx, budget)
			folderLive, touched := passFn(passCtx, cfg, configPath, folder)
			cancel()
			if folderLive {
				live = true
			}
			for id, ok := range touched {
				seen[id] = struct{}{}
				if ok {
					connected[id] = true
				}
			}
		}
		for id := range seen {
			link.FinishPeerPass(id, connected[id])
		}
		// A wake queued during this pass must not start another one immediately.
		select {
		case <-peerWake:
		default:
		}
		if !live {
			for _, peer := range cfg.Peers {
				if peerSessionLive(peer) {
					live = true
					break
				}
			}
		}
		if live {
			interval = passLive
			next = passStart.Add(interval)
			if !next.After(time.Now()) {
				next = time.Now().Add(interval)
			}
		} else {
			interval = passOffline
			next = time.Now().Add(interval)
		}
	}
}

func peerSessionLive(peer config.PeerConfig) bool {
	if _, ok := nat.DefaultPaths.Active(peer.ID); ok {
		return true
	}
	if peer.DHTPeerID != "" {
		if _, ok := nat.DefaultPaths.Active(peer.DHTPeerID); ok {
			return true
		}
	}
	if link.HasSession(peer.ID) || (peer.DHTPeerID != "" && link.HasSession(peer.DHTPeerID)) {
		return true
	}
	// A one-way session can be up under the libp2p id before the dial cache
	// has a client. The pull side still polls that connection every 5s.
	if peer.DHTPeerID != "" && discovery.StreamConnected(peer.DHTPeerID) {
		return true
	}
	return discovery.StreamConnected(peer.ID)
}

var deferLogAt sync.Map

func logDeferred(folderID, peerID string) {
	key := folderID + "\x00" + peerID
	now := time.Now()
	// One line per folder and one line for the process. A startup storm
	// used to emit this once per folder per pass.
	if recentDeferred(key, now) || recentDeferred("*", now) {
		return
	}
	deferLogAt.Store(key, now)
	deferLogAt.Store("*", now)
	structuredlog.Event("info", "folder.sync.deferred", "peer dial is waiting for the next interval", map[string]any{
		"folder": folderID, "peer": peerID,
	})
}

func recentDeferred(key string, now time.Time) bool {
	previous, ok := deferLogAt.Load(key)
	return ok && now.Sub(previous.(time.Time)) < 30*time.Second
}

func forcedFolders(folders []config.FolderConfig) []config.FolderConfig {
	journalMu.Lock()
	defer journalMu.Unlock()
	out := make([]config.FolderConfig, 0, len(folders))
	for _, folder := range folders {
		if _, ok := forceScan[folder.ID]; ok {
			out = append(out, folder)
		}
	}
	return out
}

func scanOrder(folders []config.FolderConfig) []config.FolderConfig {
	journalMu.Lock()
	defer journalMu.Unlock()
	forced := make([]config.FolderConfig, 0, len(folders))
	rest := make([]config.FolderConfig, 0, len(folders))
	for _, folder := range folders {
		if _, ok := forceScan[folder.ID]; ok {
			forced = append(forced, folder)
			continue
		}
		rest = append(rest, folder)
	}
	return append(forced, rest...)
}

func schedulableFolders(folders []config.FolderConfig) []config.FolderConfig {
	out := make([]config.FolderConfig, 0, len(folders))
	for _, folder := range folders {
		if !folder.Enabled || folder.Path == "" || folder.Mode == config.ModeSendOnly {
			continue
		}
		out = append(out, folder)
	}
	return out
}

func runPeerSync(ctx context.Context, cfg config.Config, configPath string, folder config.FolderConfig) (bool, map[string]bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	live := false
	touched := map[string]bool{}
	if folderDiscarded(configPath, folder.ID) {
		return false, touched
	}
	for _, peer := range peersFor(cfg, configPath, folder) {
		if ctx.Err() != nil {
			return live, touched
		}
		// The peer loop can be woken by new addresses. The journal itself
		// still waits out the live cadence, including while a download runs.
		if peerSyncAsync && !journalDue(folder.ID, peer.ID) {
			if peerSessionLive(peer) {
				live = true
				touched[peer.ID] = true
			}
			continue
		}
		remote, remoteCursor, remoteStateHash, err := fetchRemoteJournal(ctx, configPath, peer, folder.ID)
		if err != nil {
			if errors.Is(err, link.ErrDialDeferred) {
				logDeferred(folder.ID, peer.ID)
				if peerSessionLive(peer) {
					live = true
				}
				continue
			}
			if errors.Is(err, link.ErrNoLibp2pAddress) {
				link.ReleasePeer(peer.ID)
				structuredlog.Event("info", "folder.sync.no_address", "peer has no libp2p address yet", map[string]any{
					"folder": folder.ID, "peer": peer.ID,
				})
				continue
			}
			structuredlog.Event("error", "folder.sync.journal_failed", "remote journal was not read", map[string]any{
				"folder": folder.ID,
				"peer":   peer.ID,
				"error":  err.Error(),
			})
			touched[peer.ID] = false
			continue
		}
		structuredlog.Event("info", "folder.sync.journal", "remote journal was read over the peer session", map[string]any{
			"folder":  folder.ID,
			"peer":    peer.ID,
			"entries": len(remote),
			"cursor":  remoteCursor,
		})
		notePeerFolder(peer.ID, folder.ID, remoteCursor, len(remote), remoteStateHash)
		mu := journalLock(configPath, folder.ID)
		mu.Lock()
		entries, loadErr := LoadJournal(configPath, folder.ID)
		mu.Unlock()
		if loadErr != nil {
			touched[peer.ID] = true
			continue
		}
		byPath := indexEntries(entries)
		releaseStalePartials(folder, remote)
		if peerSyncAsync {
			if !beginFolderApply(folder.ID) {
				touched[peer.ID] = true
				if peerSessionLive(peer) {
					live = true
				}
				continue
			}
			peerCopy := peer
			remoteCopy := append([]Entry(nil), remote...)
			go finishFolderApply(peerCopy, folder, configPath, remoteCopy, remoteCursor, remoteStateHash)
			touched[peer.ID] = true
			if peerSessionLive(peer) {
				live = true
			}
			continue
		}
		if err := applyRemote(ctx, peer, folder, byPath, remote); err != nil {
			structuredlog.Event("error", "folder.sync.apply_failed", "some remote files were not applied", map[string]any{
				"folder": folder.ID,
				"peer":   peer.ID,
				"error":  err.Error(),
			})
			touched[peer.ID] = true
			continue
		}
		applied := map[string]Entry{}
		for _, entry := range remote {
			if current, ok := byPath[entry.Path]; ok {
				applied[entry.Path] = current
			}
		}
		mu.Lock()
		if err := mergeApplied(configPath, folder.ID, applied); err != nil {
			structuredlog.Event("error", "folder.sync.failed", "folder sync failed", map[string]any{
				"folder": folder.ID,
				"error":  err.Error(),
			})
		}
		if remoteCursor > 0 && entriesOnDisk(folder.Path, remote) && !(len(remote) == 0 && peerCursor(configPath, folder.ID, peer.ID) == 0) {
			rememberPeerCursor(configPath, folder.ID, peer.ID, remoteCursor)
		} else if remoteCursor > 0 && len(remote) > 0 {
			structuredlog.Event("warn", "folder.sync.incomplete", "remote journal was not stored because a file is missing on disk", map[string]any{
				"folder": folder.ID, "peer": peer.ID, "cursor": remoteCursor,
			})
		}
		mu.Unlock()
		touched[peer.ID] = true
		if peerSessionLive(peer) {
			live = true
		}
	}
	return live, touched
}

const applyTimeout = 2 * time.Minute

var (
	journalReadAt sync.Map
	folderApply   sync.Map
)

func journalDue(folderID, peerID string) bool {
	key := folderID + "\x00" + peerID
	now := time.Now()
	if previous, ok := journalReadAt.Load(key); ok && now.Sub(previous.(time.Time)) < passLive {
		return false
	}
	journalReadAt.Store(key, now)
	return true
}

func beginFolderApply(folderID string) bool {
	_, loaded := folderApply.LoadOrStore(folderID, true)
	return !loaded
}

func endFolderApply(folderID string) {
	folderApply.Delete(folderID)
}

func finishFolderApply(peer config.PeerConfig, folder config.FolderConfig, configPath string, remote []Entry, remoteCursor int64, remoteStateHash string) {
	defer endFolderApply(folder.ID)
	ctx, cancel := context.WithTimeout(context.Background(), applyTimeout)
	defer cancel()
	_ = remoteStateHash
	mu := journalLock(configPath, folder.ID)
	mu.Lock()
	entries, err := LoadJournal(configPath, folder.ID)
	mu.Unlock()
	if err != nil {
		return
	}
	byPath := indexEntries(entries)
	if err := applyRemote(ctx, peer, folder, byPath, remote); err != nil {
		structuredlog.Event("error", "folder.sync.apply_failed", "some remote files were not applied", map[string]any{
			"folder": folder.ID,
			"peer":   peer.ID,
			"error":  err.Error(),
		})
		return
	}
	applied := map[string]Entry{}
	for _, entry := range remote {
		if current, ok := byPath[entry.Path]; ok {
			applied[entry.Path] = current
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if err := mergeApplied(configPath, folder.ID, applied); err != nil {
		structuredlog.Event("error", "folder.sync.failed", "folder sync failed", map[string]any{
			"folder": folder.ID,
			"error":  err.Error(),
		})
	}
	if remoteCursor > 0 && entriesOnDisk(folder.Path, remote) && !(len(remote) == 0 && peerCursor(configPath, folder.ID, peer.ID) == 0) {
		rememberPeerCursor(configPath, folder.ID, peer.ID, remoteCursor)
		return
	}
	if remoteCursor > 0 && len(remote) > 0 {
		structuredlog.Event("warn", "folder.sync.incomplete", "remote journal was not stored because a file is missing on disk", map[string]any{
			"folder": folder.ID, "peer": peer.ID, "cursor": remoteCursor,
		})
	}
}

var journalLocks sync.Map

func journalLock(configPath, folderID string) *sync.Mutex {
	value, _ := journalLocks.LoadOrStore(configPath+"\x00"+folderID, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func mergeApplied(configPath, folderID string, applied map[string]Entry) error {
	entries, err := LoadJournal(configPath, folderID)
	if err != nil {
		return err
	}
	byPath := indexEntries(entries)
	for path, entry := range applied {
		current, ok := byPath[path]
		if !ok || entry.Revision >= current.Revision {
			byPath[path] = entry
		}
	}
	return saveJournal(configPath, folderID, byPath)
}
