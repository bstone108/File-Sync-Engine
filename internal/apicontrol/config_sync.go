package apicontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"filesyncengine/internal/api"
	"filesyncengine/internal/config"
	"filesyncengine/internal/configsync"
	"filesyncengine/internal/discovery"
	"filesyncengine/internal/link"
	"filesyncengine/internal/linkstats"
	"filesyncengine/internal/nat"
)

// ConfigSyncResponse is the redacted view returned to a GUI.
type ConfigSyncResponse struct {
	GroupID         string                         `json:"groupId"`
	LocalInstanceID string                         `json:"localInstanceId"`
	Instances       []configsync.InstanceView      `json:"instances"`
	Onboarding      []configsync.OnboardingCommand `json:"onboarding,omitempty"`
}

// ConfigSyncMergeResponse is exchanged between engines. It carries the replica
// and the same instance list the GUI renders.
type ConfigSyncMergeResponse struct {
	ConfigSyncResponse
	Replica configsync.Replica `json:"replica"`
}

type configSyncEditRequest struct {
	TargetInstanceID string `json:"targetInstanceId"`
	Path             string `json:"path"`
	Value            any    `json:"value"`
	Deleted          bool   `json:"deleted"`
}

type configSyncMergeRequest struct {
	Replica configsync.Replica `json:"replica"`
}

type onboardingRequest struct {
	TargetInstanceID string `json:"targetInstanceId"`
	Action           string `json:"action"`
	Code             string `json:"code"`
}

// OnboardingResponse is the GUI view after queueing or finishing one
// onboarding action for the selected instance.
type OnboardingResponse struct {
	ConfigSyncResponse
	Command configsync.OnboardingCommand `json:"command"`
}

// HandleConfigSync returns linked instances for the GUI. The local engine is first.
func HandleConfigSync(configPath string) (ConfigSyncResponse, error) {
	store, replica, err := loadPublishedReplica(configPath)
	if err != nil {
		return ConfigSyncResponse{}, err
	}
	if err := executePendingOnboarding(context.Background(), configPath, &replica); err != nil {
		return ConfigSyncResponse{}, err
	}
	saved, err := store.Update(func(current *configsync.Replica) error {
		if conn, ok := replica.Connections[replica.InstanceID]; ok {
			existing := current.Connections[replica.InstanceID]
			if current.Connections == nil || configsync.Compare(conn.Clock, existing.Clock) > 0 {
				if current.Connections == nil {
					current.Connections = map[string]configsync.Connection{}
				}
				current.Connections[replica.InstanceID] = conn
			}
		}
		current.AdoptOnboarding(replica.Onboarding)
		return nil
	})
	if err != nil {
		return ConfigSyncResponse{}, err
	}
	return responseFrom(saved), nil
}

// HandleConfigSyncEdit queues a field change for one linked engine.
func HandleConfigSyncEdit(configPath string, raw json.RawMessage) (ConfigSyncResponse, error) {
	var req configSyncEditRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return ConfigSyncResponse{}, fmt.Errorf("invalid config sync edit")
	}
	if req.TargetInstanceID == "" || req.Path == "" {
		return ConfigSyncResponse{}, fmt.Errorf("targetInstanceId and path are required")
	}
	if err := configsync.ValidateInstanceID(req.TargetInstanceID); err != nil {
		return ConfigSyncResponse{}, err
	}
	store, err := openStore(configPath)
	if err != nil {
		return ConfigSyncResponse{}, err
	}
	replica, err := store.Update(func(replica *configsync.Replica) error {
		edit, err := replica.QueueEdit(req.TargetInstanceID, req.Path, req.Value, req.Deleted, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		if edit.Status == configsync.StatusApplied {
			return applyOwnRecord(configPath, *replica)
		}
		return nil
	})
	if err != nil {
		return ConfigSyncResponse{}, err
	}
	return responseFrom(replica), nil
}

