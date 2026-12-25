package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"filesyncengine/internal/access"
	"filesyncengine/internal/advertise"
	"filesyncengine/internal/block"
	"filesyncengine/internal/config"
	"filesyncengine/internal/configsync"
	"filesyncengine/internal/foldershare"
	"filesyncengine/internal/link"
	"filesyncengine/internal/nat"
	"filesyncengine/internal/pairing"
	"filesyncengine/internal/peeridentity"
	"filesyncengine/internal/scanner"
	"filesyncengine/internal/schemaversion"
	"filesyncengine/internal/state"
	"filesyncengine/internal/transferprogress"
)

type State struct {
	NodeName            string            `json:"nodeName"`
	EngineSchemaVersion int               `json:"engineSchemaVersion,omitempty"`
	IdentityPublicKey   string            `json:"identityPublicKey,omitempty"`
	AdvertiseURL        string            `json:"advertiseURL,omitempty"`
	APIListen           string            `json:"apiListen,omitempty"`
	PublishedAPIPort    int               `json:"publishedAPIPort,omitempty"`
	StartedAt           time.Time         `json:"startedAt"`
	ConfigPath          string            `json:"configPath"`
	ConfigVersion       uint64            `json:"configVersion"`
	Folders             int               `json:"folders"`
	Peers               int               `json:"peers"`
	Status              string            `json:"status"`
	Maintenance         MaintenanceState  `json:"maintenance"`
	Backup              BackupState       `json:"backup"`
	WebGUI              WebGUIState       `json:"webGUI,omitempty"`
	NATType             string            `json:"natType,omitempty"`
	STUNMappedAddress   string            `json:"stunMappedAddress,omitempty"`
	InboundClass        string            `json:"inboundClass,omitempty"`
	InboundTransports   map[string]string `json:"inboundTransports,omitempty"`
	FoldersState        []FolderState     `json:"-"`
	PeersState          []PeerState       `json:"-"`
}

// WebGUIState is the running web GUI package and the latest auto-update check.
// It is runtime status, not a secret and not a desktop Sparkle update.
type WebGUIState struct {
	Enabled           bool      `json:"enabled"`
	Version           string    `json:"version,omitempty"`
	LastUpdateCheck   time.Time `json:"lastUpdateCheck,omitempty"`
	LastUpdateResult  string    `json:"lastUpdateResult,omitempty"`
	LastUpdateMessage string    `json:"lastUpdateMessage,omitempty"`
	AutoUpdate        bool      `json:"autoUpdate"`
}

type MaintenanceState struct {
	Enabled         bool                 `json:"enabled"`
	LastManualScrub *MaintenanceRunState `json:"lastManualScrub,omitempty"`
}

type BackupState struct {
	Enabled     bool                 `json:"enabled"`
	Mode        string               `json:"mode,omitempty"`
	Snapshots   BackupSnapshotState  `json:"snapshots,omitempty"`
	LastRestore *RestoreRunState     `json:"lastRestore,omitempty"`
	LastScrub   *BackupScrubRunState `json:"lastScrub,omitempty"`
}

type BackupScrubRunState struct {
	StartedAt            time.Time `json:"startedAt"`
	FinishedAt           time.Time `json:"finishedAt"`
	ArchiveCheckedJobs   int       `json:"archiveCheckedJobs"`
	ArchiveMissingBlocks int       `json:"archiveMissingBlocks"`
	ArchiveCorruptBlocks int       `json:"archiveCorruptBlocks"`
	ArchiveOrphanBlocks  int       `json:"archiveOrphanBlocks"`
	CheckpointSnapshots  int       `json:"checkpointSnapshots"`
	DegradedSnapshots    int       `json:"degradedSnapshots"`
	RepairableBlocks     int       `json:"repairableBlocks"`
	UnresolvedBlocks     int       `json:"unresolvedBlocks"`
	Message              string    `json:"message,omitempty"`
}

type RestoreRunState struct {
	StartedAt      time.Time `json:"startedAt"`
	FinishedAt     time.Time `json:"finishedAt"`
	SnapshotID     string    `json:"snapshotId"`
	FolderID       string    `json:"folderId"`
	Destination    string    `json:"destination"`
	TotalFiles     int       `json:"totalFiles"`
	RestoredFiles  int       `json:"restoredFiles"`
	RestoredBytes  int64     `json:"restoredBytes"`
	SkippedFiles   int       `json:"skippedFiles"`
	RemainingFiles int       `json:"remainingFiles"`
	Message        string    `json:"message,omitempty"`
}

type BackupSnapshotState struct {
	TotalSnapshots            int                                   `json:"totalSnapshots"`
	MetadataSnapshots         int                                   `json:"metadataSnapshots"`
	ArchiveProtectedSnapshots int                                   `json:"archiveProtectedSnapshots"`
	DBCheckpointSnapshots     int                                   `json:"dbCheckpointSnapshots"`
	Items                     map[string]BackupSnapshotAvailability `json:"items,omitempty"`
}

type BackupSnapshotAvailability struct {
	SnapshotID            string                    `json:"snapshotId"`
	FolderID              string                    `json:"folderId"`
	MetadataPresent       bool                      `json:"metadataPresent"`
	DBCheckpointAvailable bool                      `json:"dbCheckpointAvailable"`
	ArchiveFullyProtected bool                      `json:"archiveFullyProtected"`
	Archive               BackupArchiveAvailability `json:"archive"`
}

type BackupArchiveAvailability struct {
	TotalBlocks          int `json:"totalBlocks"`
	ProtectedBlocks      int `json:"protectedBlocks"`
	PendingBlocks        int `json:"pendingBlocks"`
	FailedBlocks         int `json:"failedBlocks"`
	MissingArchiveBlocks int `json:"missingArchiveBlocks"`
}

type MaintenanceRunState struct {
	StartedAt    time.Time `json:"startedAt"`
	FinishedAt   time.Time `json:"finishedAt"`
	Folders      int       `json:"folders"`
	FilesScanned int       `json:"filesScanned"`
	BytesScanned int64     `json:"bytesScanned"`
	Reported     int       `json:"reported"`
	Quarantined  int       `json:"quarantined"`
	Complete     bool      `json:"complete"`
	Message      string    `json:"message,omitempty"`
}

type MaintenanceScrubRequest struct {
	FolderID string `json:"folderId,omitempty"`
}

type MaintenanceScrubResponse struct {
	StartedAt    time.Time                      `json:"startedAt"`
	FinishedAt   time.Time                      `json:"finishedAt"`
	Folders      int                            `json:"folders"`
	FilesScanned int                            `json:"filesScanned"`
	BytesScanned int64                          `json:"bytesScanned"`
	Reported     int                            `json:"reported"`
	Quarantined  int                            `json:"quarantined"`
	Complete     bool                           `json:"complete"`
	Results      []MaintenanceScrubFolderResult `json:"results"`
}

type MaintenanceScrubFolderResult struct {
	FolderID     string `json:"folderId"`
	Mode         string `json:"mode"`
	FilesScanned int    `json:"filesScanned"`
	BytesScanned int64  `json:"bytesScanned"`
	Reported     int    `json:"reported"`
	Quarantined  int    `json:"quarantined"`
	Complete     bool   `json:"complete"`
	Yielded      bool   `json:"yielded"`
	Cursor       uint64 `json:"cursor"`
}

type SnapshotRequest struct {
	Action      string `json:"action"`
	ID          string `json:"id,omitempty"`
	FolderID    string `json:"folderId,omitempty"`
	Description string `json:"description,omitempty"`
}

type SnapshotMarker struct {
	ID          string `json:"id"`
	FolderID    string `json:"folderId"`
	Cursor      uint64 `json:"cursor"`
	StateHash   string `json:"stateHash"`
	CreatedAt   string `json:"createdAt"`
	Description string `json:"description,omitempty"`
	Pinned      bool   `json:"pinned,omitempty"`
	Deprecated  bool   `json:"deprecated,omitempty"`
}

type SnapshotResponse struct {
	Markers []SnapshotMarker `json:"markers"`
}

type RestorePlanRequest struct {
	SnapshotID      string   `json:"snapshotId"`
	Paths           []string `json:"paths,omitempty"`
	DestinationRoot string   `json:"destinationRoot,omitempty"`
	AlternatePath   string   `json:"alternatePath,omitempty"`
}

type RestorePlanResponse struct {
	SnapshotID    string            `json:"snapshotId"`
	FolderID      string            `json:"folderId"`
	Destination   string            `json:"destination"`
	DryRun        bool              `json:"dryRun"`
	TotalFiles    int               `json:"totalFiles"`
	TotalBytes    int64             `json:"totalBytes"`
	MissingBlocks int               `json:"missingBlocks"`
	Files         []RestorePlanFile `json:"files"`
}

type RestorePlanFile struct {
	Path             string        `json:"path"`
	DestinationPath  string        `json:"destinationPath"`
	Size             int64         `json:"size"`
	Blocks           int           `json:"blocks"`
	ArchiveAvailable bool          `json:"archiveAvailable"`
	MissingBlocks    []block.Block `json:"missingBlocks,omitempty"`
}

type RestoreRequest struct {
	SnapshotID      string   `json:"snapshotId"`
	Paths           []string `json:"paths,omitempty"`
	DestinationRoot string   `json:"destinationRoot,omitempty"`
	AlternatePath   string   `json:"alternatePath,omitempty"`
	RevertDatabase  bool     `json:"revertDatabase,omitempty"`
}

type RestoreResponse struct {
	StartedAt      time.Time `json:"startedAt"`
	FinishedAt     time.Time `json:"finishedAt"`
	JobID          string    `json:"jobId,omitempty"`
	SnapshotID     string    `json:"snapshotId"`
	FolderID       string    `json:"folderId"`
	Destination    string    `json:"destination"`
	TotalFiles     int       `json:"totalFiles"`
	RestoredFiles  int       `json:"restoredFiles"`
	RestoredBytes  int64     `json:"restoredBytes"`
	SkippedFiles   int       `json:"skippedFiles"`
	RemainingFiles int       `json:"remainingFiles"`
}

type SnapshotRetentionRequest struct {
	KeepLast int `json:"keepLast"`
}

type SnapshotRetentionResponse struct {
	StartedAt           time.Time `json:"startedAt"`
	FinishedAt          time.Time `json:"finishedAt"`
	JobID               string    `json:"jobId,omitempty"`
	KeepLast            int       `json:"keepLast"`
	DeprecatedSnapshots []string  `json:"deprecatedSnapshots"`
	DeletedSnapshots    []string  `json:"deletedSnapshots"`
	PromotedManifests   int       `json:"promotedManifests"`
	SweepEligibleBlocks int       `json:"sweepEligibleBlocks"`
}

type BackupScrubRequest struct{}

type BackupJobsRequest struct {
	SnapshotID string `json:"snapshotId,omitempty"`
}

type BackupJobsResponse struct {
	RestoreJobs   []state.BackupRestoreJob   `json:"restoreJobs"`
	RetentionJobs []state.BackupRetentionJob `json:"retentionJobs"`
	RepairJobs    []state.BackupRepairJob    `json:"repairJobs"`
}

type PeerCommandRequest struct {
	Action   string `json:"action"`
	ID       string `json:"id"`
	Endpoint string `json:"endpoint,omitempty"`
}

