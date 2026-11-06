package backup

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/volcano6/opspulse/internal/asset"
	"github.com/volcano6/opspulse/internal/docker"
	"github.com/volcano6/opspulse/internal/executor"
	"github.com/volcano6/opspulse/internal/format"
	"github.com/volcano6/opspulse/internal/pathutil"
	"github.com/volcano6/opspulse/internal/shellquote"
	"github.com/volcano6/opspulse/internal/storage"
)

// ContainerBackupOptions defines parameters for backing up a Docker container.
type ContainerBackupOptions struct {
	Server        string // Server name from inventory or "local"
	ContainerName string // Name or ID of the container
	AliasName     string // Optional alias to rename the container in generated Compose and backup job

	// ConfirmSensitiveEnv is called before a reverse-generated compose.yaml
	// that would contain likely credentials (DB_PASSWORD, API_TOKEN, ...) is
	// written to the target. It receives the sorted variable names, never their
	// values, and a non-nil error aborts the backup before anything is written.
	//
	// A nil callback refuses that write outright: writing secrets into a
	// generated file is exactly the kind of step that must be opted into, not
	// inherited by forgetting to wire a prompt.
	ConfirmSensitiveEnv func(keys []string) error
}

// validateContainerAlias rejects aliases that cannot serve as a Compose
// project name and a single path component. The alias becomes both the backup
// job name and the directory name under /var/lib/opspulse/containers, and it
// is written into the generated Compose project as COMPOSE_PROJECT_NAME.
//
// The job-name shape is owned by ValidateJobName (the single source of truth);
// this function only adds the narrower Compose project-name charset.
func validateContainerAlias(name string) error {
	if err := ValidateJobName(name); err != nil {
		return fmt.Errorf("invalid container alias: %w", err)
	}
	// A Compose project name is narrower than a job name: Unicode letters and
	// '@' pass ValidateJobName but are rejected here.
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return fmt.Errorf("invalid container alias %q: character %q is not valid in a Compose project name", name, r)
		}
	}
	return nil
}

// ContainerBackupResult contains the results of the container backup operation.
type ContainerBackupResult struct {
	RunRecord    *storage.BackupRun
	JobName      string
	ServerName   string
	SnapshotID   string
	ComposePath  string
	IsCompose    bool
	IsDatabase   bool
	DatabaseDump string
	Paths        []string
}