// HandleConfigSyncMerge folds a peer replica into the local database.
func HandleConfigSyncMerge(configPath string, raw json.RawMessage) (ConfigSyncMergeResponse, error) {
	var req configSyncMergeRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return ConfigSyncMergeResponse{}, fmt.Errorf("invalid config sync replica")
	}
	store, local, err := loadPublishedReplica(configPath)
	if err != nil {
		return ConfigSyncMergeResponse{}, err
	}
	if local.GroupID != "" && req.Replica.GroupID != local.GroupID {
		return ConfigSyncMergeResponse{}, fmt.Errorf("config sync group mismatch")
	}
	saved, err := acceptRemoteReplica(store, local, req.Replica, func(merged *configsync.Replica, stats configsync.MergeStats) error {
		if stats.EditsApplied > 0 {
			if err := applyOwnRecord(configPath, *merged); err != nil {
				return err
			}
		}
		if err := executePendingOnboarding(context.Background(), configPath, merged); err != nil {
			return err
		}
		return applyFolderCommands(configPath, merged)
	})
	if err != nil {
		return ConfigSyncMergeResponse{}, err
	}
	view := responseFrom(saved)
	return ConfigSyncMergeResponse{ConfigSyncResponse: view, Replica: saved}, nil
}

// ExchangeConfigSync pushes the local replica to a paired engine and saves the
// merged result. Pending edits for engines this peer cannot dial directly still
// travel inside whichever replica is online.
func ExchangeConfigSync(ctx context.Context, configPath string, peer config.PeerConfig) error {
	store, local, err := loadPublishedReplica(configPath)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(configSyncMergeRequest{Replica: local})
	if err != nil {
		return err
	}
	body, _, err := link.PostJSON(ctx, peer, "/v1/config-sync/merge", payload)
	if err != nil {
		return err
	}
	var remote ConfigSyncMergeResponse
	if err := json.Unmarshal(body, &remote); err != nil {
		return err
	}
	// Merge into the replica on disk, not the snapshot taken before the POST.
	// An edit queued while the request was in flight has to survive.
	_, err = acceptRemoteReplica(store, local, remote.Replica, func(merged *configsync.Replica, _ configsync.MergeStats) error {
		if err := executePendingOnboarding(ctx, configPath, merged); err != nil {
			return err
		}
		return applyFolderCommands(configPath, merged)
	})
	return err
}

// acceptRemoteReplica folds remote into the replica currently on disk. Callers
// that loaded a snapshot, did network work, then saved that snapshot used to
// erase an edit queued in between.
func acceptRemoteReplica(store *configsync.Store, announced, remote configsync.Replica, after func(*configsync.Replica, configsync.MergeStats) error) (configsync.Replica, error) {
	return store.Update(func(current *configsync.Replica) error {
		merged, stats := configsync.Merge(*current, remote)
		keepNewerConnection(&merged, announced)
		if after != nil {
			if err := after(&merged, stats); err != nil {
				return err
			}
		}
		*current = merged
		return nil
	})
}

// keepNewerConnection keeps this engine's announcement when it is newer than
// the one in the merged replica. The announcement is published into the
// snapshot sent to the peer and may not be on disk yet.
func keepNewerConnection(merged *configsync.Replica, announced configsync.Replica) {
	if merged == nil {
		return
	}
	conn, ok := announced.Connections[announced.InstanceID]
	if !ok {
		return
	}
	if merged.Connections == nil {
		merged.Connections = map[string]configsync.Connection{}
	}
	existing := merged.Connections[announced.InstanceID]
	if configsync.Compare(conn.Clock, existing.Clock) > 0 {
		merged.Connections[announced.InstanceID] = conn
	}
}

func executePendingOnboarding(ctx context.Context, configPath string, replica *configsync.Replica) error {
	pending := make([]string, 0)
	for _, command := range replica.Onboarding {
		if command.TargetInstanceID == replica.InstanceID && command.Status == configsync.OnboardingPending {
			pending = append(pending, command.ID)
		}
	}
	now := time.Now().UnixMilli()
	for _, id := range pending {
		command, ok := onboardingByID(*replica, id)
		if !ok {
			continue
		}
		if !claimOnboarding(id) {
			continue
		}
		err := runOnboardingCommand(ctx, configPath, replica, command, now)
		releaseOnboarding(id)
		if err != nil {
			return err
		}
	}
	return nil
}

var (
	onboardMu   sync.Mutex
	onboardBusy = map[string]struct{}{}
)

