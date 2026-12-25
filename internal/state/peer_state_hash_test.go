package state

import (
	"path/filepath"
	"sync"
	"testing"
)

func TestSavePeerFolderStateKeepsIndexedHashWhenEmptySnapshotArrives(t *testing.T) {
	store := NewJSONStore(filepath.Join(t.TempDir(), "state.json"))
	live := FolderSummary{FolderID: "docs", Cursor: 5295, Files: 4, StateHash: "108d797cee05"}
	if err := store.SavePeerFolderState("neko", live); err != nil {
		t.Fatal(err)
	}
	if err := store.SavePeerFolderState("neko", FolderSummary{FolderID: "docs", Cursor: 0, Files: 0, StateHash: EmptyStateHash}); err != nil {
		t.Fatal(err)
	}
	vector, err := store.PeerStateVector("neko")
	if err != nil {
		t.Fatal(err)
	}
	if len(vector.Folders) != 1 || vector.Folders[0].StateHash != live.StateHash || vector.Folders[0].Cursor != live.Cursor {
		t.Fatalf("empty snapshot overwrote peer hash: %+v", vector)
	}
}

func TestChangesSinceDoesNotRewindPastLocalMetadataCursor(t *testing.T) {
	store := NewJSONStore(filepath.Join(t.TempDir(), "state.json"))
	changes, err := store.ChangesSince("docs", 5295)
	if err != nil {
		t.Fatal(err)
	}
	if changes.FromCursor != 5295 || changes.ToCursor != 5295 {
		t.Fatalf("changes rewound cursor: %+v", changes)
	}
}

func TestPerFolderBadgerConcurrentSavesRetryConflicts(t *testing.T) {
	root := t.TempDir()
	store, err := NewPerFolderBadgerStore(map[string]string{
		"docs":  filepath.Join(root, "docs.badger"),
		"media": filepath.Join(root, "media.badger"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			folderID := "docs"
			if i%2 == 1 {
				folderID = "media"
			}
			errs <- store.SavePeerFolderState("neko", FolderSummary{
				FolderID:  folderID,
				Cursor:    uint64(i + 1),
				Files:     1,
				StateHash: "hash-" + folderID,
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent per-folder save: %v", err)
		}
	}
}

func TestPerFolderBadgerSaveIgnoresClosedFolderDuringTeardown(t *testing.T) {
	root := t.TempDir()
	store, err := NewPerFolderBadgerStore(map[string]string{
		"live-1225v2": filepath.Join(root, "live.badger"),
		"docs":        filepath.Join(root, "docs.badger"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SavePeerFolderState("neko", FolderSummary{FolderID: "docs", Cursor: 2, Files: 1, StateHash: "abc"}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs <- store.CloseFolder("live-1225v2")
	}()
	for i := 0; i < 7; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- store.SavePeerFolderState("neko", FolderSummary{FolderID: "docs", Cursor: uint64(i + 3), Files: 1, StateHash: "abc"})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("save during folder teardown: %v", err)
		}
	}
}
