package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/volcano6/opspulse/internal/asset"
	"github.com/volcano6/opspulse/internal/backup"
	"github.com/volcano6/opspulse/internal/config"
	"github.com/volcano6/opspulse/internal/executor"
	"github.com/volcano6/opspulse/internal/filelock"
	"github.com/volcano6/opspulse/internal/notify"
	"github.com/volcano6/opspulse/internal/scheduler"
	"github.com/volcano6/opspulse/internal/server"
	"github.com/volcano6/opspulse/internal/storage"
)

var (
	daemonRunOnce        bool
	daemonAllowUntracked bool
)

var daemonCmd = &cobra.Command{
	Use:   "daemon",
	Short: "运行后台调度器守护进程，自动执行定时备份",
	Long: `启动 OpsPulse 调度器守护进程，按 $XDG_CONFIG_HOME/opspulse/backups.yaml 中配置的
cron 表达式执行备份作业。

作业执行完毕或出现故障时，按 $XDG_CONFIG_HOME/opspulse/notifications.yaml 的配置
自动分发告警通知。

收到 SIGINT 与 SIGTERM 信号时优雅退出，等待正在执行中的作业完成。

默认 fail-closed：无法把运行记录写入 SQLite 时拒绝执行真实备份，该次作业以失败结束——
--once 下进程退出码非 0，常驻模式则把拒绝与失败写入日志。
仅在明确的应急场景下才使用 --allow-untracked 跳过该保护。

示例：
  ops daemon          # 运行调度器直到被中断
  ops daemon --once   # 按序执行全部定时作业一次后退出`,
	RunE: func(_ *cobra.Command, _ []string) error {
		lockPath := filepath.Join(config.Dir(), "daemon.lock")
		unlock, err := filelock.TryLock(lockPath)
		if err != nil {
			if errors.Is(err, filelock.ErrAlreadyLocked) {
				return fmt.Errorf("another OpsPulse daemon instance is already running (locked by %s)", lockPath)
			}
			return fmt.Errorf("failed to acquire daemon lock: %w", err)
		}
		defer unlock()

		backupStore := backup.NewDefaultStore()
		serverStore := server.NewDefaultStore()
		notifyStore := notify.NewDefaultStore()

		db, err := storage.OpenDefault()
		if err != nil {
			return fmt.Errorf("failed to open database: %w", err)
		}
		defer func() { _ = db.Close() }()

		backupRepo := storage.NewBackupRepo(db)
		assetStore := asset.NewDefaultStore()
		exec := executor.NewSSHExecutor().WithServerResolver(serverStore.Get).WithWarnWriter(os.Stdout)
		runner := backup.NewRunnerWithStores(exec, serverStore, backupRepo, backupStore, assetStore)
		runner.SetAllowUntracked(daemonAllowUntracked)
		dispatcher := notify.NewDispatcher(notifyStore)

		sched := scheduler.New(backupStore, runner, dispatcher, os.Stdout)

		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()

		if daemonRunOnce {
			return sched.RunOnce(ctx)
		}

		return sched.Run(ctx)
	},
}

func init() {
	daemonCmd.Flags().BoolVar(&daemonRunOnce, "once", false, "按序执行全部定时备份作业一次后立即退出")
	daemonCmd.Flags().BoolVar(&daemonAllowUntracked, "allow-untracked", false,
		"应急模式：审计记录无法创建时仍执行备份（结果标记为未审计；--once 下退出码 3）")
	rootCmd.AddCommand(daemonCmd)
}
