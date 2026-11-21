package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/volcano6/opspulse/internal/asset"
	"github.com/volcano6/opspulse/internal/backup"
	"github.com/volcano6/opspulse/internal/cliutil"
	"github.com/volcano6/opspulse/internal/executor"
	"github.com/volcano6/opspulse/internal/secret"
	"github.com/volcano6/opspulse/internal/server"
)

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "管理服务器清单",
	Long:  "新增、重命名、列出、查看、测试连通性与删除 servers.yaml 中托管的服务器。",
}

var listFilter string

var serverListCmd = &cobra.Command{
	Use:   "list",
	Short: "列出所有已配置的服务器",
	RunE: func(_ *cobra.Command, _ []string) error {
		store := server.NewDefaultStore()
		servers, err := store.List()
		if err != nil {
			return fmt.Errorf("failed to list servers: %w", err)
		}

		if len(servers) == 0 {
			fmt.Printf("No servers found. Add one using:\n  ops server add <name> --host <host>\n")
			return nil
		}

		var filtered []server.Server
		for _, s := range servers {
			if s.MatchFilter(listFilter) {
				filtered = append(filtered, s)
			}
		}

		if len(filtered) == 0 {
			fmt.Printf("No servers matched filter %q.\n", listFilter)
			return nil
		}

		return renderServerTable(os.Stdout, filtered)
	},
}

func renderServerTable(w io.Writer, servers []server.Server) error {
	tw := cliutil.NewTabWriter(w)
	_, _ = fmt.Fprintln(tw, "NAME\tTARGET\tVIA JUMP\tAUTH\tTAGS\tDESCRIPTION")

	for _, s := range servers {
		user := s.User
		if user == "" {
			user = "root"
		}
		target := fmt.Sprintf("%s@%s", user, s.Host)
		if s.Port > 0 && s.Port != 22 {
			target = fmt.Sprintf("%s:%d", target, s.Port)
		}

		var authMethod string
		switch {
		case secret.Is1PRef(s.KeyPath) || secret.Is1PRef(s.Password):
			// Transitional: servers.yaml has not been migrated yet, and the
			// runtime refuses op:// references. Point at the fix rather than
			// dumping the URI into the table.
			authMethod = "legacy 1password ref"
		case s.KeyPath != "":
			if isManagedKey(s.KeyPath) {
				authMethod = "key (managed)"
			} else {
				authMethod = fmt.Sprintf("key (%s)", formatKeyDisplay(s.KeyPath))
			}
			if s.Password != "" {
				authMethod += " + password"
			}
		case s.Password != "":
			authMethod = "password"
		default:
			authMethod = "default key"
		}

		jumpStr := "-"
		if s.JumpHost != "" {
			jumpStr = s.JumpHost
		}

		tagsStr := formatTagsAndLabels(s)

		descStr := s.Description
		if descStr == "" {
			descStr = "-"
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			s.Name, target, jumpStr, authMethod, tagsStr, descStr)
	}
	return tw.Flush()
}

var serverInfoCmd = &cobra.Command{
	Use:   "info <name>",
	Short: "采集服务器的系统、硬件与 Docker 状态",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		store := server.NewDefaultStore()
		srv, err := store.Get(name)
		if err != nil {
			return err
		}

		if srv.JumpHost != "" {
			fmt.Printf("🔍 Probing system information for %s (%s via %s)...\n", srv.Name, srv.Address(), srv.JumpHost)
		} else {
			fmt.Printf("🔍 Probing system information for %s (%s)...\n", srv.Name, srv.Address())
		}
		exec := newSingleServerSSHExecutor(store, cmd.InOrStdin(), cmd.OutOrStdout())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		var outBuf bytes.Buffer
		script := server.BuildInfoProbeScript()
		res, err := exec.Execute(ctx, executor.NewServerTarget(*srv), "probe-info", script, &outBuf)
		if err != nil {
			return fmt.Errorf("❌ Failed to inspect server %q: %w", name, err)
		}
		if !res.Success {
			return fmt.Errorf("❌ Probe script failed on %q: %v", name, res.Error)
		}

		outputStr := outBuf.String()
		if strings.TrimSpace(outputStr) == "" || !strings.Contains(outputStr, "---OS_RELEASE---") {
			trimmed := strings.TrimSpace(outputStr)
			if trimmed == "" {
				return fmt.Errorf("❌ Probe script returned empty output for %q. Please check server status and retry", name)
			}
			return fmt.Errorf("❌ Probe script returned unexpected output for %q:\n%s", name, trimmed)
		}

		info := server.ParseInfo(srv.Name, srv.Address(), outputStr)
		info.FormatBox(os.Stdout)
		return nil
	},
}