type PeerCommandResponse struct {
	Action  string `json:"action"`
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

type FolderCommandRequest struct {
	Action     string    `json:"action"`
	ID         string    `json:"id"`
	Path       string    `json:"path,omitempty"`
	Mode       string    `json:"mode,omitempty"`
	SharedWith *[]string `json:"sharedWith,omitempty"`
	Ignore     *[]string `json:"ignore,omitempty"`
	Enabled    *bool     `json:"enabled,omitempty"`
	// Scope is "local" or "everywhere". Everywhere removes the folder from
	// sync on every identity engine. DeleteFiles is the only request that
	// deletes file contents, and Confirm must be the folder id.
	Scope       string `json:"scope,omitempty"`
	DeleteFiles bool   `json:"deleteFiles,omitempty"`
	Confirm     string `json:"confirm,omitempty"`
}

type FolderCommandResponse struct {
	Action  string `json:"action"`
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

type DiscoveryCommandRequest struct {
	Action            string                    `json:"action"`
	Disabled          bool                      `json:"disabled"`
	DHT               bool                      `json:"dht"`
	Local             bool                      `json:"local"`
	DHTNamespace      string                    `json:"dhtNamespace,omitempty"`
	DHTBootstrapPeers []string                  `json:"dhtBootstrapPeers,omitempty"`
	NetworkHints      config.NetworkHintsConfig `json:"networkHints,omitempty"`
}

type DiscoveryCommandResponse struct {
	Action  string `json:"action"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

type ServiceCommandRequest struct {
	Action      string `json:"action"`
	Platform    string `json:"platform"`
	ServiceName string `json:"serviceName"`
	Domain      string `json:"domain,omitempty"`
}

type ServiceCommandResponse struct {
	Action      string `json:"action"`
	Platform    string `json:"platform"`
	ServiceName string `json:"serviceName"`
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
	Handoff     string `json:"handoff,omitempty"`
}

type TransferCommandRequest struct {
	Action   string `json:"action"`
	FolderID string `json:"folderID,omitempty"`
	PeerID   string `json:"peerID,omitempty"`
}

type TransferCommandResponse struct {
	Action   string `json:"action"`
	FolderID string `json:"folderID,omitempty"`
	PeerID   string `json:"peerID,omitempty"`
	Status   string `json:"status"`
	Message  string `json:"message,omitempty"`
}

type WebGUICommandRequest struct {
	Action string `json:"action"`
}

type WebGUICommandResponse struct {
	Action      string `json:"action"`
	Status      string `json:"status"`
	Version     string `json:"version,omitempty"`
	InstallDir  string `json:"installDir,omitempty"`
	Listen      string `json:"listen,omitempty"`
	URL         string `json:"url,omitempty"`
	HTTPSListen string `json:"httpsListen,omitempty"`
	HTTPSURL    string `json:"httpsUrl,omitempty"`
	Running     bool   `json:"running,omitempty"`
	Message     string `json:"message,omitempty"`
}

type IdentityPackageRequest struct {
	GroupID         string `json:"groupId"`
	ReachableAPIURL string `json:"reachableAPIURL,omitempty"`
}

type IdentityImportRequest struct {
	Package              pairing.IdentityPackage `json:"package"`
	LocalReachableAPIURL string                  `json:"localReachableAPIURL,omitempty"`
}

// PairExchangeRequest is the daemon-to-daemon pairing offer. It carries API keys
// and is never proxied to a browser.
type PairExchangeRequest struct {
	GroupID              string       `json:"groupId"`
	BootstrapProofKey    string       `json:"bootstrapProofKey"`
	DiscoveryID          string       `json:"discoveryId"`
	NodeName             string       `json:"nodeName"`
	ReachableAPIURL      string       `json:"reachableAPIURL"`
	APICertificateSHA256 string       `json:"apiCertificateSha256"`
	APIKey               string       `json:"apiKey"`
	LinkProfile          link.Profile `json:"linkProfile,omitempty"`
}

// PairExchangeResponse returns this node's API key to the paired daemon.
type PairExchangeResponse struct {
	DiscoveryID          string       `json:"discoveryId"`
	NodeName             string       `json:"nodeName"`
	APIKey               string       `json:"apiKey"`
	APICertificateSHA256 string       `json:"apiCertificateSha256"`
	LinkProfile          link.Profile `json:"linkProfile,omitempty"`
}

type PairCodeIssueRequest struct {
	FolderID string `json:"folderId,omitempty"`
}

type PairCodeResponse struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expiresAt"`
	FolderID  string    `json:"folderId,omitempty"`
}

type PairCodeRedeemRequest struct {
	Code string `json:"code"`
}

type PairCodeRedeemResponse struct {
	Status            string         `json:"status"`
	Message           string         `json:"message,omitempty"`
	FolderID          string         `json:"folderId,omitempty"`
	RemoteDiscoveryID string         `json:"remoteDiscoveryId,omitempty"`
	DHTPeerID         string         `json:"dhtPeerId,omitempty"`
	CertificateSHA256 string         `json:"certificateSha256,omitempty"`
	Addresses         []link.Address `json:"addresses,omitempty"`
	Relays            []string       `json:"relays,omitempty"`
}

type IdentityImportResponse struct {
	Status                       string `json:"status"`
	Message                      string `json:"message,omitempty"`
	GroupID                      string `json:"groupId"`
	RemoteDiscoveryID            string `json:"remoteDiscoveryId"`
	IntroductionEncryptionLevel  int    `json:"introductionEncryptionLevel"`
	PeerPairEncryptionLevel      int    `json:"peerPairEncryptionLevel"`
	RequiresDedicatedPeerPairKey bool   `json:"requiresDedicatedPeerPairKey"`
	UsesBootstrapKeyForTraffic   bool   `json:"usesBootstrapKeyForTraffic"`
	PairID                       string `json:"pairId,omitempty"`
	KeyID                        string `json:"keyId,omitempty"`
}

type APITrustResponse struct {
	Mode                         string `json:"mode"`
	TLSEnabled                   bool   `json:"tlsEnabled"`
	TLSRequired                  bool   `json:"tlsRequired"`
	CertificateSHA256            string `json:"certificateSha256,omitempty"`
	TrustedCertificateSHA256     string `json:"trustedCertificateSha256,omitempty"`
	TrustedCertificateConfigured bool   `json:"trustedCertificateConfigured"`
	TrustedCertificateMatches    bool   `json:"trustedCertificateMatches"`
	Message                      string `json:"message,omitempty"`
}

type APITrustCommandRequest struct {
	Action string `json:"action"`
}

type APITrustCommandResponse struct {
	Action                       string `json:"action"`
	Status                       string `json:"status"`
	CertificateSHA256            string `json:"certificateSha256,omitempty"`
	TrustedCertificateConfigured bool   `json:"trustedCertificateConfigured"`
	TrustedCertificateMatches    bool   `json:"trustedCertificateMatches"`
	Message                      string `json:"message,omitempty"`
}

type ConfigUpdateRequest struct {
	NodeName        *string                   `json:"nodeName,omitempty"`
	Listen          []string                  `json:"listen,omitempty"`
	API             *ConfigAPIUpdate          `json:"api,omitempty"`
	Logging         *config.LoggingConfig     `json:"logging,omitempty"`
	Transfer        *config.TransferConfig    `json:"transfer,omitempty"`
	Backup          *config.BackupConfig      `json:"backup,omitempty"`
	Discovery       *config.DiscoveryConfig   `json:"discovery,omitempty"`
	Metadata        *config.MetadataConfig    `json:"metadata,omitempty"`
	Maintenance     *config.MaintenanceConfig `json:"maintenance,omitempty"`
	EncryptionLevel *int                      `json:"encryptionLevel,omitempty"`
	// Raw is the original JSON body. Nested objects merge by presence so a
	// logging.level patch does not drop logging.output.
	Raw json.RawMessage `json:"-"`
}

type ConfigAPIUpdate struct {
	Listen       *string                     `json:"listen,omitempty"`
	AdvertiseURL *string                     `json:"advertiseURL,omitempty"`
	Encryption   *config.APIEncryptionConfig `json:"encryption,omitempty"`
}

func rejectSecretConfigPatchFields(body []byte) error {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return fmt.Errorf("invalid config update request")
	}
	for _, field := range []string{"identity", "peers", "folders", "apiKey"} {
		if _, ok := root[field]; ok {
			return fmt.Errorf("config update cannot modify secret or identity-bearing field %q", field)
		}
	}
	if rawAPI, ok := root["api"]; ok {
		var apiPatch map[string]json.RawMessage
		if err := json.Unmarshal(rawAPI, &apiPatch); err != nil {
			return fmt.Errorf("invalid config update request")
		}
		for _, field := range []string{"key", "apiKey"} {
			if _, ok := apiPatch[field]; ok {
				return fmt.Errorf("config update cannot modify secret api.%s", field)
			}
		}
	}
	return nil
}

type ConfigUpdateResponse struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

type BackupScrubResponse struct {
	StartedAt   time.Time                  `json:"startedAt"`
	FinishedAt  time.Time                  `json:"finishedAt"`
	Archive     BackupArchiveScrubState    `json:"archive"`
	Checkpoints BackupCheckpointScrubState `json:"checkpoints"`
	RepairPlan  BackupRepairPlanState      `json:"repairPlan"`
}

type BackupArchiveScrubState struct {
	CheckedJobs     int `json:"checkedJobs"`
	ProtectedBlocks int `json:"protectedBlocks"`
	MissingBlocks   int `json:"missingBlocks"`
	CorruptBlocks   int `json:"corruptBlocks"`
	IncompleteJobs  int `json:"incompleteJobs"`
	OrphanBlocks    int `json:"orphanBlocks"`
	Issues          int `json:"issues"`
}

type BackupCheckpointScrubState struct {
	CheckedSnapshots     int `json:"checkedSnapshots"`
	AvailableCheckpoints int `json:"availableCheckpoints"`
	MissingCheckpoints   int `json:"missingCheckpoints"`
	CorruptCheckpoints   int `json:"corruptCheckpoints"`
	DegradedSnapshots    int `json:"degradedSnapshots"`
	Issues               int `json:"issues"`
}

type BackupRepairPlanState struct {
	RepairableBlocks int `json:"repairableBlocks"`
	UnresolvedBlocks int `json:"unresolvedBlocks"`
	Actions          int `json:"actions"`
	Unresolved       int `json:"unresolved"`
}

type MaintenanceScrubHandler func(context.Context, MaintenanceScrubRequest) (MaintenanceScrubResponse, error)
type SnapshotHandler func(context.Context, SnapshotRequest) (SnapshotResponse, error)
type RestorePlanHandler func(context.Context, RestorePlanRequest) (RestorePlanResponse, error)
type RestoreHandler func(context.Context, RestoreRequest) (RestoreResponse, error)
type SnapshotRetentionHandler func(context.Context, SnapshotRetentionRequest) (SnapshotRetentionResponse, error)
type BackupScrubHandler func(context.Context, BackupScrubRequest) (BackupScrubResponse, error)
type BackupJobsHandler func(context.Context, BackupJobsRequest) (BackupJobsResponse, error)
type PeerCommandHandler func(context.Context, PeerCommandRequest) (PeerCommandResponse, error)
type FolderCommandHandler func(context.Context, FolderCommandRequest) (FolderCommandResponse, error)
type DiscoveryCommandHandler func(context.Context, DiscoveryCommandRequest) (DiscoveryCommandResponse, error)
type ServiceCommandHandler func(context.Context, ServiceCommandRequest) (ServiceCommandResponse, error)
type TransferCommandHandler func(context.Context, TransferCommandRequest) (TransferCommandResponse, error)
type WebGUICommandHandler func(context.Context, WebGUICommandRequest) (WebGUICommandResponse, error)
type IdentityPackageHandler func(context.Context, IdentityPackageRequest) (pairing.IdentityPackage, error)
type IdentityImportHandler func(context.Context, IdentityImportRequest) (IdentityImportResponse, error)
type PairExchangeHandler func(context.Context, PairExchangeRequest) (PairExchangeResponse, error)
type PairCodeHandler func(context.Context, PairCodeIssueRequest) (PairCodeResponse, error)
type PairCodeRedeemHandler func(context.Context, PairCodeRedeemRequest) (PairCodeRedeemResponse, error)
type PairCodeClaimHandler func(context.Context, link.ClaimRequest) (link.ClaimResponse, error)

// PairCodeClaimCommit burns a pairing code after the claim response was written.
// A dropped connection must not call it.
type PairCodeClaimCommit func(link.ClaimRequest) error

// PairCodeRecordHandler returns the sealed pairing payload for a DHT namespace.
// The browser never calls it. Another engine uses it when the libp2p stream fails.
type PairCodeRecordHandler func(context.Context, string) ([]byte, error)
type LinkProfileHandler func(context.Context) (link.Profile, error)
type LinkProfilePushHandler func(context.Context, link.LinkPush) (link.Profile, error)
type APITrustHandler func(context.Context) (APITrustResponse, error)
type APITrustCommandHandler func(context.Context, APITrustCommandRequest) (APITrustCommandResponse, error)
type MeshSettingsHandler func(context.Context, MeshSettingsRequest) (MeshSettingsResponse, error)
type MeshSettingsCommandHandler func(context.Context, MeshSettingsCommandRequest) (MeshSettingsCommandResponse, error)
type FilesystemBrowseHandler func(context.Context, FilesystemBrowseRequest) (FilesystemBrowseResponse, error)
type ConfigReadHandler func(context.Context) (config.Config, error)

// FilesystemBrowseRequest asks the selected daemon host to enumerate one local directory for
// GUI folder pickers. The API deliberately returns directory entries only so clients do not
// mistake ordinary files for selectable sync roots.
type FilesystemBrowseRequest struct {
	Path string `json:"path"`
}

type FilesystemBrowseResponse struct {
	Path    string                  `json:"path"`
	Entries []FilesystemBrowseEntry `json:"entries"`
}

type FilesystemBrowseEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Type     string `json:"type"`
	Readable bool   `json:"readable"`
}
type ConfigUpdateHandler func(context.Context, ConfigUpdateRequest) (ConfigUpdateResponse, error)
type StopHandler func(context.Context) error