func claimOnboarding(id string) bool {
	onboardMu.Lock()
	defer onboardMu.Unlock()
	if _, busy := onboardBusy[id]; busy {
		return false
	}
	onboardBusy[id] = struct{}{}
	return true
}

func releaseOnboarding(id string) {
	onboardMu.Lock()
	delete(onboardBusy, id)
	onboardMu.Unlock()
}

func runOnboardingCommand(ctx context.Context, configPath string, replica *configsync.Replica, command configsync.OnboardingCommand, now int64) error {
	switch command.Action {
	case configsync.OnboardingIssue:
		issued, issueErr := HandleIssuePairCode(configPath, "")
		if issueErr != nil {
			_, err := replica.CompleteOnboarding(command.ID, configsync.OnboardingFailed, "", "", onboardingFailure(issueErr, command.Code), now)
			return err
		}
		_, err := replica.CompleteOnboarding(command.ID, configsync.OnboardingDone, issued.Code, issued.ExpiresAt.UTC().Format(time.RFC3339), "Pairing code is ready. It can be used once.", now)
		return err
	case configsync.OnboardingAccept:
		response, redeemErr := HandleRedeemPairCode(ctx, configPath, api.PairCodeRedeemRequest{Code: command.Code})
		if redeemErr != nil {
			_, err := replica.CompleteOnboarding(command.ID, configsync.OnboardingFailed, "", "", onboardingFailure(redeemErr, command.Code), now)
			return err
		}
		message := response.Message
		if message == "" {
			message = "paired by code"
		}
		_, err := replica.CompleteOnboarding(command.ID, configsync.OnboardingDone, "", "", message, now)
		return err
	default:
		_, err := replica.CompleteOnboarding(command.ID, configsync.OnboardingFailed, "", "", "unsupported onboarding action", now)
		return err
	}
}

func mergeOnboarding(current *configsync.Replica, executed []configsync.OnboardingCommand) {
	if current == nil {
		return
	}
	byID := map[string]configsync.OnboardingCommand{}
	for _, command := range executed {
		byID[command.ID] = command
	}
	seen := map[string]struct{}{}
	for i, command := range current.Onboarding {
		if updated, ok := byID[command.ID]; ok {
			current.Onboarding[i] = updated
			seen[command.ID] = struct{}{}
		}
	}
	for _, command := range executed {
		if _, ok := seen[command.ID]; ok {
			continue
		}
		current.Onboarding = append(current.Onboarding, command)
	}
}

func onboardingByID(replica configsync.Replica, id string) (configsync.OnboardingCommand, bool) {
	for _, command := range replica.Onboarding {
		if command.ID == id {
			return command, true
		}
	}
	return configsync.OnboardingCommand{}, false
}

func onboardingFailure(err error, code string) string {
	message := err.Error()
	if code != "" {
		message = strings.ReplaceAll(message, code, "the pairing code")
	}
	return message
}

func responseFrom(replica configsync.Replica) ConfigSyncResponse {
	views := replica.Instances()
	total := linkstats.Default.Total()
	for i := range views {
		if views[i].Local {
			views[i].AverageBytesPerSecond = total.AverageBytesPerSecond
			views[i].PendingBytes = total.PendingBytes
			continue
		}
		sample := linkstats.Default.Get(views[i].InstanceID)
		if sample == (linkstats.Sample{}) {
			sample = linkstats.Default.Get(views[i].Label)
		}
		views[i].AverageBytesPerSecond = sample.AverageBytesPerSecond
		views[i].PendingBytes = sample.PendingBytes
	}
	return ConfigSyncResponse{
		GroupID:         replica.GroupID,
		LocalInstanceID: replica.InstanceID,
		Instances:       views,
		Onboarding:      append([]configsync.OnboardingCommand(nil), replica.Onboarding...),
	}
}

