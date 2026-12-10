package foldershare

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSecureDeleteReportsRotationalAndSSD(t *testing.T) {
	previous := classifyPath
	t.Cleanup(func() { classifyPath = previous })
	dir := filepath.Join(t.TempDir(), "docs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	classifyPath = func(string) string { return "rotational" }
	status, detail := DeleteFolder(dir)
	if status != "performed" || detail == "" {
		t.Fatalf("rotational = %s %s", status, detail)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("folder was not removed")
	}

	dir = filepath.Join(t.TempDir(), "docs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	classifyPath = func(string) string { return "ssd" }
	status, detail = DeleteFolder(dir)
	if status != "not-effective" {
		t.Fatalf("ssd = %s %s", status, detail)
	}
	if _, err := os.Stat(filepath.Join(dir, "note.txt")); !os.IsNotExist(err) {
		t.Fatal("ssd file was left on disk")
	}
}

func TestEmptyHashesMatchAndRealHashesDoNot(t *testing.T) {
	if !StateHashesMatch("", EmptyContentHash) {
		t.Fatal("empty and empty-content hashes were treated as different")
	}
	if StateHashesMatch("", "") {
		t.Fatal("two unknown hashes matched")
	}
	if StateHashesMatch("abc", EmptyContentHash) {
		t.Fatal("a real hash matched an empty folder")
	}
}