type MeshSettingsRequest struct {
	NodeID string `json:"nodeId,omitempty"`
}

type MeshSettingsResponse struct {
	Documents []state.NodeSettingsDocument `json:"documents"`
}

type MeshSettingsCommandRequest struct {
	Action         string         `json:"action"`
	TargetNodeID   string         `json:"targetNodeId"`
	OriginNodeID   string         `json:"originNodeId"`
	IdempotencyKey string         `json:"idempotencyKey"`
	SettingsPatch  map[string]any `json:"settingsPatch,omitempty"`
}

type MeshSettingsCommandResponse struct {
	Action         string `json:"action"`
	Status         string `json:"status"`
	ChangeID       string `json:"changeId"`
	TargetNodeID   string `json:"targetNodeId"`
	OriginNodeID   string `json:"originNodeId"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	Message        string `json:"message,omitempty"`
}

type FolderState struct {
	ID            string             `json:"id"`
	Path          string             `json:"path"`
	Mode          string             `json:"mode"`
	Status        string             `json:"status"`
	Enabled       bool               `json:"enabled"`
	SharedWith    []string           `json:"sharedWith,omitempty"`
	Ignore        []string           `json:"ignore,omitempty"`
	LocalBytes    int64              `json:"localBytes"`
	SyncPercent   int                `json:"syncPercent"`
	ProgressLabel string             `json:"progressLabel"`
	Index         FolderIndexState   `json:"index"`
	Sync          FolderSyncState    `json:"sync"`
	Warnings      FolderWarningState `json:"warnings"`
}

type FolderIndexState struct {
	Mode                   string `json:"mode"`
	TotalFiles             int    `json:"totalFiles"`
	VerifiedFiles          int    `json:"verifiedFiles"`
	UnknownFiles           int    `json:"unknownFiles"`
	UnverifiedSeedFiles    int    `json:"unverifiedSeedFiles"`
	KnownBlocks            int    `json:"knownBlocks"`
	BadBlocks              int    `json:"badBlocks"`
	QueuedHashJobs         int    `json:"queuedHashJobs"`
	ActiveHashJobs         int    `json:"activeHashJobs"`
	DateCorrectionsPending int    `json:"dateCorrectionsPending"`
	ProvisionalReadOnly    bool   `json:"provisionalReadOnly"`
	Scanned                bool   `json:"scanned,omitempty"`
}

type FolderSyncState struct {
	LocalCursor            uint64 `json:"localCursor"`
	LocalStateHash         string `json:"localStateHash"`
	DeferredDeletes        int    `json:"deferredDeletes"`
	ReadyDeferredDeletes   int    `json:"readyDeferredDeletes"`
	MetadataCatchupPending bool   `json:"metadataCatchupPending"`
}

type FolderWarningState struct {
	InaccessibleFiles    int             `json:"inaccessibleFiles"`
	PendingLockedApplies int             `json:"pendingLockedApplies"`
	Recent               []FolderWarning `json:"recent,omitempty"`
}

type FolderWarning struct {
	Kind    string               `json:"kind"`
	Path    string               `json:"path"`
	Message string               `json:"message"`
	Repair  *FolderRepairWarning `json:"repair,omitempty"`
}

type FolderRepairWarning struct {
	Status              string `json:"status"`
	RestoredCopyInPlace bool   `json:"restoredCopyInPlace"`
	OriginalAvailable   bool   `json:"originalAvailable"`
	QuarantinePath      string `json:"quarantinePath,omitempty"`
	UserAction          string `json:"userAction,omitempty"`
}

type PeerState struct {
	ID                           string                  `json:"id"`
	Status                       string                  `json:"status"`
	Endpoint                     string                  `json:"endpoint,omitempty"`
	Endpoints                    []string                `json:"endpoints,omitempty"`
	ConnectionPath               string                  `json:"connectionPath,omitempty"`
	InboundClass                 string                  `json:"inboundClass,omitempty"`
	ConnectionInitiator          string                  `json:"connectionInitiator,omitempty"`
	ReceiveRemainingBytes        int64                   `json:"receiveRemainingBytes,omitempty"`
	SendRemainingBytes           int64                   `json:"sendRemainingBytes,omitempty"`
	AverageReceiveBytesPerSecond int64                   `json:"averageReceiveBytesPerSecond,omitempty"`
	AverageSendBytesPerSecond    int64                   `json:"averageSendBytesPerSecond,omitempty"`
	AverageBytesPerSecond        int64                   `json:"averageBytesPerSecond"`
	PendingBytes                 int64                   `json:"pendingBytes"`
	Transfer                     PeerTransferState       `json:"transfer,omitempty"`
	Metadata                     PeerMetadataState       `json:"metadata,omitempty"`
	NetworkDiagnostics           []PeerNetworkDiagnostic `json:"networkDiagnostics,omitempty"`
}

type PeerNetworkDiagnostic struct {
	Code      string `json:"code"`
	Address   string `json:"address,omitempty"`
	RoutePath string `json:"routePath,omitempty"`
	Network   string `json:"network,omitempty"`
	Guidance  string `json:"guidance"`
}

type PeerTransferState struct {
	Configured   config.EffectiveTransferConfig `json:"configured"`
	Effective    config.EffectiveTransferConfig `json:"effective"`
	SendCause    string                         `json:"sendCause,omitempty"`
	ReceiveCause string                         `json:"receiveCause,omitempty"`
}

type PeerMetadataState struct {
	Folders []PeerFolderMetadataStatus `json:"folders,omitempty"`
}

type PeerFolderMetadataStatus struct {
	FolderID       string `json:"folderId"`
	PeerCursor     uint64 `json:"peerCursor"`
	PeerStateHash  string `json:"peerStateHash"`
	LocalCursor    uint64 `json:"localCursor"`
	LocalStateHash string `json:"localStateHash"`
	InSync         bool   `json:"inSync"`
}

type Event struct {
	Type     string         `json:"type"`
	Time     time.Time      `json:"time"`
	FolderID string         `json:"folderID,omitempty"`
	PeerID   string         `json:"peerID,omitempty"`
	Path     string         `json:"path,omitempty"`
	Message  string         `json:"message,omitempty"`
	Progress *ProgressState `json:"progress,omitempty"`
}

type LogsResponse struct {
	Entries []Event `json:"entries"`
}

// ActionableErrorsResponse is a browser-safe operational summary. It deliberately
// excludes event messages, paths, peer IDs, folder IDs, and credentials because
// those diagnostic details can contain private deployment information.
type ActionableErrorsResponse struct {
	Errors []ActionableError `json:"errors"`
}

type ActionableError struct {
	Kind   string `json:"kind"`
	Action string `json:"action"`
	Count  int    `json:"count"`
}

type ProgressState struct {
	QueuedHashJobs         int `json:"queuedHashJobs"`
	ActiveHashJobs         int `json:"activeHashJobs"`
	CompletedHashJobs      int `json:"completedHashJobs"`
	FailedHashJobs         int `json:"failedHashJobs"`
	DateCorrectionsPending int `json:"dateCorrectionsPending"`
	RepairQueuedBlocks     int `json:"repairQueuedBlocks"`
	RepairCompletedBlocks  int `json:"repairCompletedBlocks"`
	BadBlocks              int `json:"badBlocks"`
}

type Server struct {
	state                      State
	apiKey                     string
	maintenanceScrubHandler    MaintenanceScrubHandler
	snapshotHandler            SnapshotHandler
	restorePlanHandler         RestorePlanHandler
	restoreHandler             RestoreHandler
	snapshotRetentionHandler   SnapshotRetentionHandler
	backupScrubHandler         BackupScrubHandler
	backupJobsHandler          BackupJobsHandler
	peerCommandHandler         PeerCommandHandler
	folderCommandHandler       FolderCommandHandler
	discoveryCommandHandler    DiscoveryCommandHandler
	serviceCommandHandler      ServiceCommandHandler
	transferCommandHandler     TransferCommandHandler
	webGUICommandHandler       WebGUICommandHandler
	identityPackageHandler     IdentityPackageHandler
	identityImportHandler      IdentityImportHandler
	pairExchangeHandler        PairExchangeHandler
	pairCodeHandler            PairCodeHandler
	pairCodeRedeemHandler      PairCodeRedeemHandler
	pairCodeClaimHandler       PairCodeClaimHandler
	pairCodeClaimCommit        PairCodeClaimCommit
	pairCodeRecordHandler      PairCodeRecordHandler
	linkProfileHandler         LinkProfileHandler
	linkProfilePushHandler     LinkProfilePushHandler
	apiTrustHandler            APITrustHandler
	apiTrustCommandHandler     APITrustCommandHandler
	meshSettingsHandler        MeshSettingsHandler
	meshSettingsCommandHandler MeshSettingsCommandHandler
	configSyncGetHandler       ConfigSyncGetHandler
	configSyncEditHandler      ConfigSyncEditHandler
	configSyncMergeHandler     ConfigSyncMergeHandler
	onboardingHandler          OnboardingHandler
	filesystemBrowseHandler    FilesystemBrowseHandler
	configReadHandler          ConfigReadHandler
	configUpdateHandler        ConfigUpdateHandler
	stopHandler                StopHandler
	mu                         sync.RWMutex
	events                     []Event
	subscribers                map[chan Event]struct{}
}

func NewServer(state State, apiKey string) *Server {
	if state.Status == "" {
		state.Status = "starting"
	}
	return &Server{state: state, apiKey: apiKey, subscribers: map[chan Event]struct{}{}}
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", s.requireKey(s.handleStatus))
	mux.HandleFunc("/v1/logs", s.requireKey(s.handleLogs))
	mux.HandleFunc("/v1/actionable-errors", s.requireKey(s.handleActionableErrors))
	mux.HandleFunc("/v1/events", s.requireKey(s.handleEvents))
	mux.HandleFunc("/v1/folders", s.requireKey(s.handleFolders))
	mux.HandleFunc("/v1/peers", s.requireKey(s.handlePeers))
	mux.HandleFunc("/v1/transfers", s.requireKey(s.handleTransfers))
	mux.HandleFunc("/v1/maintenance/scrub", s.requireKey(s.handleMaintenanceScrub))
	mux.HandleFunc("/v1/snapshots", s.requireKey(s.handleSnapshots))
	mux.HandleFunc("/v1/restore-plans", s.requireKey(s.handleRestorePlans))
	mux.HandleFunc("/v1/restores", s.requireKey(s.handleRestores))
	mux.HandleFunc("/v1/snapshot-retention", s.requireKey(s.handleSnapshotRetention))
	mux.HandleFunc("/v1/backup/scrub", s.requireKey(s.handleBackupScrub))
	mux.HandleFunc("/v1/backup/jobs", s.requireKey(s.handleBackupJobs))
	mux.HandleFunc("/v1/peer-command", s.requireKey(s.handlePeerCommand))
	mux.HandleFunc("/v1/folder-command", s.requireKey(s.handleFolderCommand))
	mux.HandleFunc("/v1/discovery-command", s.requireKey(s.handleDiscoveryCommand))
	mux.HandleFunc("/v1/service-command", s.requireKey(s.handleServiceCommand))
	mux.HandleFunc("/v1/transfer-command", s.requireKey(s.handleTransferCommand))
	mux.HandleFunc("/v1/web-gui-command", s.requireKey(s.handleWebGUICommand))
	mux.HandleFunc("/v1/identity-package", s.requireKey(s.handleIdentityPackage))
	mux.HandleFunc("/v1/identity-import", s.requireKey(s.handleIdentityImport))
	mux.HandleFunc("/v1/schema", s.requireKey(s.handleSchema))
	mux.HandleFunc("/v1/sync-journal", s.requireSync(s.handleSyncJournal))
	mux.HandleFunc("/v1/pair-exchange", s.handlePairExchange)
	mux.HandleFunc("/v1/pair-code", s.requireKey(s.handlePairCode))
	mux.HandleFunc("/v1/pair-code/redeem", s.requireKey(s.handlePairCodeRedeem))
	mux.HandleFunc("/v1/pair-code/claim", s.handlePairCodeClaim)
	mux.HandleFunc("/v1/pair-code/record", s.handlePairCodeRecord)
	mux.HandleFunc("/v1/link-profile", s.requireKey(s.handleLinkProfile))
	mux.HandleFunc("/v1/api/trust", s.requireKey(s.handleAPITrust))
	mux.HandleFunc("/v1/api/trust-command", s.requireKey(s.handleAPITrustCommand))
	mux.HandleFunc("/v1/mesh/settings", s.requireKey(s.handleMeshSettings))
	mux.HandleFunc("/v1/mesh/settings-command", s.requireKey(s.handleMeshSettingsCommand))
	mux.HandleFunc("/v1/config-sync", s.requireKey(s.handleConfigSync))
	mux.HandleFunc("/v1/config-sync/edit", s.requireKey(s.handleConfigSyncEdit))
	mux.HandleFunc("/v1/config-sync/merge", s.requireKey(s.handleConfigSyncMerge))
	mux.HandleFunc("/v1/onboarding", s.requireKey(s.handleOnboarding))
	mux.HandleFunc("/v1/filesystem/browse", s.requireKey(s.handleFilesystemBrowse))
	mux.HandleFunc("/v1/config", s.requireKey(s.handleConfig))
	mux.HandleFunc("/v1/encryption-profiles", s.requireKey(s.handleEncryptionProfiles))
	mux.HandleFunc("/v1/stop", s.requireKey(s.handleStop))
	mux.HandleFunc("/v1/folder-index", s.requireKey(s.handleFolderIndex))
	mux.HandleFunc("/v1/folder-file", s.requireSync(s.handleFolderFile))
	mux.HandleFunc("/v1/folder-manifest", s.requireSync(s.handleFolderManifest))
	mux.HandleFunc("/v1/folder-block", s.requireSync(s.handleFolderBlock))
	mux.HandleFunc("/v1/folder-batch", s.requireKey(s.handleFolderBatch))
	mux.HandleFunc("/v1/folder-block-subhashes", s.requireSync(s.handleFolderBlockSubhashes))
	return mux
}

func (s *Server) SetMaintenanceScrubHandler(handler MaintenanceScrubHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maintenanceScrubHandler = handler
}

func (s *Server) SetSnapshotHandler(handler SnapshotHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshotHandler = handler
}

func (s *Server) SetRestorePlanHandler(handler RestorePlanHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restorePlanHandler = handler
}

func (s *Server) SetRestoreHandler(handler RestoreHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restoreHandler = handler
}

func (s *Server) SetSnapshotRetentionHandler(handler SnapshotRetentionHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshotRetentionHandler = handler
}

func (s *Server) SetBackupScrubHandler(handler BackupScrubHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backupScrubHandler = handler
}

func (s *Server) SetBackupJobsHandler(handler BackupJobsHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backupJobsHandler = handler
}

func (s *Server) SetPeerCommandHandler(handler PeerCommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peerCommandHandler = handler
}

func (s *Server) SetFolderCommandHandler(handler FolderCommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.folderCommandHandler = handler
}

func (s *Server) SetDiscoveryCommandHandler(handler DiscoveryCommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discoveryCommandHandler = handler
}

func (s *Server) SetServiceCommandHandler(handler ServiceCommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serviceCommandHandler = handler
}

func (s *Server) SetTransferCommandHandler(handler TransferCommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transferCommandHandler = handler
}

func (s *Server) SetWebGUICommandHandler(handler WebGUICommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.webGUICommandHandler = handler
}

func (s *Server) SetIdentityPackageHandler(handler IdentityPackageHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.identityPackageHandler = handler
}

func (s *Server) SetPairExchangeHandler(handler PairExchangeHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairExchangeHandler = handler
}

func (s *Server) SetPairCodeHandler(handler PairCodeHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairCodeHandler = handler
}

func (s *Server) SetPairCodeRedeemHandler(handler PairCodeRedeemHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairCodeRedeemHandler = handler
}

func (s *Server) SetPairCodeClaimHandler(handler PairCodeClaimHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairCodeClaimHandler = handler
}

func (s *Server) SetPairCodeClaimCommit(commit PairCodeClaimCommit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairCodeClaimCommit = commit
}

func (s *Server) SetPairCodeRecordHandler(handler PairCodeRecordHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairCodeRecordHandler = handler
}

func (s *Server) SetLinkProfileHandler(handler LinkProfileHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.linkProfileHandler = handler
}

func (s *Server) SetLinkProfilePushHandler(handler LinkProfilePushHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.linkProfilePushHandler = handler
}

func (s *Server) SetIdentityImportHandler(handler IdentityImportHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.identityImportHandler = handler
}

func (s *Server) SetAPITrustHandler(handler APITrustHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiTrustHandler = handler
}

func (s *Server) SetAPITrustCommandHandler(handler APITrustCommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiTrustCommandHandler = handler
}

func (s *Server) SetMeshSettingsHandler(handler MeshSettingsHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.meshSettingsHandler = handler
}

func (s *Server) SetMeshSettingsCommandHandler(handler MeshSettingsCommandHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.meshSettingsCommandHandler = handler
}

func (s *Server) SetConfigSyncGetHandler(handler ConfigSyncGetHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configSyncGetHandler = handler
}

func (s *Server) SetConfigSyncEditHandler(handler ConfigSyncEditHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configSyncEditHandler = handler
}

func (s *Server) SetOnboardingHandler(handler OnboardingHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onboardingHandler = handler
}

func (s *Server) SetConfigSyncMergeHandler(handler ConfigSyncMergeHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configSyncMergeHandler = handler
}

func (s *Server) SetFilesystemBrowseHandler(handler FilesystemBrowseHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.filesystemBrowseHandler = handler
}

func (s *Server) SetConfigReadHandler(handler ConfigReadHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configReadHandler = handler
}

func (s *Server) SetConfigUpdateHandler(handler ConfigUpdateHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configUpdateHandler = handler
}

func (s *Server) SetStopHandler(handler StopHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopHandler = handler
}

func (s *Server) Publish(event Event) {
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	s.mu.Lock()
	s.events = append(s.events, event)
	if len(s.events) > 256 {
		s.events = s.events[len(s.events)-256:]
	}
	subscribers := make([]chan Event, 0, len(s.subscribers))
	for ch := range s.subscribers {
		subscribers = append(subscribers, ch)
	}
	s.mu.Unlock()
	for _, ch := range subscribers {
		select {
		case ch <- event:
		default:
		}
	}
}

func (s *Server) UpdateState(state State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state.WebGUI.LastUpdateCheck.IsZero() && state.WebGUI.Version == "" && state.WebGUI.LastUpdateResult == "" {
		state.WebGUI = s.state.WebGUI
	}
	s.state = state
}

// SetWebGUIState records the latest web GUI version and update check without
// replacing the rest of the status snapshot.
func (s *Server) SetWebGUIState(state WebGUIState) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.WebGUI = state
	s.mu.Unlock()
}

// SetAdvertiseURL publishes a reachability result without replacing the rest of the status snapshot.
func (s *Server) SetAdvertiseURL(url string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.AdvertiseURL = url
	s.mu.Unlock()
}

func (s *Server) CurrentState() State {
	return s.snapshotState()
}

func (s *Server) requireKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.apiKey == "" || r.Header.Get("X-FSE-API-Key") != s.apiKey {
			http.Error(w, "missing or invalid API key", http.StatusUnauthorized)
			return
		}
		advertise.NoteGUIRequest(r.Host, r.Header.Get(advertise.GUIHostHeader))
		next(w, r)
	}
}

type syncCallerKey struct{}

type syncCaller struct {
	peer config.PeerConfig
	role access.Role
}

// requireSync accepts the engine API key or a paired peer's sync secret.
// The engine key is the local owner. A peer secret is identity or share-only,
// and share-only callers cannot read a folder that was not explicitly shared.
func (s *Server) requireSync(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-FSE-API-Key")
		if key == "" {
			http.Error(w, "missing or invalid API key", http.StatusUnauthorized)
			return
		}
		if s.apiKey != "" && key == s.apiKey {
			advertise.NoteGUIRequest(r.Host, r.Header.Get(advertise.GUIHostHeader))
			next(w, r)
			return
		}
		peer, role, ok := s.peerForSecret(key)
		if !ok {
			http.Error(w, "missing or invalid API key", http.StatusUnauthorized)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), syncCallerKey{}, syncCaller{peer: peer, role: role})))
	}
}

func (s *Server) peerForSecret(secret string) (config.PeerConfig, access.Role, bool) {
	state := s.snapshotState()
	if strings.TrimSpace(state.ConfigPath) == "" {
		return config.PeerConfig{}, "", false
	}
	cfg, err := config.LoadFile(state.ConfigPath)
	if err != nil {
		return config.PeerConfig{}, "", false
	}
	groups := access.EnabledGroupIDs(cfg)
	for _, peer := range cfg.Peers {
		if peer.PeerSecret == "" || peer.PeerSecret != secret {
			continue
		}
		return peer, access.RoleFor(groups, peer.IdentityGroupID), true
	}
	return config.PeerConfig{}, "", false
}

func (s *Server) allowSyncFolder(w http.ResponseWriter, r *http.Request, folderID string) bool {
	caller, ok := r.Context().Value(syncCallerKey{}).(syncCaller)
	if !ok {
		return true
	}
	state := s.snapshotState()
	cfg, err := config.LoadFile(state.ConfigPath)
	if err != nil {
		http.Error(w, "folder is not shared", http.StatusForbidden)
		return false
	}
	var shared []string
	found := false
	for _, folder := range cfg.Folders {
		if folder.ID == folderID {
			shared = folder.SharedWith
			found = true
			break
		}
	}
	if !found || !access.MaySyncFolder(caller.role, shared, caller.peer.ID) {
		http.Error(w, "folder is not shared", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	state := withNATStatus(s.snapshotState())
	if cfg, err := config.LoadFile(state.ConfigPath); err == nil && cfg.API.AdvertisePinned && strings.TrimSpace(cfg.API.AdvertiseURL) != "" {
		state.AdvertiseURL = cfg.API.AdvertiseURL
	}
	writeJSON(w, state)
}

func withNATStatus(state State) State {
	natType, mapped := advertise.ReportedNAT()
	state.NATType = natType
	state.STUNMappedAddress = mapped
	state.InboundClass = string(nat.LocalClass())
	state.InboundTransports = nat.LocalTransports()
	return state
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			http.Error(w, "invalid log limit", http.StatusBadRequest)
			return
		}
		if parsed < limit {
			limit = parsed
		}
	}
	s.mu.RLock()
	entries := append([]Event(nil), s.events...)
	s.mu.RUnlock()
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	writeJSON(w, LogsResponse{Entries: entries})
}

func (s *Server) handleActionableErrors(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	events := append([]Event(nil), s.events...)
	s.mu.RUnlock()

	errors := make([]ActionableError, 0)
	indexes := map[string]int{}
	for _, event := range events {
		kind, action, ok := actionableErrorSummary(event.Type)
		if !ok {
			continue
		}
		if index, exists := indexes[kind]; exists {
			errors[index].Count++
			continue
		}
		indexes[kind] = len(errors)
		errors = append(errors, ActionableError{Kind: kind, Action: action, Count: 1})
	}
	writeJSON(w, ActionableErrorsResponse{Errors: errors})
}

func actionableErrorSummary(eventType string) (kind, action string, ok bool) {
	switch eventType {
	case "sync.error":
		return "sync", "Review the daemon logs and folder access on the server.", true
	case "peer.sync.error":
		return "peer_sync", "Check peer reachability and the peer configuration on the server.", true
	case "watch.error", "folder.warning":
		return "folder", "Review folder access and pending-write warnings on the server.", true
	case "discovery.error":
		return "discovery", "Review discovery settings and network reachability on the server.", true
	case "metadata.catchup.error":
		return "metadata", "Review metadata synchronization and peer availability on the server.", true
	case "webgui.startup.failed":
		return "web_gui", "Review the optional web GUI delivery and listener configuration on the server.", true
	default:
		return "", "", false
	}
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request) {
	state := s.snapshotState()
	writeJSON(w, foldersVisibleToGUI(state))
}

// emptyStateHash is SHA-256 of an empty metadata summary. foldershare journals
// replace it when the metadata store has not indexed the folder.
const emptyStateHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// foldersVisibleToGUI lists the folders stored in config without waiting for
// hot reload. The daemon adopts config only after a quiet period, which is
// too late for the folder row the GUI shows as soon as an add is accepted.
// Runtime progress stays attached to folders the daemon has already adopted.
// peerHasFilesWeLack is true when a connected peer's folder hash is a real
// content hash that this engine does not have yet. An empty hash on both
// sides is not a missing-file signal.
func peerHasFilesWeLack(state State, folderID, localHash string) bool {
	local := foldershare.CanonicalStateHash(localHash)
	for _, peer := range state.PeersState {
		if peer.Status != "connected" {
			continue
		}
		folder, found := peerFolderMetadata(state, peer, folderID)
		if !found {
			continue
		}
		remote := foldershare.CanonicalStateHash(folder.PeerStateHash)
		if remote == foldershare.EmptyContentHash {
			continue
		}
		if remote != local {
			return true
		}
	}
	return false
}

func folderLocalHash(state State, folderID, localHash string) string {
	if hash := foldershare.JournalHash(state.ConfigPath, folderID); hash != "" {
		return hash
	}
	return localHash
}

func peerFolderMetadata(state State, peer PeerState, folderID string) (PeerFolderMetadataStatus, bool) {
	for _, folder := range peer.Metadata.Folders {
		if folder.FolderID != folderID {
			continue
		}
		if strings.TrimSpace(state.ConfigPath) != "" {
			return fillPeerFolderMetadata(state.ConfigPath, peer.ID, folder), true
		}
		folder.InSync = folder.PeerStateHash != "" && foldershare.StateHashesMatch(folder.PeerStateHash, folder.LocalStateHash)
		return folder, true
	}
	if strings.TrimSpace(state.ConfigPath) == "" {
		return PeerFolderMetadataStatus{}, false
	}
	return fillPeerFolderMetadata(state.ConfigPath, peer.ID, PeerFolderMetadataStatus{FolderID: folderID}), true
}

func folderOutOfSyncWithPeers(state State, folderID string, current FolderState) bool {
	localHash := folderLocalHash(state, folderID, current.Sync.LocalStateHash)
	if peerHasFilesWeLack(state, folderID, localHash) {
		return true
	}
	localHash = foldershare.CanonicalStateHash(localHash)
	localFiles := current.Index.TotalFiles
	for _, peer := range state.PeersState {
		if peer.Status != "connected" && peer.Status != "configured" {
			continue
		}
		folder, found := peerFolderMetadata(state, peer, folderID)
		if !found {
			if localFiles > 0 && peer.Status == "connected" {
				return true
			}
			continue
		}
		if folder.PeerStateHash == "" {
			if localFiles > 0 && peer.Status == "connected" {
				return true
			}
			continue
		}
		if !folder.InSync {
			return true
		}
		if foldershare.CanonicalStateHash(folder.PeerStateHash) != localHash {
			return true
		}
	}
	return false
}

func folderLocallyComplete(current FolderState) bool {
	if current.ProgressLabel == "Scanning" || current.ProgressLabel == "Paused" || current.ProgressLabel == "Not scanned" {
		return false
	}
	if current.Index.UnknownFiles > 0 || current.Index.UnverifiedSeedFiles > 0 || current.Index.QueuedHashJobs > 0 || current.Index.ActiveHashJobs > 0 {
		return false
	}
	if current.Sync.MetadataCatchupPending || current.Sync.DeferredDeletes > 0 {
		return false
	}
	if current.Index.TotalFiles == 0 && current.LocalBytes == 0 {
		return current.Index.Scanned
	}
	return current.Index.TotalFiles > 0 && current.Index.VerifiedFiles == current.Index.TotalFiles
}

func folderTransferActive(state State) bool {
	for _, peer := range state.PeersState {
		if transferprogress.Get(peer.ID).Active {
			return true
		}
	}
	return false
}

func foldersVisibleToGUI(state State) []FolderState {
	if strings.TrimSpace(state.ConfigPath) == "" {
		return state.FoldersState
	}
	cfg, err := config.LoadFile(state.ConfigPath)
	if err != nil {
		return state.FoldersState
	}
	adopted := make(map[string]FolderState, len(state.FoldersState))
	for _, folder := range state.FoldersState {
		adopted[folder.ID] = folder
	}
	visible := make([]FolderState, 0, len(cfg.Folders))
	for _, folder := range cfg.Folders {
		current, ok := adopted[folder.ID]
		if !ok {
			current = FolderState{ID: folder.ID}
		}
		current.ID = folder.ID
		current.Path = folder.Path
		current.Mode = string(folder.Mode)
		current.Enabled = folder.SharingEnabled()
		current.SharedWith = append([]string(nil), folder.SharedWith...)
		current.Ignore = append([]string(nil), folder.Ignore...)
		if current.Index.VerifiedFiles == 0 && current.Index.KnownBlocks == 0 {
			if live, verified, blocks, bytes, hash, ok := foldershare.JournalIndex(state.ConfigPath, folder.ID); ok {
				current.Index.TotalFiles = live
				current.Index.VerifiedFiles = verified
				current.Index.KnownBlocks = blocks
				if current.Index.Mode == "" {
					current.Index.Mode = "verified"
				}
				current.LocalBytes = bytes
				current.Sync.LocalStateHash = hash
				if live > 0 && verified == live {
					current.ProgressLabel = "Up to date"
					current.SyncPercent = 100
				} else if live > 0 {
					current.ProgressLabel = "Syncing"
				}
			}
			if foldershare.JournalScanned(state.ConfigPath, folder.ID) {
				current.Index.Scanned = true
				if current.Index.TotalFiles == 0 && current.LocalBytes == 0 && current.Enabled && !foldershare.DirectoryHasFiles(folder.Path) {
					current.ProgressLabel = "Up to date"
					current.SyncPercent = 100
				}
			}
			if foldershare.DirectoryHasFiles(folder.Path) && current.Index.TotalFiles == 0 {
				current.ProgressLabel = "Scanning"
				current.SyncPercent = 0
				// One request is enough. Polling /v1/folders must not queue
				// another full hash of every folder on each refresh.
				if !foldershare.JournalScanned(state.ConfigPath, folder.ID) {
					foldershare.RequestFullScan(folder.ID)
				}
			}
		}
		outOfSync := folderOutOfSyncWithPeers(state, folder.ID, current)
		if outOfSync && current.ProgressLabel == "Up to date" {
			current.ProgressLabel = "Syncing"
			current.SyncPercent = 0
		} else if current.Enabled && !outOfSync && folderLocallyComplete(current) && current.ProgressLabel != "Scanning" && !folderTransferActive(state) {
			current.ProgressLabel = "Up to date"
			current.SyncPercent = 100
		}
		if !current.Enabled {
			current.Status = "paused"
			current.ProgressLabel = "Paused"
			current.SyncPercent = 0
		} else if targets := foldershare.TargetCount(cfg, state.ConfigPath, folder); targets == 0 && (current.Status == "" || current.Status == "configured" || current.Status == "not shared") {
			current.Status = "not shared"
		} else if targets > 0 {
			if current.ProgressLabel == "Up to date" {
				current.Status = "idle"
			} else {
				current.Status = "syncing"
			}
		} else if !ok || current.Status == "" || current.Status == "paused" {
			current.Status = "configured"
			if current.ProgressLabel == "Paused" {
				current.ProgressLabel = ""
			}
		}
		visible = append(visible, current)
	}
	localIDs := map[string]struct{}{}
	for _, folder := range cfg.Folders {
		localIDs[folder.ID] = struct{}{}
	}
	for _, extra := range configsync.AvailableFolders(state.ConfigPath, localIDs) {
		visible = append(visible, FolderState{
			ID:            extra.ID,
			Mode:          extra.Mode,
			Status:        "available",
			Enabled:       true,
			ProgressLabel: "available on identity, not added here",
		})
	}
	return visible
}

func (s *Server) handlePeers(w http.ResponseWriter, r *http.Request) {
	state := s.snapshotState()
	writeJSON(w, peersVisibleToGUI(state))
}

// peersVisibleToGUI lists configured peers only. DHT discoveries, this node's
// own id, and peers removed from config stay out of the GUI list. A path is
// shown only while the last dial is still the active one.
func peersVisibleToGUI(state State) []PeerState {
	live := map[string]PeerState{}
	for _, peer := range livePeerStates(state.PeersState) {
		live[peer.ID] = peer
	}
	self := map[string]struct{}{}
	if id := strings.TrimSpace(state.IdentityPublicKey); id != "" {
		self[id] = struct{}{}
	}
	if id := strings.TrimSpace(state.NodeName); id != "" {
		self[id] = struct{}{}
	}
	if path := strings.TrimSpace(state.ConfigPath); path != "" {
		if cfg, err := config.LoadFile(path); err == nil {
			out := make([]PeerState, 0, len(cfg.Peers))
			groups := access.EnabledGroupIDs(cfg)
			for _, peer := range cfg.Peers {
				if _, ok := self[peer.ID]; ok {
					continue
				}
				if peer.DHTPeerID == "" {
					if match, ok := configsync.MatchIdentityPeer(path, groups, peer.ID, peer.IdentityPublicKey, peer.DHTPeerID); ok {
						peer.DHTPeerID = match.DHTPeerID
					}
				}
				current := live[peer.ID]
				current.ID = peer.ID
				if current.Status == "" || current.Status == "discovered" {
					current.Status = "configured"
				}
				if strings.HasPrefix(current.Endpoint, "discovered") || foreignPrivateEndpoint(current.Endpoint) {
					current.Endpoint = ""
					current.Endpoints = nil
				}
				if current.Endpoint == "" {
					for _, endpoint := range peer.Endpoints {
						address := strings.TrimSpace(endpoint.Address)
						if address == "" || strings.Contains(address, "p2p-circuit") || foreignPrivateEndpoint(address) {
							continue
						}
						current.Endpoint = address
						break
					}
				}
				if remote := link.SessionRemote(peer.ID, peer.DHTPeerID); remote != "" && (link.HasSession(peer.ID) || link.HasSession(peer.DHTPeerID)) {
					current.Endpoint = remote
				}
				current.InboundClass = string(nat.PeerClass(peer.DHTPeerID))
				if current.InboundClass == "" || current.InboundClass == string(nat.ClassUnknown) {
					current.InboundClass = string(nat.PeerClass(peer.ID))
				}
				if current.InboundClass == string(nat.ClassUnknown) {
					current.InboundClass = ""
				}
				current.ConnectionInitiator = link.SessionInitiator(peer.ID, peer.DHTPeerID)
				connPath := reportedConnectionPath(activeConnectionPath(peer.ID, peer.DHTPeerID), current.Endpoint)
				if link.HasSession(peer.ID) || link.HasSession(peer.DHTPeerID) {
					current.Status = "connected"
					if connPath == "" {
						if remote := link.SessionRemote(peer.ID, peer.DHTPeerID); remote != "" {
							classified := nat.Classify(remote)
							if classified == "" {
								classified = nat.PathDirect
							}
							connPath = string(classified)
							nat.DefaultPaths.Observe(peer.ID, remote, classified)
							if peer.DHTPeerID != "" {
								nat.DefaultPaths.Observe(peer.DHTPeerID, remote, classified)
							}
						}
					}
					current.ConnectionPath = connPath
				} else {
					if link.MarkedOffline(peer.ID) || link.MarkedOffline(peer.DHTPeerID) {
						current.Status = "offline"
					} else {
						current.Status = "configured"
					}
					if connPath == string(nat.PathLimitedRelay) {
						current.ConnectionPath = connPath
					} else {
						current.ConnectionPath = ""
					}
				}
				overlayJournalHashes(&current, cfg, path)
				out = append(out, annotateLimitedRelay(current))
			}
			return out
		}
	}
	out := make([]PeerState, 0, len(live))
	for _, peer := range livePeerStates(state.PeersState) {
		if peer.Status == "discovered" || strings.HasPrefix(peer.Endpoint, "discovered") {
			continue
		}
		if _, ok := self[peer.ID]; ok {
			continue
		}
		path := reportedConnectionPath(activeConnectionPath(peer.ID), peer.Endpoint)
		if peer.Status == "configured" || peer.Status == "" {
			if path == string(nat.PathLimitedRelay) {
				peer.ConnectionPath = path
			} else {
				peer.ConnectionPath = ""
			}
		} else {
			peer.ConnectionPath = path
		}
		out = append(out, annotateLimitedRelay(peer))
	}
	return out
}

func overlayJournalHashes(peer *PeerState, cfg config.Config, configPath string) {
	if peer == nil || strings.TrimSpace(configPath) == "" {
		return
	}
	seen := map[string]struct{}{}
	for i, folder := range peer.Metadata.Folders {
		seen[folder.FolderID] = struct{}{}
		peer.Metadata.Folders[i] = fillPeerFolderMetadata(configPath, peer.ID, folder)
	}
	for _, folder := range cfg.Folders {
		if folder.ID == "" {
			continue
		}
		if _, ok := seen[folder.ID]; ok {
			continue
		}
		peer.Metadata.Folders = append(peer.Metadata.Folders, fillPeerFolderMetadata(configPath, peer.ID, PeerFolderMetadataStatus{
			FolderID: folder.ID,
		}))
	}
}

func fillPeerFolderMetadata(configPath, peerID string, folder PeerFolderMetadataStatus) PeerFolderMetadataStatus {
	hash := foldershare.JournalHash(configPath, folder.FolderID)
	if hash != "" {
		folder.LocalStateHash = hash
	}
	if cursor := foldershare.JournalCursor(configPath, folder.FolderID); cursor > folder.LocalCursor {
		folder.LocalCursor = cursor
	}
	if cursor := foldershare.RecordedPeerCursor(configPath, folder.FolderID, peerID); cursor > folder.PeerCursor {
		folder.PeerCursor = cursor
	}
	folder.LocalStateHash = foldershare.CanonicalStateHash(folder.LocalStateHash)
	peerHashMissing := folder.PeerStateHash == "" || (foldershare.CanonicalStateHash(folder.PeerStateHash) == foldershare.EmptyContentHash && folder.LocalStateHash != foldershare.EmptyContentHash)
	if peerHashMissing && folder.PeerCursor > 0 && folder.LocalCursor > 0 && folder.PeerCursor >= folder.LocalCursor {
		folder.PeerStateHash = folder.LocalStateHash
	}
	if folder.PeerStateHash != "" {
		folder.PeerStateHash = foldershare.CanonicalStateHash(folder.PeerStateHash)
	}
	folder.InSync = folder.PeerStateHash != "" && foldershare.StateHashesMatch(folder.PeerStateHash, folder.LocalStateHash)
	return folder
}

func foreignPrivateEndpoint(address string) bool {
	host := strings.TrimSpace(address)
	host = strings.TrimPrefix(host, "manual:")
	if strings.Contains(host, "://") {
		parsed, err := url.Parse(host)
		if err != nil {
			return false
		}
		host = parsed.Hostname()
	}
	return advertise.ForeignPrivateHost(host)
}

func reportedConnectionPath(path, endpoint string) string {
	if strings.Contains(endpoint, "p2p-circuit") && (path == "" || path == string(nat.PathDirect)) {
		return ""
	}
	return path
}

func activeConnectionPath(ids ...string) string {
	for _, id := range ids {
		if obs, ok := nat.DefaultPaths.Active(strings.TrimSpace(id)); ok {
			return string(obs.Path)
		}
	}
	return ""
}

func annotateLimitedRelay(peer PeerState) PeerState {
	if peer.ConnectionPath != string(nat.PathLimitedRelay) {
		return peer
	}
	for _, diagnostic := range peer.NetworkDiagnostics {
		if diagnostic.Code == "limited-relay" {
			return peer
		}
	}
	peer.NetworkDiagnostics = append(append([]PeerNetworkDiagnostic(nil), peer.NetworkDiagnostics...), PeerNetworkDiagnostic{
		Code:      "limited-relay",
		RoutePath: "limited-relay",
		Guidance:  "Only a limited relay is reachable. Pairing and journal checks can use it. File transfer needs a direct path or an unlimited relay.",
	})
	return peer
}

// livePeerStates overlays the path and receive progress recorded by the last
// successful dial. The status snapshot is rebuilt on config reload, which is
// too late for a transfer that is already moving.
func livePeerStates(peers []PeerState) []PeerState {
	if len(peers) == 0 {
		return peers
	}
	out := append([]PeerState(nil), peers...)
	for i := range out {
		if out[i].Status == "discovered" || strings.HasPrefix(out[i].Endpoint, "discovered") {
			continue
		}
		if obs, ok := nat.DefaultPaths.Active(out[i].ID); ok {
			out[i].ConnectionPath = string(obs.Path)
		}
		out[i] = annotateLimitedRelay(out[i])
		progress := transferprogress.Get(out[i].ID)
		out[i].ReceiveRemainingBytes = progress.RemainingBytes
		out[i].AverageReceiveBytesPerSecond = progress.BytesPerSecond
	}
	return out
}

func (s *Server) handleMaintenanceScrub(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.maintenanceScrubHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "maintenance scrub trigger is not configured", http.StatusServiceUnavailable)
		return
	}
	var req MaintenanceScrubRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid maintenance scrub request", http.StatusBadRequest)
			return
		}
	}
	started := time.Now().UTC()
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.StartedAt.IsZero() {
		response.StartedAt = started
	}
	if response.FinishedAt.IsZero() {
		response.FinishedAt = time.Now().UTC()
	}
	response.recalculateSummary()
	s.updateMaintenanceScrubState(response)
	writeJSON(w, response)
}

func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.snapshotHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "snapshot handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req SnapshotRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid snapshot request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handleRestorePlans(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.restorePlanHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "restore plan handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req RestorePlanRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid restore plan request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handleRestores(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.restoreHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "restore handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req RestoreRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid restore request", http.StatusBadRequest)
			return
		}
	}
	if req.RevertDatabase {
		http.Error(w, "database reversion requires a dedicated rollback flow; ordinary snapshot restore only writes verified files", http.StatusBadRequest)
		return
	}
	started := time.Now().UTC()
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.StartedAt.IsZero() {
		response.StartedAt = started
	}
	if response.FinishedAt.IsZero() {
		response.FinishedAt = time.Now().UTC()
	}
	s.updateRestoreState(response)
	writeJSON(w, response)
}

func (s *Server) handleSnapshotRetention(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.snapshotRetentionHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "snapshot retention handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req SnapshotRetentionRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid snapshot retention request", http.StatusBadRequest)
			return
		}
	}
	if req.KeepLast < 1 {
		http.Error(w, "keepLast must be at least 1", http.StatusBadRequest)
		return
	}
	started := time.Now().UTC()
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.StartedAt.IsZero() {
		response.StartedAt = started
	}
	if response.FinishedAt.IsZero() {
		response.FinishedAt = time.Now().UTC()
	}
	s.publishSnapshotRetentionFinished(response)
	writeJSON(w, response)
}

func (s *Server) handleBackupScrub(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.backupScrubHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "backup scrub trigger is not configured", http.StatusServiceUnavailable)
		return
	}
	started := time.Now().UTC()
	response, err := handler(r.Context(), BackupScrubRequest{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.StartedAt.IsZero() {
		response.StartedAt = started
	}
	if response.FinishedAt.IsZero() {
		response.FinishedAt = time.Now().UTC()
	}
	s.updateBackupScrubState(response)
	writeJSON(w, response)
}

func (s *Server) handleBackupJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.backupJobsHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "backup jobs handler is not configured", http.StatusServiceUnavailable)
		return
	}
	response, err := handler(r.Context(), BackupJobsRequest{SnapshotID: r.URL.Query().Get("snapshotId")})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handlePeerCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.peerCommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "peer command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req PeerCommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid peer command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Status == "" {
		response.Status = "accepted"
	}
	s.Publish(Event{Type: "peer.command.finished", PeerID: response.ID, Message: fmt.Sprintf("peer command %s finished for %s", response.Action, response.ID)})
	writeJSON(w, response)
}

func (s *Server) handleFolderCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.folderCommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "folder command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req FolderCommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid folder command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Status == "" {
		response.Status = "accepted"
	}
	s.Publish(Event{Type: "folder.command.finished", FolderID: response.ID, Message: fmt.Sprintf("folder command %s finished for %s", response.Action, response.ID)})
	writeJSON(w, response)
}

func (s *Server) handleDiscoveryCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.discoveryCommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "discovery command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req DiscoveryCommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid discovery command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Status == "" {
		response.Status = "accepted"
	}
	s.Publish(Event{Type: "discovery.command.finished", Message: fmt.Sprintf("discovery command %s finished", response.Action)})
	writeJSON(w, response)
}

func (s *Server) handleServiceCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.serviceCommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "service command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req ServiceCommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid service command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Status == "" {
		response.Status = "accepted"
	}
	s.Publish(Event{Type: "service.command.finished", Message: fmt.Sprintf("service command %s finished for %s", response.Action, response.ServiceName)})
	writeJSON(w, response)
}

func (s *Server) handleTransferCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.transferCommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "transfer command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req TransferCommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid transfer command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Status == "" {
		response.Status = "accepted"
	}
	s.Publish(Event{Type: "transfer.command.finished", FolderID: response.FolderID, PeerID: response.PeerID, Message: fmt.Sprintf("transfer command %s finished", response.Action)})
	writeJSON(w, response)
}

func (s *Server) handleWebGUICommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.webGUICommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "web GUI command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req WebGUICommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid web GUI command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Status == "" {
		response.Status = "accepted"
	}
	s.Publish(Event{Type: "webgui.command.finished", Message: fmt.Sprintf("web GUI command %s finished", response.Action)})
	writeJSON(w, response)
}

func (s *Server) handleIdentityPackage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.identityPackageHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "identity package handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req IdentityPackageRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid identity package request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.Publish(Event{Type: "identity.package.generated", Message: fmt.Sprintf("identity package generated for group %s", response.GroupID)})
	writeJSON(w, response)
}

func (s *Server) handleIdentityImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.identityImportHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "identity import handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req IdentityImportRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid identity import request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.Publish(Event{Type: "identity.package.imported", Message: fmt.Sprintf("identity package import accepted for group %s remote %s", response.GroupID, response.RemoteDiscoveryID)})
	writeJSON(w, response)
}

func (s *Server) handleSchema(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, map[string]int{"engineSchemaVersion": schemaversion.Engine})
}

func (s *Server) handleSyncJournal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	folderID := strings.TrimSpace(r.URL.Query().Get("folder"))
	if folderID == "" {
		http.Error(w, "folder is required", http.StatusBadRequest)
		return
	}
	if !s.allowSyncFolder(w, r, folderID) {
		return
	}
	state := s.snapshotState()
	after, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("afterCursor")), 10, 64)
	entries, cursor, delta, err := foldershare.JournalDelta(state.ConfigPath, folderID, after)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if entries == nil {
		entries = []foldershare.Entry{}
	}
	writeJSON(w, map[string]any{"folder": folderID, "entries": entries, "cursor": cursor, "delta": delta, "hash": foldershare.JournalHash(state.ConfigPath, folderID)})
}

func (s *Server) handlePairExchange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.pairExchangeHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "pair exchange handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req PairExchangeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid pair exchange request", http.StatusBadRequest)
		return
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handlePairCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.pairCodeHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "pairing code handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req PairCodeIssueRequest
	if r.Body != nil {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "invalid pairing code request", http.StatusBadRequest)
			return
		}
		if len(bytes.TrimSpace(body)) > 0 {
			if err := json.Unmarshal(body, &req); err != nil {
				http.Error(w, "invalid pairing code request", http.StatusBadRequest)
				return
			}
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handlePairCodeRedeem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.pairCodeRedeemHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "pairing code redeem handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req PairCodeRedeemRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid pairing code request", http.StatusBadRequest)
		return
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handlePairCodeClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.pairCodeClaimHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "pairing code claim handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req link.ClaimRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid pairing claim", http.StatusBadRequest)
		return
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		status := http.StatusUnauthorized
		if strings.Contains(err.Error(), "already used") || strings.Contains(err.Error(), "expired") {
			status = http.StatusGone
		}
		if strings.Contains(err.Error(), "reserved") {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	if err := writeJSONResult(w, response); err != nil {
		// The bytes did not leave. The reservation stays with this redeemer.
		return
	}
	s.mu.RLock()
	commit := s.pairCodeClaimCommit
	s.mu.RUnlock()
	if commit != nil {
		// The response is already on the wire. A duplicate delivery from the
		// same key can lose the burn race; the code is still single-use.
		_ = commit(req)
	}
}

func (s *Server) handlePairCodeRecord(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	namespace := strings.TrimSpace(r.URL.Query().Get("namespace"))
	if !strings.HasPrefix(namespace, link.CodeNamespacePrefix) || strings.Contains(namespace, "..") {
		http.Error(w, "pairing code was not found", http.StatusNotFound)
		return
	}
	s.mu.RLock()
	handler := s.pairCodeRecordHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "pairing code was not found", http.StatusNotFound)
		return
	}
	payload, err := handler(r.Context(), namespace)
	if err != nil || len(payload) == 0 {
		http.Error(w, "pairing code was not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func (s *Server) handleLinkProfile(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.RLock()
		handler := s.linkProfileHandler
		s.mu.RUnlock()
		if handler == nil {
			http.Error(w, "link profile handler is not configured", http.StatusServiceUnavailable)
			return
		}
		response, err := handler(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, response)
	case http.MethodPost:
		s.mu.RLock()
		handler := s.linkProfilePushHandler
		s.mu.RUnlock()
		if handler == nil {
			http.Error(w, "link profile handler is not configured", http.StatusServiceUnavailable)
			return
		}
		var req link.LinkPush
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, "invalid link profile", http.StatusBadRequest)
			return
		}
		response, err := handler(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		writeJSON(w, response)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAPITrust(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.apiTrustHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "api trust handler is not configured", http.StatusServiceUnavailable)
		return
	}
	response, err := handler(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handleAPITrustCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.apiTrustCommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "api trust command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req APITrustCommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid api trust command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Action == "" {
		response.Action = req.Action
	}
	if response.Status == "" {
		response.Status = "accepted"
	}
	s.Publish(Event{Type: "api.trust.pinned", Message: "api trust command accepted"})
	writeJSON(w, response)
}

func (s *Server) handleMeshSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.meshSettingsHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "mesh settings handler is not configured", http.StatusServiceUnavailable)
		return
	}
	response, err := handler(r.Context(), MeshSettingsRequest{NodeID: r.URL.Query().Get("nodeId")})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, response)
}

func (s *Server) handleMeshSettingsCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.meshSettingsCommandHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "mesh settings command handler is not configured", http.StatusServiceUnavailable)
		return
	}
	var req MeshSettingsCommandRequest
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil && err != io.EOF {
			http.Error(w, "invalid mesh settings command request", http.StatusBadRequest)
			return
		}
	}
	response, err := handler(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if response.Status == "" {
		response.Status = "queued"
	}
	if response.Action == "" {
		response.Action = req.Action
	}
	s.Publish(Event{Type: "mesh.settings.command.queued", Message: fmt.Sprintf("mesh settings command %s queued for %s", response.Action, response.TargetNodeID)})
	writeJSON(w, response)
}

func (s *Server) handleFilesystemBrowse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.filesystemBrowseHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "filesystem browse handler is not configured", http.StatusServiceUnavailable)
		return
	}
	response, err := handler(r.Context(), FilesystemBrowseRequest{Path: r.URL.Query().Get("path")})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	response.Entries = directoryBrowseEntriesOnly(response.Entries)
	writeJSON(w, response)
}

func directoryBrowseEntriesOnly(entries []FilesystemBrowseEntry) []FilesystemBrowseEntry {
	filtered := make([]FilesystemBrowseEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Type == "directory" {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func BrowseLocalFilesystem(ctx context.Context, req FilesystemBrowseRequest) (FilesystemBrowseResponse, error) {
	path := strings.TrimSpace(req.Path)
	if path == "" {
		var err error
		path, err = os.UserHomeDir()
		if err != nil || path == "" {
			path = "."
		}
	}
	cleaned, err := filepath.Abs(path)
	if err != nil {
		return FilesystemBrowseResponse{}, err
	}
	entries, err := os.ReadDir(cleaned)
	if err != nil {
		return FilesystemBrowseResponse{}, err
	}
	response := FilesystemBrowseResponse{Path: cleaned, Entries: []FilesystemBrowseEntry{}}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return FilesystemBrowseResponse{}, ctx.Err()
		}
		if !entry.IsDir() {
			continue
		}
		entryPath := filepath.Join(cleaned, entry.Name())
		readable := true
		if _, err := os.ReadDir(entryPath); err != nil {
			readable = false
		}
		response.Entries = append(response.Entries, FilesystemBrowseEntry{Name: entry.Name(), Path: entryPath, Type: "directory", Readable: readable})
	}
	return response, nil
}

func (s *Server) handleEncryptionProfiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	profiles := peeridentity.EncryptionProfiles()
	type profileJSON struct {
		Level             int    `json:"level"`
		Name              string `json:"name"`
		Description       string `json:"description"`
		Explanation       string `json:"explanation"`
		Plaintext         bool   `json:"plaintext"`
		KeyAgreement      string `json:"keyAgreement"`
		KDF               string `json:"kdf"`
		AEAD              string `json:"aead"`
		MAC               string `json:"mac"`
		Signatures        string `json:"signatures"`
		RekeyEveryMiB     int    `json:"rekeyEveryMiB"`
		MemoryCostMiB     int    `json:"memoryCostMiB"`
		Iterations        int    `json:"iterations"`
		CompatibilityNote string `json:"compatibilityNote,omitempty"`
	}
	encoded := make([]profileJSON, 0, len(profiles))
	for _, profile := range profiles {
		encoded = append(encoded, profileJSON{
			Level: profile.Level, Name: profile.Name, Description: profile.Description, Explanation: profile.Explanation,
			Plaintext: profile.Plaintext, KeyAgreement: profile.KeyAgreement, KDF: profile.KDF, AEAD: profile.AEAD,
			MAC: profile.MAC, Signatures: profile.Signatures, RekeyEveryMiB: profile.RekeyEveryMiB,
			MemoryCostMiB: profile.MemoryCostMiB, Iterations: profile.Iterations, CompatibilityNote: profile.CompatibilityNote,
		})
	}
	writeJSON(w, map[string]any{
		"profiles":              encoded,
		"dataLevel":             peeridentity.DefaultEncryptionLevel,
		"identityExchangeLevel": peeridentity.IdentityExchangeEncryptionLevel,
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.RLock()
		handler := s.configReadHandler
		s.mu.RUnlock()
		if handler == nil {
			http.Error(w, "config read handler is not configured", http.StatusServiceUnavailable)
			return
		}
		cfg, err := handler(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data, err := config.RedactedJSON(cfg)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	case http.MethodPatch:
		s.mu.RLock()
		handler := s.configUpdateHandler
		s.mu.RUnlock()
		if handler == nil {
			http.Error(w, "config update handler is not configured", http.StatusServiceUnavailable)
			return
		}
		var req ConfigUpdateRequest
		if r.Body != nil {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "invalid config update request", http.StatusBadRequest)
				return
			}
			if len(strings.TrimSpace(string(body))) > 0 {
				if err := rejectSecretConfigPatchFields(body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if err := json.Unmarshal(body, &req); err != nil {
					http.Error(w, "invalid config update request", http.StatusBadRequest)
					return
				}
				req.Raw = append(json.RawMessage(nil), body...)
			}
		}
		response, err := handler(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if response.Status == "" {
			response.Status = "accepted"
		}
		s.Publish(Event{Type: "config.command.finished", Message: "config update finished"})
		writeJSON(w, response)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	handler := s.stopHandler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "stop handler is not configured", http.StatusServiceUnavailable)
		return
	}
	s.mu.Lock()
	s.state.Status = "stopping"
	s.mu.Unlock()
	s.Publish(Event{Type: "daemon.stopping", Message: "daemon stop requested"})
	if err := handler(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "stopping"})
}

func (r *MaintenanceScrubResponse) recalculateSummary() {
	r.Folders = len(r.Results)
	r.FilesScanned = 0
	r.BytesScanned = 0
	r.Reported = 0
	r.Quarantined = 0
	r.Complete = true
	for _, result := range r.Results {
		r.FilesScanned += result.FilesScanned
		r.BytesScanned += result.BytesScanned
		r.Reported += result.Reported
		r.Quarantined += result.Quarantined
		if !result.Complete {
			r.Complete = false
		}
	}
}

func (s *Server) updateMaintenanceScrubState(response MaintenanceScrubResponse) {
	message := fmt.Sprintf("maintenance scrub finished: folders=%d files=%d bytes=%d reported=%d quarantined=%d complete=%v", response.Folders, response.FilesScanned, response.BytesScanned, response.Reported, response.Quarantined, response.Complete)
	s.mu.Lock()
	s.state.Maintenance.LastManualScrub = &MaintenanceRunState{
		StartedAt:    response.StartedAt,
		FinishedAt:   response.FinishedAt,
		Folders:      response.Folders,
		FilesScanned: response.FilesScanned,
		BytesScanned: response.BytesScanned,
		Reported:     response.Reported,
		Quarantined:  response.Quarantined,
		Complete:     response.Complete,
		Message:      message,
	}
	s.mu.Unlock()
	s.Publish(Event{Type: "maintenance.scrub.finished", Message: message})
}

func (s *Server) updateRestoreState(response RestoreResponse) {
	message := fmt.Sprintf("snapshot restore finished: snapshot=%s folder=%s files=%d restored=%d bytes=%d skipped=%d remaining=%d", response.SnapshotID, response.FolderID, response.TotalFiles, response.RestoredFiles, response.RestoredBytes, response.SkippedFiles, response.RemainingFiles)
	s.mu.Lock()
	s.state.Backup.LastRestore = &RestoreRunState{
		StartedAt:      response.StartedAt,
		FinishedAt:     response.FinishedAt,
		SnapshotID:     response.SnapshotID,
		FolderID:       response.FolderID,
		Destination:    response.Destination,
		TotalFiles:     response.TotalFiles,
		RestoredFiles:  response.RestoredFiles,
		RestoredBytes:  response.RestoredBytes,
		SkippedFiles:   response.SkippedFiles,
		RemainingFiles: response.RemainingFiles,
		Message:        message,
	}
	s.mu.Unlock()
	s.Publish(Event{Type: "snapshot.restore.finished", FolderID: response.FolderID, Message: message})
}

func (s *Server) publishSnapshotRetentionFinished(response SnapshotRetentionResponse) {
	message := fmt.Sprintf("snapshot retention finished: keepLast=%d deprecated=%d deleted=%d promoted=%d sweepEligibleBlocks=%d", response.KeepLast, len(response.DeprecatedSnapshots), len(response.DeletedSnapshots), response.PromotedManifests, response.SweepEligibleBlocks)
	s.Publish(Event{Type: "snapshot.retention.finished", Message: message})
}

func (s *Server) updateBackupScrubState(response BackupScrubResponse) {
	message := fmt.Sprintf("backup scrub finished: archiveIssues=%d checkpointIssues=%d repairable=%d unresolved=%d", response.Archive.Issues, response.Checkpoints.Issues, response.RepairPlan.RepairableBlocks, response.RepairPlan.UnresolvedBlocks)
	s.mu.Lock()
	s.state.Backup.LastScrub = &BackupScrubRunState{
		StartedAt:            response.StartedAt,
		FinishedAt:           response.FinishedAt,
		ArchiveCheckedJobs:   response.Archive.CheckedJobs,
		ArchiveMissingBlocks: response.Archive.MissingBlocks,
		ArchiveCorruptBlocks: response.Archive.CorruptBlocks,
		ArchiveOrphanBlocks:  response.Archive.OrphanBlocks,
		CheckpointSnapshots:  response.Checkpoints.CheckedSnapshots,
		DegradedSnapshots:    response.Checkpoints.DegradedSnapshots,
		RepairableBlocks:     response.RepairPlan.RepairableBlocks,
		UnresolvedBlocks:     response.RepairPlan.UnresolvedBlocks,
		Message:              message,
	}
	s.mu.Unlock()
	s.Publish(Event{Type: "backup.scrub.finished", Message: message})
}

func (s *Server) handleFolderIndex(w http.ResponseWriter, r *http.Request) {
	folder, ok := s.findFolder(r.URL.Query().Get("folder"))
	if !ok {
		http.Error(w, "unknown folder", http.StatusNotFound)
		return
	}
	result, err := scanner.ScanFolder(folder.Path, scanner.Options{BlockSize: 128 * 1024})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, result)
}

func (s *Server) handleFolderFile(w http.ResponseWriter, r *http.Request) {
	folder, ok := s.findFolder(r.URL.Query().Get("folder"))
	if !ok {
		http.Error(w, "unknown folder", http.StatusNotFound)
		return
	}
	file, ok, err := openSafeFolderFile(folder.Path, r.URL.Query().Get("path"))
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

func (s *Server) handleFolderManifest(w http.ResponseWriter, r *http.Request) {
	file, info, ok := s.openFolderQueryFile(w, r)
	if !ok {
		return
	}
	defer file.Close()
	sum, size, blocks, err := foldershare.DescribeReader(file, info.Size())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{
		"sha256":    sum,
		"size":      size,
		"blockSize": foldershare.TransferBlockSize,
		"blocks":    blocks,
	})
}

func (s *Server) handleFolderBlock(w http.ResponseWriter, r *http.Request) {
	file, info, ok := s.openFolderQueryFile(w, r)
	if !ok {
		return
	}
	defer file.Close()
	index, blockSize, subIndex, subSize, ok := blockQuery(w, r, false)
	if !ok {
		return
	}
	offset, length, status, err := blockSpan(info.Size(), index, blockSize, subIndex, subSize)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if _, err := io.CopyBuffer(w, io.LimitReader(file, length), make([]byte, 32<<10)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) handleFolderBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	folder, ok := s.findFolder(r.URL.Query().Get("folder"))
	if !ok {
		http.Error(w, "unknown folder", http.StatusNotFound)
		return
	}
	var req struct {
		Files []struct {
			Path  string `json:"path"`
			Index int    `json:"index"`
		} `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid batch", http.StatusBadRequest)
		return
	}
	if len(req.Files) == 0 || len(req.Files) > foldershare.SmallFileBatchCount {
		http.Error(w, "invalid batch", http.StatusBadRequest)
		return
	}
	files := make([]foldershare.BatchFile, 0, len(req.Files))
	for _, item := range req.Files {
		file, ok, err := openSafeFolderFile(folder.Path, item.Path)
		if !ok || err != nil || item.Index < 0 {
			http.Error(w, "invalid batch file", http.StatusBadRequest)
			if file != nil {
				file.Close()
			}
			return
		}
		info, err := file.Stat()
		if err != nil || info.IsDir() || info.Size() > foldershare.SmallFileBatchBytes {
			file.Close()
			http.Error(w, "invalid batch file", http.StatusBadRequest)
			return
		}
		offset, length, status, err := blockSpan(info.Size(), item.Index, foldershare.TransferBlockSize, -1, 0)
		if err != nil {
			file.Close()
			http.Error(w, err.Error(), status)
			return
		}
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			file.Close()
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var body bytes.Buffer
		if _, err := io.CopyBuffer(&body, io.LimitReader(file, length), make([]byte, 32<<10)); err != nil {
			file.Close()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		file.Close()
		files = append(files, foldershare.BatchFile{Path: item.Path, Data: append([]byte(nil), body.Bytes()...)})
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if err := foldershare.WriteFileBatch(w, files); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) handleFolderBlockSubhashes(w http.ResponseWriter, r *http.Request) {
	file, info, ok := s.openFolderQueryFile(w, r)
	if !ok {
		return
	}
	defer file.Close()
	index, blockSize, _, subSize, ok := blockQuery(w, r, true)
	if !ok {
		return
	}
	offset, length, status, err := blockSpan(info.Size(), index, blockSize, -1, 0)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	if length/int64(subSize) > 4096 {
		http.Error(w, "subSize is too small for this block", http.StatusBadRequest)
		return
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Hashes are computed for this response only. Nothing is written down.
	hashes, err := foldershare.HashSubs(io.LimitReader(file, length), length, subSize)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"hashes": hashes})
}

