package configops

import (
	"os"
	"path/filepath"
	"testing"

	"filesyncengine/internal/config"
)

func TestRemovePeerAndFolderPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fse.jsonc")
	if _, _, err := config.EnsureFile(path); err != nil {
		t.Fatal(err)
	}
	if err := AddPeer(path, "peer-remove", "pipe:stdio"); err != nil {
		t.Fatal(err)
	}
	if err := AddFolder(path, "remove-me", "/tmp/remove", "recvonly"); err != nil {
		t.Fatal(err)
	}
	if err := RemovePeer(path, "peer-remove"); err != nil {
		t.Fatalf("RemovePeer: %v", err)
	}
	if err := RemoveFolder(path, "remove-me"); err != nil {
		t.Fatalf("RemoveFolder: %v", err)
	}
	cfg, err := config.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range cfg.Peers {
		if peer.ID == "peer-remove" {
			t.Fatalf("peer still present")
		}
	}
	for _, folder := range cfg.Folders {
		if folder.ID == "remove-me" {
			t.Fatalf("folder still present")
		}
	}
}

func TestRemoveFolderDeletesJournalAndMetadata(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.jsonc")
	if _, _, err := config.EnsureFile(path); err != nil {
		t.Fatal(err)
	}
	if err := AddFolder(path, "photos", "/data/photos", "sendreceive"); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "sync-journals", "photos.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal+".cursors", []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal+".tmp", []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	badger := filepath.Join(dir, "metadata", "photos.badger")
	if err := os.MkdirAll(badger, 0o755); err != nil {
		t.Fatal(err)
	}
	byFolder := filepath.Join(dir, "metadata", "by-folder", "photos.badger")
	if err := os.MkdirAll(byFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badger, "MANIFEST"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RemoveFolder(path, "photos"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("journal still present: %v", err)
	}
	if _, err := os.Stat(journal + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("journal temp still present: %v", err)
	}
	if _, err := os.Stat(journal + ".cursors"); !os.IsNotExist(err) {
		t.Fatalf("journal cursors still present: %v", err)
	}
	if _, err := os.Stat(badger); !os.IsNotExist(err) {
		t.Fatalf("metadata still present: %v", err)
	}
	if _, err := os.Stat(byFolder); !os.IsNotExist(err) {
		t.Fatalf("by-folder metadata still present: %v", err)
	}
}
