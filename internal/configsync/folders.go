package configsync

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// AddedFolder is a folder an identity engine has created. Path stays on that
// engine. Other engines list it as available until they add a local path.
type AddedFolder struct {
	ID   string
	Mode string
}

// RemoteAddedFolders reads the local config-sync replica and reports which
// folder ids each other identity engine has added. Keys are DHT peer ids and
// identity public keys.
func RemoteAddedFolders(configPath string) map[string]map[string]struct{} {
	out := map[string]map[string]struct{}{}
	replica, ok := readReplica(configPath)
	if !ok {
		return out
	}
	for id, conn := range replica.Connections {
		if id == replica.InstanceID || len(conn.AddedFolders) == 0 {
			continue
		}
		addRemoteFolders(out, conn.DHTPeerID, conn.AddedFolders)
		addRemoteFolders(out, conn.DiscoveryID, conn.AddedFolders)
	}
	return out
}

// AvailableFolders are folder ids another identity engine has added that this
// engine has not. Mode is a hint from the publisher.
func AvailableFolders(configPath string, localIDs map[string]struct{}) []AddedFolder {
	replica, ok := readReplica(configPath)
	if !ok {
		return nil
	}
	seen := map[string]AddedFolder{}
	for id, conn := range replica.Connections {
		if id == replica.InstanceID {
			continue
		}
		for _, folderID := range conn.AddedFolders {
			if folderID == "" {
				continue
			}
			if _, have := localIDs[folderID]; have {
				continue
			}
			if _, ok := seen[folderID]; ok {
				continue
			}
			seen[folderID] = AddedFolder{ID: folderID, Mode: "sendrecv"}
		}
	}
	out := make([]AddedFolder, 0, len(seen))
	for _, folder := range seen {
		out = append(out, folder)
	}
	return out
}

func readReplica(configPath string) (Replica, bool) {
	path := filepath.Join(filepath.Dir(configPath), "config-sync.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return Replica{}, false
	}
	var replica Replica
	if err := json.Unmarshal(raw, &replica); err != nil {
		return Replica{}, false
	}
	return replica, true
}

func addRemoteFolders(out map[string]map[string]struct{}, key string, folders []string) {
	if key == "" {
		return
	}
	set := out[key]
	if set == nil {
		set = map[string]struct{}{}
		out[key] = set
	}
	for _, id := range folders {
		if id != "" {
			set[id] = struct{}{}
		}
	}
}

// IdentityMatch is an identity-group peer learned from the config-sync replica.
// Older paired peers have no identityGroupId in config.jsonc, but the replica
// already lists them in the group.
type IdentityMatch struct {
	GroupID   string
	DHTPeerID string
}

// MatchIdentityPeer reports the replica group and DHT id for a paired peer.
// groupIDs are this engine's enabled identity groups. A match requires the
// replica group to be one of them and the connection to name the peer.
func MatchIdentityPeer(configPath string, groupIDs []string, peerID, publicKey, dhtID string) (IdentityMatch, bool) {
	replica, ok := readReplica(configPath)
	if !ok || !groupEnabled(groupIDs, replica.GroupID) {
		return IdentityMatch{}, false
	}
	for id, conn := range replica.Connections {
		if id == replica.InstanceID {
			continue
		}
		if !connectionNamesPeer(conn, peerID, publicKey, dhtID) {
			continue
		}
		match := IdentityMatch{GroupID: replica.GroupID, DHTPeerID: conn.DHTPeerID}
		return match, true
	}
	return IdentityMatch{}, false
}

func groupEnabled(ids []string, groupID string) bool {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return false
	}
	for _, id := range ids {
		if strings.TrimSpace(id) == groupID {
			return true
		}
	}
	return false
}

func connectionNamesPeer(conn Connection, peerID, publicKey, dhtID string) bool {
	if dhtID != "" && conn.DHTPeerID == dhtID {
		return true
	}
	if publicKey != "" && conn.DiscoveryID == publicKey {
		return true
	}
	if peerID != "" && (conn.Label == peerID || conn.InstanceID == peerID) {
		return true
	}
	return false
}