// HandleOnboarding queues pairing-code issue or accept for one linked instance.
// The local instance runs it immediately. Any other instance keeps the command
// pending so the mesh can deliver it, and that instance runs it when it is online.
func HandleOnboarding(ctx context.Context, configPath string, raw json.RawMessage) (OnboardingResponse, error) {
	var req onboardingRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return OnboardingResponse{}, fmt.Errorf("invalid onboarding request")
	}
	store, err := openStore(configPath)
	if err != nil {
		return OnboardingResponse{}, err
	}
	replica, err := store.Update(func(replica *configsync.Replica) error {
		_, err := replica.QueueOnboarding(req.TargetInstanceID, req.Action, req.Code, time.Now().UnixMilli())
		return err
	})
	if err != nil {
		return OnboardingResponse{}, err
	}
	commandID := replica.Onboarding[len(replica.Onboarding)-1].ID
	if req.TargetInstanceID == replica.InstanceID {
		// Pairing lookup and the claim dial can take the DHT budget. Doing
		// that work while the config-sync lock is held stalls every GUI poll
		// and deadlocks if the dial calls back into this store.
		if err := executePendingOnboarding(ctx, configPath, &replica); err != nil {
			return OnboardingResponse{}, err
		}
		replica, err = store.Update(func(current *configsync.Replica) error {
			mergeOnboarding(current, replica.Onboarding)
			return nil
		})
		if err != nil {
			return OnboardingResponse{}, err
		}
	}
	command, ok := onboardingByID(replica, commandID)
	if !ok {
		return OnboardingResponse{}, fmt.Errorf("onboarding command was not found")
	}
	return OnboardingResponse{ConfigSyncResponse: responseFrom(replica), Command: command}, nil
}

func openStore(configPath string) (*configsync.Store, error) {
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		return nil, err
	}
	if cfg.NodeName == "" {
		return nil, fmt.Errorf("nodeName is required for config sync")
	}
	path := filepath.Join(filepath.Dir(configPath), "config-sync.json")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		id, err := configsync.NewInstanceID()
		if err != nil {
			return nil, err
		}
		return configsync.Open(path, identityGroupID(cfg), id)
	} else if err != nil {
		return nil, err
	}
	return configsync.Open(path, identityGroupID(cfg), "")
}

func loadPublishedReplica(configPath string) (*configsync.Store, configsync.Replica, error) {
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		return nil, configsync.Replica{}, err
	}
	store, err := openStore(configPath)
	if err != nil {
		return nil, configsync.Replica{}, err
	}
	replica, err := store.Load()
	if err != nil {
		return nil, configsync.Replica{}, err
	}
	announcement := discovery.CurrentHelperAnnouncement(discovery.SharedPeerID(), discovery.SharedListenAddrs())
	if _, err := replica.PublishConnection(configsync.Connection{
		InstanceID:   replica.InstanceID,
		Label:        cfg.NodeName,
		APIURL:       cfg.API.AdvertiseURL,
		DiscoveryID:  cfg.Identity.PublicKey,
		DHTPeerID:    announcement.DHTPeerID,
		RelayAddrs:   announcement.RelayAddrs,
		MeshHelper:   announcement.Enabled,
		Reachable:    announcement.Reachable,
		InboundClass: string(nat.LocalClass()),
		Transports:   nat.LocalTransports(),
		AddedFolders: addedFolderIDs(cfg),
		Online:       true,
		LastSeen:     time.Now().UTC().Format(time.RFC3339),
	}, time.Now().UnixMilli()); err != nil {
		return nil, configsync.Replica{}, err
	}
	noteReplicaMembers(cfg, replica)
	return store, replica, nil
}

func noteReplicaMembers(cfg config.Config, replica configsync.Replica) {
	discovery.RefreshIdentityMembers(cfg)
	var ids []string
	var relays []string
	var exchanged []discovery.Peer
	for id, conn := range replica.Connections {
		if conn.DHTPeerID != "" && id != replica.InstanceID {
			ids = append(ids, conn.DHTPeerID)
		}
		if conn.MeshHelper {
			relays = append(relays, conn.RelayAddrs...)
		}
		addresses := append([]string(nil), conn.Addresses...)
		if conn.APIURL != "" {
			addresses = append(addresses, conn.APIURL)
		}
		if len(addresses) == 0 {
			continue
		}
		if conn.DHTPeerID != "" {
			exchanged = append(exchanged, discovery.Peer{ID: conn.DHTPeerID, Addresses: addresses})
		}
		for _, peer := range cfg.Peers {
			if peer.ID == "" {
				continue
			}
			if conn.DHTPeerID != "" && peer.DHTPeerID == conn.DHTPeerID {
				exchanged = append(exchanged, discovery.Peer{ID: peer.ID, Addresses: addresses})
			} else if conn.DiscoveryID != "" && peer.IdentityPublicKey == conn.DiscoveryID {
				exchanged = append(exchanged, discovery.Peer{ID: peer.ID, Addresses: addresses})
			}
		}
	}
	discovery.SetConnectionMembers(ids)
	discovery.SetIdentityRelays(relays)
	discovery.MergePunchMesh(discovery.SharedPeerID(), punchMesh(replica))
	if len(exchanged) > 0 {
		discovery.NoteExchangedPeers(exchanged)
	}
}