var serverTestCmd = &cobra.Command{
	Use:   "test <name>",
	Short: "测试服务器的 SSH 连通性",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		store := server.NewDefaultStore()
		srv, err := store.Get(name)
		if err != nil {
			return err
		}

		if srv.JumpHost != "" {
			fmt.Printf("Connecting to %s (%s via jump host %s)...\n", srv.Name, srv.Address(), srv.JumpHost)
		} else {
			fmt.Printf("Connecting to %s (%s)...\n", srv.Name, srv.Address())
		}
		exec := newSingleServerSSHExecutor(store, cmd.InOrStdin(), cmd.OutOrStdout())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		rtt, banner, err := exec.Test(ctx, executor.NewServerTarget(*srv))
		if err != nil {
			if isManagedKey(srv.KeyPath) {
				fmt.Printf("💡 Note: This server uses an OpsPulse-managed key (%s).\n", srv.KeyPath)
				fmt.Printf("   If the key is invalid, run 'ops server set %s --key <new_path>' to replace, or 'ops server remove %s' to clean up.\n", srv.Name, srv.Name)
			}
			return fmt.Errorf("❌ Connection failed: %w", err)
		}

		fmt.Printf("✅ Connection successful!\n")
		fmt.Printf("   Latency : %.2f ms\n", float64(rtt.Microseconds())/1000.0)
		fmt.Printf("   System  : %s\n", banner)
		return nil
	},
}

var (
	removeKeepKey bool
	removeYes     bool
)

var serverRemoveCmd = &cobra.Command{
	Use:     "remove <name>",
	Aliases: []string{"rm", "delete"},
	Short:   "从服务器清单中删除服务器",
	Long: `从 servers.yaml 中删除一条服务器条目。

删除条目的同时还会删除 OpsPulse 为该机托管的私钥文件，除非指定 --keep-key，
或仍有其他服务器引用同一把密钥。

仍有备份作业引用该服务器时，会先打印一条警告，并在交互式 shell 中追加一次确认：
该作业会继续使用自己的清单运行到下次执行，因此引用永远不会挡住删除。

示例：
  ops server remove old-vps             # 交互确认后删除
  ops server remove old-vps --yes       # 跳过确认提示
  ops server remove old-vps --keep-key  # 保留磁盘上托管的私钥`,
	Args: cobra.ExactArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		name := args[0]
		store := server.NewDefaultStore()
		srv, err := store.Get(name)
		if err != nil {
			return err
		}

		dependents, depErr := store.GetDependents(name)
		if depErr == nil && len(dependents) > 0 {
			var depNames []string
			for _, d := range dependents {
				depNames = append(depNames, d.Name)
			}
			return fmt.Errorf("cannot remove server %q: %d server(s) depend on it as a jump host (%s). Please remove or reconfigure them first",
				name, len(dependents), strings.Join(depNames, ", "))
		}

		check := loadBackupRefCheck(backup.NewDefaultStore(), asset.NewDefaultStore())
		referencingJobs := check.jobsReferencingServer(name)
		warnBackupRefCheck(os.Stderr, check, referencingJobs, fmt.Sprintf("server %q", name))

		if err := confirmServerRemoval(os.Stdin, os.Stdout, *srv, removeKeepKey, removeYes, stdinIsInteractive()); err != nil {
			return err
		}
		if err := confirmReferencingJobs(os.Stdin, os.Stdout, fmt.Sprintf("server %q", name), referencingJobs, removeYes, stdinIsInteractive()); err != nil {
			return err
		}

		// The inventory entry goes first: a failed write must never leave the
		// entry pointing at a private key that is already gone.
		if err := store.Delete(name); err != nil {
			if srv.KeyPath != "" {
				return fmt.Errorf("remove server %q from inventory: %w (private key %s was not deleted)", name, err, srv.KeyPath)
			}
			return fmt.Errorf("remove server %q from inventory: %w", name, err)
		}
		if err := CleanupManagedKeyWithRefCheck(os.Stdout, store, srv.Name, srv.KeyPath, removeKeepKey); err != nil {
			// The user asked for the entry to go, and it is gone; a key file
			// that outlives it is a leftover, not a reason to report failure.
			fmt.Fprintf(os.Stderr, "⚠️  Server %q was removed, but its private key %s was not deleted: %v\n", name, srv.KeyPath, err)
		}
		if srv.KeyPath != "" {
			fmt.Printf("✅ Server %q removed successfully from inventory (private key: %s).\n", name, srv.KeyPath)
		} else {
			fmt.Printf("✅ Server %q removed successfully from inventory.\n", name)
		}
		return nil
	},
}

