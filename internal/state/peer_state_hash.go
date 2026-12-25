package state

import "strings"

// EmptyStateHash is SHA-256 of no bytes. An empty metadata snapshot uses it.
const EmptyStateHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// EmptyFolderStateHash reports a missing hash or the empty-content hash.
func EmptyFolderStateHash(hash string) bool {
	return hash == "" || strings.EqualFold(hash, EmptyStateHash)
}

func unindexedEmptySummary(summary FolderSummary) bool {
	return EmptyFolderStateHash(summary.StateHash) && summary.Files == 0 && summary.Tombstones == 0
}

func hasIndexedPeerSummary(summary FolderSummary) bool {
	return summary.Files > 0 || summary.Tombstones > 0 || (summary.StateHash != "" && !EmptyFolderStateHash(summary.StateHash))
}

// preservePeerFolderSummary keeps a previously recorded non-empty folder hash
// when an empty metadata snapshot would otherwise replace it. foldershare
// journals can hold files and a high cursor while the metadata store is still
// empty, and catch-up must not rewrite that live hash to sha256("").
func preservePeerFolderSummary(existing, incoming FolderSummary) FolderSummary {
	if !hasIndexedPeerSummary(existing) {
		return incoming
	}
	if EmptyFolderStateHash(incoming.StateHash) && incoming.Files > 0 {
		kept := existing
		if incoming.Cursor > kept.Cursor {
			kept.Cursor = incoming.Cursor
		}
		if kept.FolderID == "" {
			kept.FolderID = incoming.FolderID
		}
		return kept
	}
	if unindexedEmptySummary(incoming) && (incoming.Cursor == 0 || incoming.Cursor < existing.Cursor) {
		kept := existing
		if kept.FolderID == "" {
			kept.FolderID = incoming.FolderID
		}
		return kept
	}
	return incoming
}