func punchMesh(replica configsync.Replica) []discovery.MeshNode {
	self := discovery.SharedPeerID()
	var links []string
	var nodes []discovery.MeshNode
	for id, conn := range replica.Connections {
		if conn.DHTPeerID == "" || conn.DHTPeerID == self || id == replica.InstanceID {
			continue
		}
		links = append(links, conn.DHTPeerID)
		if conn.DHTPeerID != "" {
			nat.SetPeerClass(conn.DHTPeerID, nat.ParseClass(conn.InboundClass))
		}
		nodes = append(nodes, discovery.MeshNode{
			ID:     conn.DHTPeerID,
			Addrs:  append([]string(nil), conn.RelayAddrs...),
			Public: conn.Reachable == "public" || conn.MeshHelper || conn.InboundClass == string(nat.ClassPublic),
		})
	}
	if self != "" {
		nodes = append(nodes, discovery.MeshNode{ID: self, Links: links})
	}
	return nodes
}

// recordOwnSettings copies this engine's non-secret settings into its own
// replica record so linked GUIs can view them. It does not write any other
// instance's record.
func recordOwnSettings(configPath string, cfg config.Config) error {
	store, replica, err := loadPublishedReplica(configPath)
	if err != nil {
		return err
	}
	wall := time.Now().UnixMilli()
	for key, value := range ownSettings(cfg) {
		if _, err := replica.SetOwn(key, value, false, wall); err != nil {
			return err
		}
	}
	return store.Save(replica)
}

func ownSettings(cfg config.Config) map[string]any {
	settings := map[string]any{}
	if cfg.Logging.Level != "" {
		settings["logging.level"] = string(cfg.Logging.Level)
	}
	if cfg.Logging.Output != "" {
		settings["logging.output"] = cfg.Logging.Output
	}
	if cfg.Transfer.SendBytesPerSecond != 0 {
		settings["transfer.sendBytesPerSecond"] = cfg.Transfer.SendBytesPerSecond
	}
	if cfg.Transfer.ReceiveBytesPerSecond != 0 {
		settings["transfer.receiveBytesPerSecond"] = cfg.Transfer.ReceiveBytesPerSecond
	}
	return settings
}

// applyOwnRecord writes this engine's own record into the local config file.
// Records stored for other instances are ignored.
func applyOwnRecord(configPath string, replica configsync.Replica) error {
	field, ok := replica.OwnRecord().Fields["logging.level"]
	if !ok || field.Deleted {
		return nil
	}
	level, ok := field.Value.(string)
	if !ok || level == "" {
		return nil
	}
	switch config.LogLevel(level) {
	case config.LogLevelDebug, config.LogLevelInfo, config.LogLevelWarn, config.LogLevelError, config.LogLevelOff:
	default:
		return fmt.Errorf("logging.level %q is not a setting this engine applies", level)
	}
	return config.UpdateFile(configPath, func(cfg *config.Config) error {
		if string(cfg.Logging.Level) == level {
			return nil
		}
		cfg.Logging.Level = config.LogLevel(level)
		return cfg.Validate()
	})
}

func identityGroupID(cfg config.Config) string {
	for _, group := range cfg.Identity.Groups {
		if group.Enabled && group.ID != "" {
			return group.ID
		}
	}
	return "primary"
}

func addedFolderIDs(cfg config.Config) []string {
	var ids []string
	for _, folder := range cfg.Folders {
		if folder.ID == "" || strings.TrimSpace(folder.Path) == "" || !folder.SharingEnabled() {
			continue
		}
		ids = append(ids, folder.ID)
	}
	return ids
}
