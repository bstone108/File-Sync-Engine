package metadatastore

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"filesyncengine/internal/config"
	"filesyncengine/internal/state"
)

func Open(cfg config.Config, configPath string) (state.JSONStore, string, error) {
	backend := EffectiveBackend(cfg)
	path := ConfiguredStorePath(cfg, configPath)
	if cfg.Metadata.PerFolder {
		if backend != config.MetadataBackendBadger {
			return state.JSONStore{}, "", fmt.Errorf("metadata.perFolder requires metadata.backend to be badger")
		}
		paths := map[string]string{}
		for _, folder := range cfg.Folders {
			paths[folder.ID] = ConfiguredFolderStorePath(cfg, configPath, folder.ID)
		}
		store, err := state.NewPerFolderBadgerStore(paths)
		return store, path, err
	}
	switch backend {
	case config.MetadataBackendJSON:
		return state.NewJSONStore(path), path, nil
	case config.MetadataBackendBadger:
		store, err := state.NewBadgerStore(path)
		return store, path, err
	default:
		return state.JSONStore{}, "", fmt.Errorf("metadata backend %q is not supported", backend)
	}
}

func OpenFolder(cfg config.Config, configPath string, folderID string) (state.JSONStore, string, error) {
	if !cfg.Metadata.PerFolder {
		return Open(cfg, configPath)
	}
	if EffectiveBackend(cfg) != config.MetadataBackendBadger {
		return state.JSONStore{}, "", fmt.Errorf("metadata.perFolder requires metadata.backend to be badger")
	}
	path := ConfiguredFolderStorePath(cfg, configPath, folderID)
	store, err := state.NewBadgerStore(path)
	return store, path, err
}

type Identity struct {
	Backend config.MetadataBackend
	Path    string
	Folders string
}

func CurrentIdentity(cfg config.Config, configPath string) Identity {
	id := Identity{Backend: EffectiveBackend(cfg), Path: ConfiguredStorePath(cfg, configPath)}
	if cfg.Metadata.PerFolder {
		id.Folders = folderIdentity(cfg)
	}
	return id
}

func folderIdentity(cfg config.Config) string {
	ids := make([]string, 0, len(cfg.Folders))
	for _, folder := range cfg.Folders {
		if folder.ID == "" {
			continue
		}
		ids = append(ids, folder.ID)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

var live struct {
	mu    sync.Mutex
	store state.JSONStore
	cfg   config.Config
	path  string
}

// Bind remembers the daemon's open metadata store so a folder removal can
// close that folder's Badger database before the files are deleted.
func Bind(cfg config.Config, configPath string, store state.JSONStore) {
	live.mu.Lock()
	live.store = store
	live.cfg = cfg
	live.path = configPath
	live.mu.Unlock()
}

// ReleaseFolder closes a live per-folder database. A closed database can be
// deleted; an open one recreates files after RemoveAll.
func ReleaseFolder(folderID string) {
	live.mu.Lock()
	store := live.store
	live.mu.Unlock()
	if folderID == "" {
		return
	}
	_ = store.CloseFolder(folderID)
}

// AdoptFolders opens databases for folders added at runtime and closes
// databases for folders that left the config.
func AdoptFolders(cfg config.Config, configPath string, store state.JSONStore) error {
	Bind(cfg, configPath, store)
	if !cfg.Metadata.PerFolder {
		return nil
	}
	want := map[string]struct{}{}
	for _, folder := range cfg.Folders {
		if folder.ID == "" {
			continue
		}
		want[folder.ID] = struct{}{}
		if err := store.OpenFolder(folder.ID, ConfiguredFolderStorePath(cfg, configPath, folder.ID)); err != nil {
			return err
		}
	}
	for _, id := range store.FolderIDs() {
		if _, ok := want[id]; !ok {
			_ = store.CloseFolder(id)
		}
	}
	return nil
}

type ConfigLoader func(path string) (config.Config, error)

func CompactionStatePath(configPath string, load ConfigLoader) string {
	if cfg, err := load(configPath); err == nil {
		if statePath := ConfiguredStorePath(cfg, configPath); statePath != "" {
			return statePath
		}
	}
	return DefaultStatePath(configPath)
}

func ReloadNeeded(current Identity, next config.Config, configPath string) bool {
	nextIdentity := CurrentIdentity(next, configPath)
	return current.Backend != nextIdentity.Backend || current.Path != nextIdentity.Path || current.Folders != nextIdentity.Folders
}

type Opener func(config.Config, string) (state.JSONStore, string, error)

func ReloadStore(current Identity, currentStore state.JSONStore, next config.Config, configPath string, open Opener) (state.JSONStore, string, Identity, bool, error) {
	if !ReloadNeeded(current, next, configPath) {
		return currentStore, "", current, false, nil
	}
	nextIdentity := CurrentIdentity(next, configPath)
	// Adding or removing a folder changes Identity.Folders, but the existing
	// per-folder Badger handles still hold directory locks. Reopening every
	// folder would fail with "Cannot acquire directory lock" on unchanged
	// folders. Reuse the live store and open or close only the folders that
	// actually changed.
	if current.Backend == nextIdentity.Backend && current.Path == nextIdentity.Path && next.Metadata.PerFolder {
		if err := AdoptFolders(next, configPath, currentStore); err != nil {
			return currentStore, "", current, false, err
		}
		return currentStore, current.Path, nextIdentity, true, nil
	}
	nextStore, openedPath, err := open(next, configPath)
	if err != nil {
		return currentStore, "", current, false, err
	}
	_ = currentStore.Close()
	return nextStore, openedPath, nextIdentity, true, nil
}

func EffectiveBackend(cfg config.Config) config.MetadataBackend {
	if cfg.Metadata.Backend == "" {
		return config.MetadataBackendJSON
	}
	return cfg.Metadata.Backend
}

func ConfiguredStorePath(cfg config.Config, configPath string) string {
	if cfg.Metadata.PerFolder {
		if cfg.Metadata.Path != "" {
			return resolvePathRelativeToConfig(cfg.Metadata.Path, configPath)
		}
		return configPath + ".state.badger.d"
	}
	if cfg.Metadata.Path != "" {
		return resolvePathRelativeToConfig(cfg.Metadata.Path, configPath)
	}
	if cfg.Metadata.Backend == config.MetadataBackendBadger {
		return configPath + ".state.badger"
	}
	return DefaultStatePath(configPath)
}

func ConfiguredFolderStorePath(cfg config.Config, configPath string, folderID string) string {
	if !cfg.Metadata.PerFolder {
		return ConfiguredStorePath(cfg, configPath)
	}
	return filepath.Join(ConfiguredStorePath(cfg, configPath), SanitizePathSegment(folderID)+".badger")
}

func DefaultStatePath(configPath string) string {
	return configPath + ".state.json"
}

func resolvePathRelativeToConfig(path string, configPath string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(filepath.Dir(configPath), path)
}

func SanitizePathSegment(value string) string {
	if value == "" {
		return "folder"
	}
	var b strings.Builder
	lastUnderscore := false
	for _, r := range value {
		allowed := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_'
		if allowed {
			b.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	if b.Len() == 0 {
		return "folder"
	}
	return b.String()
}