var serverRenameCmd = &cobra.Command{
	Use:   "rename <old-name> <new-name>",
	Short: "重命名服务器并同步跳板机与备份引用",
	Long: `重命名 servers.yaml 中的服务器。

名称修改和所有 jump_host 引用会在同一次清单写入中完成，因此作为跳板机的
服务器改名后，依赖它的内网机器仍能解析到新名称。backups.yaml 中引用旧名称
的备份作业也会同步更新；如果备份配置无法写入，服务器清单会回滚。

名称规则与 ops server add 相同：只允许 ASCII 字母、数字和中划线，下划线会
自动改写为中划线。私钥文件不会移动，清单中的 key_path 保持不变。

示例：
  ops server rename amd2 oracle-amd2`,
	Args: cobra.ExactArgs(2),
	RunE: func(_ *cobra.Command, args []string) error {
		oldName := args[0]
		newName := server.NormalizeServerName(args[1])
		if newName != args[1] {
			fmt.Printf("ℹ️  Server name %q contains underscores; using %q instead.\n", args[1], newName)
		}

		store := server.NewDefaultStore()
		dependents, err := store.Rename(oldName, newName)
		if err != nil {
			return fmt.Errorf("rename server %q to %q: %w", oldName, newName, err)
		}

		jobs, err := backup.NewDefaultStore().RenameServerReferences(oldName, newName)
		if err != nil {
			if _, rollbackErr := store.Rename(newName, oldName); rollbackErr != nil {
				return fmt.Errorf("update backup job references: %w; rollback of servers.yaml also failed: %v", err, rollbackErr)
			}
			return fmt.Errorf("update backup job references: %w; server rename was rolled back", err)
		}

		fmt.Printf("✅ Server %q renamed to %q.\n", oldName, newName)
		if len(dependents) > 0 {
			names := make([]string, 0, len(dependents))
			for _, srv := range dependents {
				names = append(names, srv.Name)
			}
			fmt.Printf("🔗 Updated jump host reference(s): %s\n", strings.Join(names, ", "))
		}
		if len(jobs) > 0 {
			fmt.Printf("🗂️  Updated backup job reference(s): %s\n", strings.Join(jobs, ", "))
		}
		return nil
	},
}

// backupRefCheck is the best-effort scan of the backup inventory performed
// before a destructive removal.
//
// Neither file is trusted: removing a broken inventory entry has to stay
// possible, so a config that cannot be read or parsed downgrades this check to
// a warning rather than failing the command. Warnings is empty when both files
// were consulted successfully.
type backupRefCheck struct {
	Jobs     []backup.Job
	Warnings []string
}

// loadBackupRefCheck reads backups.yaml and assets.yaml for reference checks.
func loadBackupRefCheck(backupStore *backup.Store, assetStore *asset.Store) backupRefCheck {
	var check backupRefCheck
	if jobs, err := backupStore.List(); err != nil {
		check.Warnings = append(check.Warnings, fmt.Sprintf("could not read %s (%v); backup job references were not checked", backupStore.FilePath(), err))
	} else {
		check.Jobs = jobs
	}
	// assets.yaml is read for its readability alone: a job resolves its paths
	// through it, so an unreadable list means the reference picture above is
	// incomplete and has to be reported as such.
	if _, err := assetStore.List(); err != nil {
		check.Warnings = append(check.Warnings, fmt.Sprintf("could not read %s (%v); asset references were not checked", assetStore.FilePath(), err))
	}
	return check
}