// RunContainerBackup inspects a running container on the target, generates Compose specification
// (or resolves existing Compose project), dumps database if applicable, and executes a unified restic backup.
func (r *Runner) RunContainerBackup(
	ctx context.Context,
	opts ContainerBackupOptions,
	consoleOut io.Writer,
) (result *ContainerBackupResult, err error) {
	if consoleOut == nil {
		consoleOut = io.Discard
	}

	serverName := strings.TrimSpace(opts.Server)
	if serverName == "" {
		return nil, fmt.Errorf("server name cannot be empty")
	}
	containerName := strings.TrimSpace(opts.ContainerName)
	if containerName == "" {
		return nil, fmt.Errorf("container name cannot be empty")
	}

	finalName := strings.TrimSpace(opts.AliasName)
	if finalName == "" {
		finalName = containerName
	} else if err := validateContainerAlias(finalName); err != nil {
		return nil, err
	}

	target, err := r.ResolveTarget(serverName)
	if err != nil {
		return nil, err
	}

	execToUse := r.executor
	if target.IsLocal {
		execToUse = r.localExecutor
	} else if sshExec, ok := r.executor.(*executor.SSHExecutor); ok {
		scopedExec := *sshExec
		if consoleOut != nil {
			scopedExec.WarnWriter = consoleOut
		}
		execToUse = &scopedExec
	}

	// Create the audit record before touching the target: a container backup
	// that cannot be recorded must fail closed before it writes a hot dump, a
	// volume archive or a generated compose.yaml on the remote host.
	startTime := time.Now()
	runRecord, err := r.beginRun(ctx, Job{Name: finalName, Server: serverName}, consoleOut, startTime)
	if err != nil {
		return nil, err
	}

	// Every failure between here and executeRun (inspection, volume export,
	// database dump, compose/manifest writes, missing repository) has to close
	// the audit row this run already wrote: a row left at 'running' makes `ops
	// backup status` report RUNNING and `ops backup history` list a run that
	// never finishes, hiding the real failure. executeRun finalizes the row
	// itself, so this guard only fires while the status is still 'running'.
	defer func() {
		if runRecord == nil || runRecord.ID == 0 || runRecord.Status != "running" {
			return
		}
		abortErr := err
		if abortErr == nil {
			abortErr = errors.New("container backup stopped before execution")
		}
		_, _ = r.finalizeRun(ctx, runRecord, false, time.Since(startTime), abortErr, startTime, nil,
			executor.NewPrefixedWriter(fmt.Sprintf("[%s:%s] ", serverName, finalName), consoleOut))
	}()

	_, _ = fmt.Fprintf(consoleOut, "==> Inspecting container %q on %s...\n", containerName, serverName)

	// 1. Inspect container via docker inspect
	var inspectBuf bytes.Buffer
	inspectScript := fmt.Sprintf("docker inspect --type container %s", shellquote.Quote(containerName))
	inspectRes, inspectErr := execToUse.Execute(ctx, target, "inspect-"+containerName, inspectScript, &inspectBuf)
	if inspectErr != nil {
		return nil, fmt.Errorf("failed to inspect container %q on %s: %w", containerName, serverName, inspectErr)
	}
	if inspectRes != nil && !inspectRes.Success {
		return nil, fmt.Errorf("docker inspect %q failed: %v", containerName, inspectRes.Error)
	}

	info, err := docker.ParseInspectJSON(inspectBuf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("failed to parse inspect metadata for %q: %w", containerName, err)
	}

	var (
		backupPaths      []string
		composePath      string
		isCompose        = info.IsCompose()
		isDatabase       = info.IsDatabase()
		tempDumpPath     string
		tempFilesToClean []string
		projectDir       string
		scratchDir       string
	)

	// Clean up any temporary files created on target host upon exit. The list
	// is filtered against the scratch directory so that a future change to
	// tempFilesToClean can never make this delete user data.
	defer func() {
		var rmParts []string
		for _, f := range tempFilesToClean {
			if !pathutil.HasPathPrefix(f, scratchDir) {
				_, _ = fmt.Fprintf(consoleOut, "Warning: refusing to clean up %q: outside OpsPulse scratch directory %q. Please remove it manually.\n", f, scratchDir)
				continue
			}
			rmParts = append(rmParts, shellquote.Quote(f))
		}
		if len(rmParts) > 0 {
			cleanScript := fmt.Sprintf("rm -rf %s", strings.Join(rmParts, " "))
			cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			res, err := execToUse.Execute(cleanCtx, target, "cleanup-temp", cleanScript, io.Discard)
			if err != nil || (res != nil && !res.Success) {
				_, _ = fmt.Fprintf(consoleOut, "Warning: failed to clean up temporary dump files on remote host %s: %v. Please remove manually to prevent sensitive data exposure: %s\n",
					serverName, err, strings.Join(tempFilesToClean, ", "))
			}
		}
	}()

	// 2. Resolve Service Configuration and Project Layout
	composeFileName := "compose.yaml"
	if isCompose {
		projectDir = info.ComposeWorkingDir()
		if projectDir == "" {
			projectDir = fmt.Sprintf("/var/lib/opspulse/containers/%s", finalName)
		}
		if cfgFiles := info.Labels[docker.LabelComposeConfigFiles]; cfgFiles != "" {
			firstFile := strings.Split(cfgFiles, ",")[0]
			if base := path.Base(strings.TrimSpace(firstFile)); base != "" && base != "." {
				composeFileName = base
			}
		}
		_, _ = fmt.Fprintf(consoleOut, "  -> Detected Docker Compose project at %q\n", projectDir)
		composePath = path.Join(projectDir, composeFileName)
	} else {
		projectDir = fmt.Sprintf("/var/lib/opspulse/containers/%s", finalName)
		composePath = path.Join(projectDir, composeFileName)
	}

	// The reverse-generated compose.yaml carries the container's environment
	// verbatim. A password or token there would be written onto the target host
	// and then stored inside the backup snapshot, so the operator has to see
	// the risk report and confirm before the file is written. This runs before
	// the volume export and the database dump so a refusal costs nothing.
	if !isCompose {
		if sensitive := docker.SensitiveEnvVars(info); len(sensitive) > 0 {
			joined := strings.Join(sensitive, ", ")
			_, _ = fmt.Fprintf(consoleOut, "  ⚠️  Detected %d likely sensitive environment variable(s): %s (values not shown)\n",
				len(sensitive), joined)
			_, _ = fmt.Fprintf(consoleOut, "      They will be written verbatim into %s and stored in the backup. Prefer external secret references (for example ${VAR} from an env file) in production.\n",
				composePath)
			if opts.ConfirmSensitiveEnv == nil {
				return nil, fmt.Errorf("refusing to write a generated compose.yaml for %q: it would contain %d sensitive environment variable(s) (%s) and no confirmation callback is configured",
					finalName, len(sensitive), joined)
			}
			if confirmErr := opts.ConfirmSensitiveEnv(sensitive); confirmErr != nil {
				return nil, confirmErr
			}
		}
	}

	// Every artifact OpsPulse generates (hot dumps, volume archives and the
	// manifest) lives under a private scratch directory. For Compose projects
	// projectDir is the operator's own working directory, where "dumps/" and
	// "volumes/" are common live-data locations, so nothing may be written to
	// or removed from those paths directly.
	scratchDir = docker.ScratchDir(projectDir)

	// Pre-run sanitization: drop only OpsPulse-owned scratch subdirectories
	// left over from a prior aborted run.
	staleCleanupScript := fmt.Sprintf("rm -rf %s %s",
		shellquote.Quote(docker.ScratchDumpsDir(projectDir)),
		shellquote.Quote(docker.ScratchVolumesDir(projectDir)),
	)
	staleRes, staleErr := execToUse.Execute(ctx, target, "clean-stale-dumps", staleCleanupScript, consoleOut)
	if staleErr != nil || (staleRes != nil && !staleRes.Success) {
		_, _ = fmt.Fprintf(consoleOut, "Warning: failed to remove stale scratch artifacts under %s: %v\n", scratchDir, staleErr)
	}

	// Verify source host disk headroom before creating volume archives or database dump
	if len(info.Mounts) > 0 || isDatabase {
		var dfBuf bytes.Buffer
		dfScript := fmt.Sprintf("df -kP %s 2>/dev/null | awk 'NR==2 {print $4}'", shellquote.Quote(projectDir))
		if dfRes, dfErr := execToUse.Execute(ctx, target, "check-source-disk", dfScript, &dfBuf); dfErr == nil && dfRes != nil && dfRes.Success {
			if availKB, parseErr := strconv.ParseInt(strings.TrimSpace(dfBuf.String()), 10, 64); parseErr == nil && availKB > 0 {
				const minSourceHeadroomKB = 1024 * 1024 // 1 GB
				if availKB < minSourceHeadroomKB {
					return nil, fmt.Errorf("源服务器 %s 磁盘空间极度匮乏（可用仅 %s，低于 1.00 GB 安全底线），已中止容器备份以防打满源机磁盘",
						serverName, format.Bytes(availKB*1024))
				}
			}
		}
	}

	manifest := &docker.ContainerManifest{
		FormatVersion: 1,
		App:           finalName,
		ComposeFile:   composeFileName,
	}

	// 3. Process Mounts: Named Volumes and Bind Mounts
	for _, m := range info.Mounts {
		if m.Type == "volume" || docker.IsNamedVolume(m) {
			volName := m.Name
			if volName == "" {
				volName = m.Source
			}
			if isDatabase && info.IsDatabaseDataDir(m.Destination) {
				// Live physical database directory is excluded in favor of logical hot dump
				continue
			}
			archiveRel := fmt.Sprintf("volumes/%s/data.tar", volName)
			archiveFull := path.Join(scratchDir, archiveRel)
			manifest.Volumes = append(manifest.Volumes, docker.ManifestVolume{
				OriginalName: volName,
				Archive:      archiveRel,
				Target:       m.Destination,
			})

			_, _ = fmt.Fprintf(consoleOut, "  -> Archiving named volume %q to %s...\n", volName, archiveRel)
			exportScript := docker.BuildVolumeExportScript(volName, archiveFull)
			expRes, expErr := execToUse.Execute(ctx, target, "export-vol-"+volName, exportScript, consoleOut)
			if expErr != nil || (expRes != nil && !expRes.Success) {
				return nil, fmt.Errorf("failed to export volume %q on target %s: %v", volName, serverName, expErr)
			}
			tempFilesToClean = append(tempFilesToClean, archiveFull)
		} else if m.Type == "bind" {
			if docker.IsSystemMount(m.Source) {
				manifest.ExternalMounts = append(manifest.ExternalMounts, docker.ManifestExternalMount{
					Source:   m.Source,
					Target:   m.Destination,
					Required: true,
					Reason:   "system_mount",
				})
			} else {
				manifest.ExternalMounts = append(manifest.ExternalMounts, docker.ManifestExternalMount{
					Source:   m.Source,
					Target:   m.Destination,
					Required: true,
					Reason:   "bind_mount",
				})
				// Boundary match: a sibling such as ".../nginx-other" is not
				// inside ".../nginx" and must still be backed up separately.
				if !pathutil.HasPathPrefix(m.Source, projectDir) {
					backupPaths = append(backupPaths, m.Source)
				}
			}
		}
	}

	// 4. Handle Database Hot Dump if applicable
	if isDatabase {
		engine := info.DatabaseEngine()
		dumpFileName := docker.DumpFileName(finalName)
		dumpRel := fmt.Sprintf("dumps/%s", dumpFileName)
		dumpFull := path.Join(scratchDir, dumpRel)
		tempDumpPath = dumpFull
		tempFilesToClean = append(tempFilesToClean, dumpFull)

		manifest.Database = &docker.ManifestDatabase{
			Engine:    engine,
			Container: containerName,
			Dump:      dumpRel,
		}

		_, _ = fmt.Fprintf(consoleOut, "  -> Database container detected (%s), creating online hot dump at %s...\n", engine, dumpRel)
		dumpScript, dumpScriptErr := docker.BuildDumpScript(engine, containerName, dumpFull)
		if dumpScriptErr != nil {
			return nil, fmt.Errorf("failed to build dump script: %w", dumpScriptErr)
		}

		dumpRes, dumpErr := execToUse.Execute(ctx, target, "dump-"+finalName, dumpScript, consoleOut)
		if dumpErr != nil || (dumpRes != nil && !dumpRes.Success) {
			return nil, fmt.Errorf("database dump failed for container %q: %v", containerName, dumpErr)
		}
	}

	// 5. Generate and write compose.yaml (for standalone) and manifest.yaml (all)
	if !isCompose {
		_, _ = fmt.Fprintf(consoleOut, "  -> Standalone container detected, reverse-compiling compose.yaml (name: %q)...\n", finalName)
		yamlStr, genErr := docker.GenerateComposeYAML(info, opts.AliasName)
		if genErr != nil {
			return nil, fmt.Errorf("failed to generate compose.yaml: %w", genErr)
		}

		encodedCompose := base64.StdEncoding.EncodeToString([]byte(yamlStr))
		writeScript := fmt.Sprintf("mkdir -p %s && printf '%%s' %s | base64 -d > %s\n",
			shellquote.Quote(projectDir), shellquote.Quote(encodedCompose), shellquote.Quote(composePath))
		writeRes, writeErr := execToUse.Execute(ctx, target, "write-compose-"+finalName, writeScript, io.Discard)
		if writeErr != nil || (writeRes != nil && !writeRes.Success) {
			return nil, fmt.Errorf("failed to write generated compose.yaml on target %s: %v", serverName, writeErr)
		}
	}

	manifestYAML, mErr := docker.MarshalManifest(manifest)
	if mErr != nil {
		return nil, fmt.Errorf("failed to marshal container manifest: %w", mErr)
	}
	manifestFile := docker.ManifestPath(projectDir)
	encodedManifest := base64.StdEncoding.EncodeToString([]byte(manifestYAML))
	writeManifestScript := fmt.Sprintf("mkdir -p %s && printf '%%s' %s | base64 -d > %s\n",
		shellquote.Quote(scratchDir), shellquote.Quote(encodedManifest), shellquote.Quote(manifestFile))
	mRes, mErr := execToUse.Execute(ctx, target, "write-manifest-"+finalName, writeManifestScript, io.Discard)
	if mErr != nil || (mRes != nil && !mRes.Success) {
		return nil, fmt.Errorf("failed to write manifest.yaml on target %s: %v", serverName, mErr)
	}

	backupPaths = append(backupPaths, projectDir)

	// 6. Inherit repository backend and credentials
	backend, env := r.resolveInheritedBackend(finalName)
	if backend == "" {
		return nil, fmt.Errorf("no backup repository configured in backups.yaml and RESTIC_REPOSITORY is not set")
	}

	cleanPaths := dedupPaths(backupPaths)
	_, _ = fmt.Fprintf(consoleOut, "  -> Target paths to back up: %s\n", strings.Join(cleanPaths, ", "))

	// 7. Execute backup against the already-created audit record
	job := Job{
		Name:        finalName,
		Server:      serverName,
		Paths:       cleanPaths,
		Backend:     backend,
		Env:         env,
		Tags:        []string{"container", finalName},
		Description: fmt.Sprintf("Container backup for %s on %s", containerName, serverName),
	}

	runRecord, runErr := r.executeRun(ctx, job, target, consoleOut, runRecord, startTime)
	if runErr != nil {
		return nil, runErr
	}

	// 8. Automatically persist configuration on success
	if runRecord != nil && runRecord.Status == "success" {
		if r.backupStore != nil {
			if err := r.backupStore.Save(job); err != nil {
				_, _ = fmt.Fprintf(consoleOut, "Warning: failed to persist backup job %q to store: %v\n", job.Name, err)
			}
		}
		if r.assetStore != nil {
			assetType := asset.TypeDockerCompose
			if isDatabase {
				assetType = asset.TypeDatabase
			}
			newAsset := asset.Asset{
				ID:          finalName,
				Type:        assetType,
				Source:      composePath,
				Description: fmt.Sprintf("Auto-registered container %s on %s", containerName, serverName),
			}
			if isDatabase {
				newAsset.Engine = info.DatabaseEngine()
				newAsset.Container = containerName
			}
			if err := r.assetStore.Save(newAsset); err != nil {
				_, _ = fmt.Fprintf(consoleOut, "Warning: failed to persist asset %q to store: %v\n", newAsset.ID, err)
			}
		}
	}

	snapshotID := ""
	if runRecord != nil {
		snapshotID = runRecord.SnapshotID
	}

	return &ContainerBackupResult{
		RunRecord:    runRecord,
		JobName:      finalName,
		ServerName:   serverName,
		SnapshotID:   snapshotID,
		ComposePath:  composePath,
		IsCompose:    isCompose,
		IsDatabase:   isDatabase,
		DatabaseDump: tempDumpPath,
		Paths:        cleanPaths,
	}, nil
}

func (r *Runner) resolveInheritedBackend(jobName string) (string, map[string]string) {
	if r.backupStore != nil {
		// Check for existing job
		if existing, err := r.backupStore.Get(jobName); err == nil && existing.Backend != "" {
			return existing.Backend, existing.Env
		}

		// Fallback to any existing configured job
		allJobs, err := r.backupStore.List()
		if err == nil && len(allJobs) > 0 {
			for _, j := range allJobs {
				if j.Backend != "" {
					return j.Backend, j.Env
				}
			}
		}
	}

	// Fallback to environment variables
	if envRepo := os.Getenv("RESTIC_REPOSITORY"); envRepo != "" {
		envMap := make(map[string]string)
		if pw := os.Getenv("RESTIC_PASSWORD"); pw != "" {
			envMap["RESTIC_PASSWORD"] = pw
		}
		return envRepo, envMap
	}

	return "", nil
}

func dedupPaths(paths []string) []string {
	seen := make(map[string]bool)
	var res []string
	for _, p := range paths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		clean := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
		if clean != "" && !seen[clean] {
			seen[clean] = true
			res = append(res, clean)
		}
	}
	return res
}
