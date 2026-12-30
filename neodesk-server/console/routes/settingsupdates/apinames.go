package settingsupdates

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/storedjson"
)

// apiNames are the members of the updater's answers by the names the
// updater's own types give them, with the snake_case names the API has
// since 4.0.0. The updater keeps the camelCase names in what it writes to
// disk (the pending marker, the update backups' manifest.json, the result
// files): an older binary reads and writes those during an update and a
// rollback, so they keep the names it knows. The routes rename at the
// edge, in both directions.
var apiNames = func() map[string]storedjson.Change {
	out := map[string]storedjson.Change{}
	for old, name := range map[string]string{
		"autoUpdate":            "auto_update",
		"availableBytes":        "available_bytes",
		"backedUp":              "backed_up",
		"backupDisk":            "backup_disk",
		"backupName":            "backup_name",
		"backupPath":            "backup_path",
		"baselineEstablished":   "baseline_established",
		"binPath":               "bin_path",
		"binaryDisk":            "binary_disk",
		"binaryPath":            "binary_path",
		"binarySha256":          "binary_sha256",
		"buildMethod":           "build_method",
		"canAutoUpdate":         "can_auto_update",
		"canBuildServer":        "can_build_server",
		"canInstallGo":          "can_install_go",
		"channelNote":           "channel_note",
		"cliOutdated":           "cli_outdated",
		"commitsBehind":         "commits_behind",
		"compareError":          "compare_error",
		"compareTruncated":      "compare_truncated",
		"composeHint":           "compose_hint",
		"consoleRestartBlocked": "console_restart_blocked",
		"consoleRestartNote":    "console_restart_note",
		"createBackup":          "create_backup",
		"criticalFailures":      "critical_failures",
		"currentTag":            "current_tag",
		"dataBackup":            "data_backup",
		"dataDir":               "data_dir",
		"deploymentMode":        "deployment_mode",
		"dockerHelper":          "docker_helper",
		"dockerImageMode":       "docker_image_mode",
		"dockerMode":            "docker_mode",
		"dockerShaUnknown":      "docker_sha_unknown",
		"dockerUpdate":          "docker_update",
		"fileCount":             "file_count",
		"filesBackedUp":         "files_backed_up",
		"foreignSeed":           "foreign_seed",
		"fromCommit":            "from_commit",
		"githubBranch":          "github_branch",
		"githubOwner":           "github_owner",
		"githubRepo":            "github_repo",
		"goAvailable":           "go_available",
		"goMeetsMinimum":        "go_meets_minimum",
		"goMinimumVersion":      "go_minimum_version",
		"goNeedsUpgrade":        "go_needs_upgrade",
		"goPath":                "go_path",
		"goSource":              "go_source",
		"goVersion":             "go_version",
		"goVersionNumber":       "go_version_number",
		"hostUpdaterRequested":  "host_updater_requested",
		"imageSHA":              "image_sha",
		"inAppUpdateSupported":  "in_app_update_supported",
		"inProgress":            "in_progress",
		"lastResult":            "last_result",
		"latestAuthor":          "latest_author",
		"latestDate":            "latest_committed_at",
		"latestMessage":         "latest_message",
		"latestVersion":         "latest_version",
		"localPath":             "local_path",
		"localSHA":              "local_sha",
		"localVersion":          "local_version",
		"meetsMinimum":          "meets_minimum",
		"minRollbackVersion":    "min_rollback_version",
		"minimumFreeBytes":      "minimum_free_bytes",
		"needsAgentRestart":     "needs_agent_restart",
		"needsConsoleRestart":   "needs_console_restart",
		"needsServerRestart":    "needs_server_restart",
		"needsUpgrade":          "needs_upgrade",
		"nonCritical":           "non_critical",
		"nonCriticalFailures":   "non_critical_failures",
		"npmInstalled":          "npm_installed",
		"prevSha256":            "prev_sha256",
		"previousBranch":        "previous_branch",
		"previousChannel":       "previous_channel",
		"previousPath":          "previous_path",
		"publicKey":             "public_key",
		"releaseTag":            "release_tag",
		"remoteSHA":             "remote_sha",
		"rolledBack":            "rolled_back",
		"savedAt":               "saved_at",
		"selectedComponents":    "selected_components",
		"serverBuild":           "server_build",
		"serverDeploy":          "server_deploy",
		"servicesFailed":        "services_failed",
		"servicesRestarted":     "services_restarted",
		"shaMatches":            "sha_matches",
		"shaSaved":              "sha_saved",
		"sizeBytes":             "size_bytes",
		"sourcePresent":         "source_present",
		"startedAt":             "started_at",
		"suggestedTags":         "suggested_tags",
		"targetPath":            "target_path",
		"toCommit":              "to_commit",
		"totalFiles":            "total_files",
		"updateAvailable":       "update_available",
		"updateChannel":         "update_channel",
		"vendoredGoInstalled":   "vendored_go_installed",
		"versionNumber":         "version_number",
		"withManifest":          "with_manifest",
	} {
		out[old] = storedjson.Change{Name: name}
	}
	return out
}()

// send writes v as JSON with the API's names (apiNames).
func send(w http.ResponseWriter, r *http.Request, status int, v any) {
	body, err := httpx.Marshal(v)
	if err == nil {
		var renamed string
		if renamed, _, err = storedjson.Rename(string(body), apiNames); err == nil {
			body = []byte(renamed)
		}
	}
	if err != nil {
		http.Error(w, `{"success":false,"error":"Internal Server Error"}`, http.StatusInternalServerError)
		return
	}
	httpx.WriteJSONBytes(w, r, status, body)
}