// jobsReferencingServer returns the names of the backup jobs bound to
// serverName through their `server:` field, in file order.
func (c backupRefCheck) jobsReferencingServer(serverName string) []string {
	var names []string
	for _, j := range c.Jobs {
		if j.Server == serverName {
			names = append(names, j.Name)
		}
	}
	return names
}

// jobsReferencingAsset returns the names of the backup jobs that list assetID
// under `assets:`, in file order.
func (c backupRefCheck) jobsReferencingAsset(assetID string) []string {
	var names []string
	for _, j := range c.Jobs {
		for _, id := range j.Assets {
			if id == assetID {
				names = append(names, j.Name)
				break
			}
		}
	}
	return names
}

// warnBackupRefCheck reports, without blocking, what the scan found. A backup
// job that references what is removed only fails at its next run, and its
// reference is trivially repairable, so it is never treated like the jump host
// dependency that blocks the removal outright.
func warnBackupRefCheck(out io.Writer, check backupRefCheck, jobNames []string, what string) {
	for _, warning := range check.Warnings {
		_, _ = fmt.Fprintf(out, "⚠️  %s\n", warning)
	}
	if len(jobNames) == 0 {
		return
	}
	_, _ = fmt.Fprintf(out, "⚠️  %d backup job(s) still reference %s and will fail until reconfigured: %s\n",
		len(jobNames), what, strings.Join(jobNames, ", "))
}

// confirmReferencingJobs asks for a second, reference-specific confirmation in
// an interactive shell. --yes answers it as well, and a non-interactive shell
// is already refused by confirmServerRemoval, so this gate can only ever add a
// question — it never makes a scripted removal fail.
func confirmReferencingJobs(in io.Reader, out io.Writer, what string, jobNames []string, yes, interactive bool) error {
	if len(jobNames) == 0 || yes || !interactive {
		return nil
	}
	prompt := fmt.Sprintf("⚠️  %d backup job(s) still reference %s (%s) and will fail until reconfigured.\nRemove anyway? [y/N]: ",
		len(jobNames), what, strings.Join(jobNames, ", "))
	if !promptConfirm(in, out, prompt, false) {
		return fmt.Errorf("removal cancelled by user")
	}
	return nil
}

// confirmServerRemoval gates a removal that drops the inventory entry and, with
// it, the managed private key file on disk.
//
// A non-interactive shell is refused rather than prompted at: reading from a
// pipe that never closes would hang a script, and assuming consent would delete
// a key nobody agreed to lose. The I/O and the interactivity verdict are
// parameters so the policy can be tested without a real terminal.
func confirmServerRemoval(in io.Reader, out io.Writer, srv server.Server, keepKey, yes, interactive bool) error {
	if yes {
		return nil
	}
	if !interactive {
		return fmt.Errorf("refusing to remove server %q without confirmation; re-run with --yes to accept this in a non-interactive shell", srv.Name)
	}

	keyNote := "no private key is configured"
	if srv.KeyPath != "" {
		switch {
		case keepKey:
			keyNote = fmt.Sprintf("the private key %s is kept on disk (--keep-key)", srv.KeyPath)
		case isManagedKey(srv.KeyPath):
			keyNote = fmt.Sprintf("the managed private key %s is deleted unless another server still uses it", srv.KeyPath)
		default:
			keyNote = fmt.Sprintf("the private key %s is left on disk (OpsPulse only deletes keys it manages)", srv.KeyPath)
		}
	}

	prompt := fmt.Sprintf("⚠️  Warning: removing server %q drops its inventory entry, and %s.\nAre you sure you want to proceed? [y/N]: ", srv.Name, keyNote)
	if !promptConfirm(in, out, prompt, false) {
		return fmt.Errorf("server removal cancelled by user")
	}
	return nil
}