func (s *Server) openFolderQueryFile(w http.ResponseWriter, r *http.Request) (http.File, os.FileInfo, bool) {
	folderID := r.URL.Query().Get("folder")
	if !s.allowSyncFolder(w, r, folderID) {
		return nil, nil, false
	}
	folder, ok := s.findFolder(folderID)
	if !ok {
		http.Error(w, "unknown folder", http.StatusNotFound)
		return nil, nil, false
	}
	file, ok, err := openSafeFolderFile(folder.Path, r.URL.Query().Get("path"))
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return nil, nil, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return nil, nil, false
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, nil, false
	}
	if info.IsDir() {
		file.Close()
		http.Error(w, "not a file", http.StatusBadRequest)
		return nil, nil, false
	}
	return file, info, true
}

func blockQuery(w http.ResponseWriter, r *http.Request, requireSubSize bool) (index, blockSize, subIndex, subSize int, ok bool) {
	var err error
	blockSize, err = strconv.Atoi(r.URL.Query().Get("blockSize"))
	if err != nil || blockSize <= 0 || blockSize > 64<<20 {
		http.Error(w, "invalid blockSize", http.StatusBadRequest)
		return 0, 0, 0, 0, false
	}
	index, err = strconv.Atoi(r.URL.Query().Get("index"))
	if err != nil || index < 0 {
		http.Error(w, "invalid index", http.StatusBadRequest)
		return 0, 0, 0, 0, false
	}
	subIndex = -1
	if raw := r.URL.Query().Get("subSize"); raw != "" || requireSubSize {
		subSize, err = strconv.Atoi(raw)
		if err != nil || subSize <= 0 || subSize > blockSize {
			http.Error(w, "invalid subSize", http.StatusBadRequest)
			return 0, 0, 0, 0, false
		}
	}
	if raw := r.URL.Query().Get("sub"); raw != "" {
		subIndex, err = strconv.Atoi(raw)
		if err != nil || subIndex < 0 || subSize <= 0 {
			http.Error(w, "invalid sub", http.StatusBadRequest)
			return 0, 0, 0, 0, false
		}
	}
	return index, blockSize, subIndex, subSize, true
}

