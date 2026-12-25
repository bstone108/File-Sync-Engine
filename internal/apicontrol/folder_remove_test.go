package apicontrol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"filesyncengine/internal/api"
	"filesyncengine/internal/config"
	"filesyncengine/internal/configsync"
	"filesyncengine/internal/foldershare"
)

func TestLocalRemoveKeepsFilesAndOtherEngines(t *testing.T) {
	configPath, dir := folderFixture(t, "docs")
	file := filepath.Join(dir, "keep.txt")
	if _, err := HandleFolderCommand(configPath, api.FolderCommandRequest{Action: "remove", ID: "docs"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("local file was deleted: %v", err)
	}
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Folders) != 0 {
		t.Fatalf("folder still configured: %+v", cfg.Folders)
	}
	store, err := openStore(configPath)
	if err != nil {
		t.Fatal(err)
	}
	replica, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(replica.Folders) != 0 {
		t.Fatalf("local remove was sent to other engines: %+v", replica.Folders)
	}
}

func TestEverywhereRemoveLeavesFilesUntilDeleteIsRequested(t *testing.T) {
	originPath, originDir := folderFixture(t, "docs")
	offlinePath, offlineDir := folderFixture(t, "docs")
	originFile := filepath.Join(originDir, "keep.txt")
	offlineFile := filepath.Join(offlineDir, "keep.txt")

	if _, err := HandleFolderCommand(originPath, api.FolderCommandRequest{Action: "remove", ID: "docs", Scope: "everywhere"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(originFile); err != nil {
		t.Fatalf("origin file deleted without deleteFiles: %v", err)
	}
	if _, err := os.Stat(foldershare.JournalPath(originPath, "docs")); !os.IsNotExist(err) {
		t.Fatal("origin journal was left behind")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(originPath), "metadata", "docs.badger")); !os.IsNotExist(err) {
		t.Fatal("origin metadata was left behind")
	}
	applyOffline(t, originPath, offlinePath)
	if _, err := os.Stat(offlineFile); err != nil {
		t.Fatalf("offline file deleted without deleteFiles: %v", err)
	}
	cfg, err := config.LoadFile(offlinePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Folders) != 0 {
		t.Fatalf("offline engine still syncs the folder: %+v", cfg.Folders)
	}
	if _, err := os.Stat(foldershare.JournalPath(offlinePath, "docs")); !os.IsNotExist(err) {
		t.Fatal("offline journal was left behind")
	}
	if _, err := os.Stat(foldershare.JournalPath(offlinePath, "docs") + ".cursors"); !os.IsNotExist(err) {
		t.Fatal("offline journal cursors were left behind")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(offlinePath), "metadata", "docs.badger")); !os.IsNotExist(err) {
		t.Fatal("offline metadata was left behind")
	}
}

func TestLocalRemoveDeletesJournalCursorsAndMetadata(t *testing.T) {
	configPath, dir := folderFixture(t, "docs")
	if _, err := HandleFolderCommand(configPath, api.FolderCommandRequest{Action: "remove", ID: "docs"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatalf("local file was deleted: %v", err)
	}
	if _, err := os.Stat(foldershare.JournalPath(configPath, "docs")); !os.IsNotExist(err) {
		t.Fatal("local journal was left behind")
	}
	if _, err := os.Stat(foldershare.JournalPath(configPath, "docs") + ".cursors"); !os.IsNotExist(err) {
		t.Fatal("local journal cursors were left behind")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(configPath), "metadata", "docs.badger")); !os.IsNotExist(err) {
		t.Fatal("local metadata was left behind")
	}
}

func TestEverywhereDeleteFilesRequiresTheNameAndRemovesAnOfflineCopy(t *testing.T) {
	originPath, _ := folderFixture(t, "docs")
	if _, err := HandleFolderCommand(originPath, api.FolderCommandRequest{Action: "remove", ID: "docs", Scope: "everywhere", DeleteFiles: true}); err == nil {
		t.Fatal("deleteFiles without the folder name was accepted")
	}
	offlinePath, offlineDir := folderFixture(t, "docs")
	offlineFile := filepath.Join(offlineDir, "keep.txt")
	if _, err := HandleFolderCommand(originPath, api.FolderCommandRequest{
		Action: "remove", ID: "docs", Scope: "everywhere", DeleteFiles: true, Confirm: "docs",
	}); err != nil {
		t.Fatal(err)
	}
	applyOffline(t, originPath, offlinePath)
	if _, err := os.Stat(offlineFile); !os.IsNotExist(err) {
		t.Fatalf("offline file still present: %v", err)
	}
	if _, err := os.Stat(offlineDir); !os.IsNotExist(err) {
		t.Fatalf("offline folder still present: %v", err)
	}
}

func folderFixture(t *testing.T, id string) (string, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.json")
	cfg := config.Config{
		NodeName: "engine-" + filepath.Base(root),
		Folders:  []config.FolderConfig{{ID: id, Path: dir, Enabled: true, Mode: config.ModeSendReceive}},
	}
	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteFileAtomic(configPath, append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	journal := foldershare.JournalPath(configPath, id)
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal+".cursors", []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	badger := filepath.Join(root, "metadata", id+".badger")
	if err := os.MkdirAll(badger, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badger, "MANIFEST"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return configPath, dir
}

func applyOffline(t *testing.T, originPath, offlinePath string) {
	t.Helper()
	originStore, err := openStore(originPath)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := originStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	offlineStore, err := openStore(offlinePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = offlineStore.Update(func(current *configsync.Replica) error {
		merged, _ := configsync.Merge(*current, origin)
		*current = merged
		return applyFolderCommands(offlinePath, current)
	})
	if err != nil {
		t.Fatal(err)
	}
}