func completeServerNames(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) != 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	store := server.NewDefaultStore()
	servers, err := store.List()
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	var comps []string
	for _, s := range servers {
		var descParts []string
		user := s.User
		if user == "" {
			user = "root"
		}
		target := fmt.Sprintf("%s@%s", user, s.Host)
		if s.Port > 0 && s.Port != 22 {
			target = fmt.Sprintf("%s:%d", target, s.Port)
		}
		descParts = append(descParts, target)

		if s.JumpHost != "" {
			descParts = append(descParts, fmt.Sprintf("via %s", s.JumpHost))
		}
		if s.Description != "" {
			descParts = append(descParts, s.Description)
		}
		comps = append(comps, fmt.Sprintf("%s\t%s", s.Name, strings.Join(descParts, ", ")))
	}
	return comps, cobra.ShellCompDirectiveNoFileComp
}

func formatKeyDisplay(keyPath string) string {
	if strings.HasPrefix(keyPath, "~") {
		return keyPath
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" && strings.HasPrefix(keyPath, home) {
		rel := strings.TrimPrefix(keyPath, home)
		return "~" + filepath.ToSlash(rel)
	}
	return filepath.Base(keyPath)
}

func formatTagsAndLabels(s server.Server) string {
	var parts []string
	if len(s.Tags) > 0 {
		parts = append(parts, strings.Join(s.Tags, ","))
	}
	lbls := s.FormatLabels()
	if lbls != "-" && lbls != "" {
		parts = append(parts, lbls)
	}
	if s.SkipBatch {
		hasTag := false
		for _, t := range s.Tags {
			if strings.EqualFold(t, "skip-batch") || strings.EqualFold(t, "[skip-batch]") {
				hasTag = true
				break
			}
		}
		if !hasTag {
			parts = append(parts, "[skip-batch]")
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

var serverProtectCmd = &cobra.Command{
	Use:   "protect",
	Short: "使用本地透明加密（DPAPI）保护 servers.yaml 中的所有明文密码",
	Long: `扫描本地 servers.yaml 中的服务器配置，将所有明文密码
通过本地加密（Windows DPAPI 或平台对称加解密）转换为 enc:<base64> 密文格式存盘。

加密后的密文仅当前机器与当前登录用户可解密。日常执行 ops 命令透明解密，
无需手动输入密码或授权弹窗；AI 终端直接读取 servers.yaml 只能获取无意义密文。`,
	Args: cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		store := server.NewDefaultStore()
		servers, err := store.List()
		if err != nil {
			return fmt.Errorf("failed to read servers: %w", err)
		}

		if len(servers) == 0 {
			fmt.Println("No servers configured in servers.yaml.")
			return nil
		}

		protectedCount := 0
		for _, s := range servers {
			if s.Password != "" {
				if err := store.Save(s); err != nil {
					return fmt.Errorf("failed to protect server %q: %w", s.Name, err)
				}
				protectedCount++
			}
		}

		if protectedCount == 0 {
			fmt.Println("All configured servers have no password or are already protected.")
			return nil
		}

		fmt.Printf("🔒 Successfully protected %d server(s) in servers.yaml with local transparent encryption.\n", protectedCount)
		return nil
	},
}

func init() {
	serverRemoveCmd.Flags().BoolVar(&removeKeepKey, "keep-key", false, "不删除磁盘上由 OpsPulse 托管的私钥文件")
	serverRemoveCmd.Flags().BoolVarP(&removeYes, "yes", "y", false, "跳过删除确认提示")

	serverListCmd.Flags().StringVarP(&listFilter, "filter", "f", "", "按 Label（key=val）、Tag 或名称筛选服务器")

	serverInfoCmd.ValidArgsFunction = completeServerNames
	serverTestCmd.ValidArgsFunction = completeServerNames
	serverRemoveCmd.ValidArgsFunction = completeServerNames
	serverRenameCmd.ValidArgsFunction = completeServerNames

	serverCmd.AddCommand(serverListCmd)
	serverCmd.AddCommand(serverInfoCmd)
	serverCmd.AddCommand(serverTestCmd)
	serverCmd.AddCommand(serverRemoveCmd)
	serverCmd.AddCommand(serverRenameCmd)
	serverCmd.AddCommand(serverProtectCmd)

	lsCmd.Flags().StringVarP(&listFilter, "filter", "f", "", "按 Label（key=value）、Tag 或名称筛选服务器")

	testCmd.ValidArgsFunction = completeServerNames
	infoCmd.ValidArgsFunction = completeServerNames

	rootCmd.AddCommand(serverCmd)
	rootCmd.AddCommand(lsCmd)
	rootCmd.AddCommand(testCmd)
	rootCmd.AddCommand(infoCmd)
}

var lsCmd = &cobra.Command{
	Use:   "ls",
	Short: "列出所有已配置的服务器（等价于 ops server list）",
	RunE: func(cmd *cobra.Command, args []string) error {
		return serverListCmd.RunE(cmd, args)
	},
}

var testCmd = &cobra.Command{
	Use:   "test <name>",
	Short: "测试服务器的 SSH 连通性（等价于 ops server test）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return serverTestCmd.RunE(cmd, args)
	},
}

var infoCmd = &cobra.Command{
	Use:   "info <name>",
	Short: "采集服务器的系统、硬件与 Docker 状态（等价于 ops server info）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return serverInfoCmd.RunE(cmd, args)
	},
}