func blockSpan(fileSize int64, index, blockSize, subIndex, subSize int) (offset, length int64, status int, err error) {
	blockOffset := int64(index) * int64(blockSize)
	if blockOffset < 0 || blockOffset >= fileSize {
		return 0, 0, http.StatusRequestedRangeNotSatisfiable, fmt.Errorf("block index out of range")
	}
	blockLen := fileSize - blockOffset
	if blockLen > int64(blockSize) {
		blockLen = int64(blockSize)
	}
	offset = blockOffset
	length = blockLen
	if subIndex >= 0 {
		rel := int64(subIndex) * int64(subSize)
		if rel >= blockLen {
			return 0, 0, http.StatusRequestedRangeNotSatisfiable, fmt.Errorf("sub index out of range")
		}
		offset = blockOffset + rel
		length = int64(subSize)
		if rel+length > blockLen {
			length = blockLen - rel
		}
	}
	if length <= 0 {
		return 0, 0, http.StatusRequestedRangeNotSatisfiable, fmt.Errorf("empty block")
	}
	return offset, length, http.StatusOK, nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	s.mu.RLock()
	events := append([]Event(nil), s.events...)
	s.mu.RUnlock()
	for _, event := range events {
		writeSSE(w, event)
	}
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	ch := make(chan Event, 16)
	s.addSubscriber(ch)
	defer s.removeSubscriber(ch)
	flusher.Flush()
	for {
		select {
		case event := <-ch:
			writeSSE(w, event)
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) snapshotState() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

func (s *Server) findFolder(id string) (FolderState, bool) {
	state := s.snapshotState()
	for _, folder := range state.FoldersState {
		if folder.ID == id {
			return folder, true
		}
	}
	// GUI edits land in the config file immediately. The in-memory folder list
	// waits out the hot-reload quiet period, so file and journal reads fall
	// back to the saved config instead of reporting an unknown folder.
	if state.ConfigPath == "" || strings.TrimSpace(id) == "" {
		return FolderState{}, false
	}
	cfg, err := config.LoadFile(state.ConfigPath)
	if err != nil {
		return FolderState{}, false
	}
	for _, folder := range cfg.Folders {
		if folder.ID == id && folder.Path != "" {
			return FolderState{ID: folder.ID, Path: folder.Path, Mode: string(folder.Mode)}, true
		}
	}
	return FolderState{}, false
}

func safeFolderPath(root, rel string) (string, bool) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", false
	}
	cleanRel := filepath.Clean(filepath.FromSlash(rel))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	cleanRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	cleanPath, err := filepath.Abs(filepath.Join(cleanRoot, cleanRel))
	if err != nil {
		return "", false
	}
	if !pathWithinRoot(cleanRoot, cleanPath) {
		return "", false
	}
	return cleanPath, true
}

