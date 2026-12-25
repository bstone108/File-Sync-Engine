package apicontrol

import (
	"fmt"
	"strings"
	"time"

	"filesyncengine/internal/config"
	"filesyncengine/internal/configops"
	"filesyncengine/internal/configsync"
	"filesyncengine/internal/foldershare"
)

// RemoveLocalSync stops syncing one folder on this engine and deletes its
// database, journal, and cursors. Files on disk stay. Other engines are not told.
func RemoveLocalSync(configPath, folderID string) error {
	return configops.RemoveFolder(configPath, folderID)
}

// RemoveEverywhere queues a config-sync command for every identity engine.
// deleteFiles is the only way those engines delete the folder contents, and
// then confirm must be the folder id. Peers that are offline apply the
// command the next time they exchange config.
func RemoveEverywhere(configPath, folderID string, deleteFiles bool, confirm string) (configsync.FolderCommand, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return configsync.FolderCommand{}, fmt.Errorf("folder id is required")
	}
	if deleteFiles && confirm != folderID {
		return configsync.FolderCommand{}, fmt.Errorf("type the folder name %q to delete its files", folderID)
	}
	store, err := openStore(configPath)
	if err != nil {
		return configsync.FolderCommand{}, err
	}
	var queued configsync.FolderCommand
	_, err = store.Update(func(current *configsync.Replica) error {
		command, err := current.QueueFolderRemoval(folderID, deleteFiles, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		queued = command
		return applyFolderCommands(configPath, current)
	})
	if err != nil {
		return configsync.FolderCommand{}, err
	}
	return queued, nil
}

func applyFolderCommands(configPath string, replica *configsync.Replica) error {
	if replica == nil {
		return nil
	}
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		return err
	}
	for _, command := range replica.Folders {
		if !replica.FolderCommandPending(replica.InstanceID, command.FolderID) {
			continue
		}
		status, detail := applyOneFolderCommand(configPath, cfg, command)
		replica.RecordFolderResult(command.FolderID, configsync.FolderCommandResult{
			InstanceID:     replica.InstanceID,
			SecureDeletion: status,
			Detail:         detail,
		})
	}
	return nil
}

func applyOneFolderCommand(configPath string, cfg config.Config, command configsync.FolderCommand) (string, string) {
	var path string
	for _, folder := range cfg.Folders {
		if folder.ID == command.FolderID {
			path = folder.Path
			break
		}
	}
	status := "not-requested"
	detail := "files were left on disk"
	if command.DeleteFiles {
		if path == "" {
			status = "skipped"
			detail = "this engine does not have the folder"
		} else {
			status, detail = foldershare.DeleteFolder(path)
		}
	}
	if path != "" {
		if err := configops.RemoveFolder(configPath, command.FolderID); err != nil && !strings.Contains(err.Error(), "not found") {
			return "skipped", err.Error()
		}
	} else {
		configops.CleanupFolderState(configPath, cfg, command.FolderID)
	}
	return status, detail
}