func completePrivateKeyPath(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	var dir, prefix, displayDir string
	isSlash := strings.Contains(toComplete, "/") || !strings.Contains(toComplete, `\`)

	if toComplete == "" {
		dir = "."
		prefix = ""
		displayDir = ""
	} else {
		expanded := expandHome(toComplete)
		if strings.HasSuffix(toComplete, "/") || strings.HasSuffix(toComplete, `\`) {
			dir = strings.TrimRight(expanded, `/\`)
			if dir == "" && (strings.HasPrefix(expanded, "/") || strings.HasPrefix(expanded, `\`)) {
				dir = "/"
			}
			if len(dir) == 2 && dir[1] == ':' {
				dir += `\`
			}
			prefix = ""
			displayDir = strings.TrimRight(toComplete, `/\`)
			if displayDir == "" && (strings.HasPrefix(toComplete, "/") || strings.HasPrefix(toComplete, `\`)) {
				displayDir = "/"
			}
		} else {
			dir = filepath.Dir(expanded)
			if dir == "" {
				dir = "."
			}
			prefix = filepath.Base(expanded)
			if isSlash {
				displayDir = path.Dir(toComplete)
			} else {
				displayDir = filepath.Dir(toComplete)
			}
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}

	if displayDir == "." && !strings.ContainsAny(toComplete, `/\`) {
		displayDir = ""
	}

	completions := make([]string, 0, len(entries))
	hasDir := false

	for _, entry := range entries {
		name := entry.Name()
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			continue
		}

		// Skip hidden files/directories unless prefix explicitly starts with a dot
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(prefix, ".") {
			continue
		}

		if entry.IsDir() {
			hasDir = true
			candidate := name + "/"
			if displayDir != "" {
				if displayDir == "/" {
					candidate = "/" + name + "/"
				} else if isSlash {
					candidate = path.Join(displayDir, name) + "/"
				} else {
					candidate = filepath.Join(displayDir, name) + `\`
				}
			}
			completions = append(completions, candidate)
			continue
		}

		if !isPrivateKeyName(name) {
			continue
		}

		candidate := name
		if displayDir != "" {
			if displayDir == "/" {
				candidate = "/" + name
			} else if isSlash {
				candidate = path.Join(displayDir, name)
			} else {
				candidate = filepath.Join(displayDir, name)
			}
		}
		completions = append(completions, candidate)
	}

	// When user starts from empty, also suggest ~/.ssh/ as a convenient shortcut
	if toComplete == "" {
		completions = append(completions, "~/.ssh/")
		hasDir = true
	}

	directive := cobra.ShellCompDirectiveNoFileComp
	if hasDir {
		directive = cobra.ShellCompDirectiveNoSpace | cobra.ShellCompDirectiveNoFileComp
	}

	return completions, directive
}

func isPrivateKeyName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".pub") {
		return false
	}
	if lower == "known_hosts" || lower == "known_hosts.old" || lower == "authorized_keys" || lower == "config" {
		return false
	}
	ext := filepath.Ext(lower)
	if ext == ".pem" || ext == ".key" || ext == ".rsa" || ext == ".pkcs8" {
		return true
	}
	if strings.HasPrefix(lower, "id_") {
		return true
	}
	if ext == ".txt" || ext == ".json" || ext == ".yaml" || ext == ".yml" || ext == ".md" || ext == ".sh" || ext == ".exe" || ext == ".log" {
		return false
	}
	return true
}
