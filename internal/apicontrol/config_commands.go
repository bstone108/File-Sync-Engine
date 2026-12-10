package apicontrol

import (
	"fmt"
	"strings"

	"filesyncengine/internal/api"
	"filesyncengine/internal/config"
	"filesyncengine/internal/configops"
	"filesyncengine/internal/foldershare"
	"filesyncengine/internal/scancli"
)

// HandlePeerCommand applies an authenticated peer config command through the
// normal config mutation layer so daemon hot reload remains the adoption path.
func HandlePeerCommand(configPath string, req api.PeerCommandRequest) (api.PeerCommandResponse, error) {
	switch req.Action {
	case "add":
		if err := configops.AddPeer(configPath, req.ID, req.Endpoint); err != nil {
			return api.PeerCommandResponse{}, err
		}
	case "remove":
		if err := configops.RemovePeer(configPath, req.ID); err != nil {
			return api.PeerCommandResponse{}, err
		}
	case "update":
		if err := configops.UpdatePeer(configPath, req.ID, req.Endpoint); err != nil {
			return api.PeerCommandResponse{}, err
		}
	default:
		return api.PeerCommandResponse{}, fmt.Errorf("unsupported peer command action %q", req.Action)
	}
	return api.PeerCommandResponse{Action: req.Action, ID: req.ID, Status: "accepted", Message: fmt.Sprintf("peer %s accepted; daemon hot reload will adopt the config change", req.Action)}, nil
}

// HandleFolderCommand applies an authenticated folder config command through
// configops while keeping the response payload compact and non-secret.
func HandleFolderCommand(configPath string, req api.FolderCommandRequest) (api.FolderCommandResponse, error) {
	switch req.Action {
	case "add":
		var shared []string
		if req.SharedWith != nil {
			shared = *req.SharedWith
		}
		if err := configops.AddFolderShared(configPath, req.ID, req.Path, req.Mode, shared); err != nil {
			return api.FolderCommandResponse{}, err
		}
		if req.Ignore != nil {
			if err := configops.UpdateFolderDetails(configPath, req.ID, configops.FolderUpdate{Ignore: req.Ignore}); err != nil {
				return api.FolderCommandResponse{}, err
			}
		}
		foldershare.RequestFullScan(req.ID)
		foldershare.SyncIdentityNow()
	case "remove":
		if strings.EqualFold(req.Scope, "everywhere") {
			command, err := RemoveEverywhere(configPath, req.ID, req.DeleteFiles, req.Confirm)
			if err != nil {
				return api.FolderCommandResponse{}, err
			}
			message := "folder removed from sync on every identity engine; files stay on disk"
			if req.DeleteFiles {
				message = "folder removed from sync and its files deleted on every identity engine"
			}
			for _, result := range command.Applied {
				if result.Detail != "" {
					message += "; " + result.SecureDeletion + ": " + result.Detail
				}
			}
			return api.FolderCommandResponse{Action: req.Action, ID: req.ID, Status: "accepted", Message: message}, nil
		}
		if err := RemoveLocalSync(configPath, req.ID); err != nil {
			return api.FolderCommandResponse{}, err
		}
		return api.FolderCommandResponse{Action: req.Action, ID: req.ID, Status: "accepted", Message: "folder removed from sync on this device; files stay on disk; other engines are unchanged"}, nil
	case "update":
		if err := configops.UpdateFolderDetails(configPath, req.ID, configops.FolderUpdate{
			Path:       req.Path,
			Mode:       req.Mode,
			SharedWith: req.SharedWith,
			Ignore:     req.Ignore,
			Enabled:    req.Enabled,
		}); err != nil {
			return api.FolderCommandResponse{}, err
		}
		foldershare.RequestFullScan(req.ID)
		foldershare.SyncIdentityNow()
	case "pause":
		disabled := false
		if err := configops.UpdateFolderDetails(configPath, req.ID, configops.FolderUpdate{Enabled: &disabled}); err != nil {
			return api.FolderCommandResponse{}, err
		}
		return api.FolderCommandResponse{Action: req.Action, ID: req.ID, Status: "accepted", Message: "folder paused; sync stays stopped until resume"}, nil
	case "resume":
		enabled := true
		if err := configops.UpdateFolderDetails(configPath, req.ID, configops.FolderUpdate{Enabled: &enabled}); err != nil {
			return api.FolderCommandResponse{}, err
		}
		foldershare.RequestFullScan(req.ID)
		foldershare.SyncIdentityNow()
		return api.FolderCommandResponse{Action: req.Action, ID: req.ID, Status: "accepted", Message: "folder resumed; daemon hot reload will adopt the config change"}, nil
	case "rescan":
		if _, err := scancli.RunConfigured(configPath, req.ID); err != nil {
			return api.FolderCommandResponse{}, err
		}
		return api.FolderCommandResponse{Action: req.Action, ID: req.ID, Status: "accepted", Message: "folder rescan accepted"}, nil
	default:
		return api.FolderCommandResponse{}, fmt.Errorf("unsupported folder command action %q", req.Action)
	}
	return api.FolderCommandResponse{Action: req.Action, ID: req.ID, Status: "accepted", Message: fmt.Sprintf("folder %s accepted; daemon hot reload will adopt the config change", req.Action)}, nil
}

// HandleDiscoveryCommand applies authenticated discovery config updates while
// copying slice fields from the API request before mutation.
func HandleDiscoveryCommand(configPath string, req api.DiscoveryCommandRequest) (api.DiscoveryCommandResponse, error) {
	if req.Action != "update" {
		return api.DiscoveryCommandResponse{}, fmt.Errorf("unsupported discovery command action %q", req.Action)
	}
	discovery := config.DiscoveryConfig{
		Disabled:          req.Disabled,
		DHT:               req.DHT,
		Local:             req.Local,
		DHTNamespace:      req.DHTNamespace,
		DHTBootstrapPeers: append([]string(nil), req.DHTBootstrapPeers...),
		NetworkHints: config.NetworkHintsConfig{
			LocalContainerGatewayIPs: append([]string(nil), req.NetworkHints.LocalContainerGatewayIPs...),
			LocalCIDRs:               append([]string(nil), req.NetworkHints.LocalCIDRs...),
			PublishedPortMappings:    append([]config.PublishedPortMappingConfig(nil), req.NetworkHints.PublishedPortMappings...),
		},
	}
	if err := configops.UpdateDiscovery(configPath, discovery); err != nil {
		return api.DiscoveryCommandResponse{}, err
	}
	return api.DiscoveryCommandResponse{Action: req.Action, Status: "accepted", Message: "discovery update accepted; daemon hot reload will adopt the config change"}, nil
}