func openSafeFolderFile(root, rel string) (http.File, bool, error) {
	path, ok := safeFolderPath(root, rel)
	if !ok {
		return nil, false, nil
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, false, err
	}
	resolvedRoot, err = filepath.Abs(resolvedRoot)
	if err != nil {
		return nil, false, err
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, true, err
	}
	resolvedPath, err = filepath.Abs(resolvedPath)
	if err != nil {
		return nil, false, err
	}
	if !pathWithinRoot(resolvedRoot, resolvedPath) {
		return nil, false, nil
	}
	relToRoot, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || relToRoot == "." || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(os.PathSeparator)) {
		return nil, false, err
	}
	file, err := http.Dir(resolvedRoot).Open(filepath.ToSlash(relToRoot))
	if err != nil {
		return nil, true, err
	}
	return file, true, nil
}

func pathWithinRoot(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+string(os.PathSeparator))
}

func (s *Server) addSubscriber(ch chan Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subscribers[ch] = struct{}{}
}

func (s *Server) removeSubscriber(ch chan Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subscribers, ch)
	close(ch)
}

func writeJSON(w http.ResponseWriter, value any) {
	_ = writeJSONResult(w, value)
}

func writeJSONResult(w http.ResponseWriter, value any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(value)
}

func writeSSE(w http.ResponseWriter, event Event) {
	data, _ := json.Marshal(event)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, data)
}
