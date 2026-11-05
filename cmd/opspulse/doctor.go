package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/volcano6/opspulse/internal/cliutil"
	"github.com/volcano6/opspulse/internal/doctor"
	"github.com/volcano6/opspulse/internal/executor"
	"github.com/volcano6/opspulse/internal/server"
)

var (
	doctorFilter         string
	doctorParallel       string
	doctorTimeout        time.Duration
	doctorIncludeSkipped bool
)

var doctorCmd = &cobra.Command{
	Use:   "doctor [flags]",
	Short: "巡检集群健康（SSH 延迟、磁盘占用、Docker 状态）",
	Long: `对清单中的服务器执行非侵入式健康巡检。
检查 SSH 连通性、根分区磁盘占用与 Docker 守护进程状态。

示例：
  ops doctor                       # 巡检全部服务器
  ops doctor -f "provider=oracle"  # 巡检指定集群
  ops doctor -j 10                 # 每次 10 台（默认 5，'unlimited' 不设上限）`,
	RunE: func(cmd *cobra.Command, _ []string) error {
		// Resolve --parallel before listing servers so a typo fails immediately.
		parallel, err := cliutil.ParseParallelism(doctorParallel, cmd.Flags().Changed("parallel"), os.Stderr)
		if err != nil {
			return err
		}

		store := server.NewDefaultStore()
		servers, err := store.List()
		if err != nil {
			return err
		}

		targets, skipped := selectBatchServers(servers, doctorFilter, doctorIncludeSkipped)

		if len(skipped) > 0 {
			fmt.Printf("ℹ️  Skipped %d server(s) configured with skip_batch: %s (use --include-skipped to inspect all)\n\n",
				len(skipped), strings.Join(skipped, ", "))
		}

		if len(targets) == 0 {
			if doctorFilter != "" && doctorFilter != "all" {
				fmt.Printf("No servers matched filter %q.\n", doctorFilter)
			} else {
				fmt.Println("No servers configured. Add one using 'ops add <name> <host>'")
			}
			return nil
		}

		// A raw 0 must never reach the semaphore below, where a zero-sized
		// channel would block every probe forever.
		switch {
		case parallel == cliutil.Unlimited:
			parallel = len(targets)
		case parallel <= 0:
			parallel = cliutil.DefaultParallel
		}
		if parallel > len(targets) {
			parallel = len(targets)
		}

		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()

		fmt.Printf("🩺 Running health checks on %d server(s) (concurrency: %d)...\n\n", len(targets), parallel)
		startTime := time.Now()

		results := make([]doctor.ServerHealth, len(targets))
		sem := make(chan struct{}, parallel)
		var wg sync.WaitGroup

		// Batch executor must NEVER inject an UnknownHostKeyHandler to prevent concurrent stdin reads.
		exec := executor.NewSSHExecutor().WithServerResolver(store.Get).WithWarnWriter(os.Stderr)

		for i, srv := range targets {
			wg.Add(1)
			go func(idx int, s server.Server) {
				defer wg.Done()

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					results[idx] = doctor.ServerHealth{
						Name:          s.Name,
						Host:          s.Host,
						Port:          s.Port,
						ReachErr:      ctx.Err(),
						OverallStatus: doctor.StatusUnreachable,
					}
					return
				}

				probeCtx := ctx
				if doctorTimeout > 0 {
					var cancelTimeout context.CancelFunc
					probeCtx, cancelTimeout = context.WithTimeout(ctx, doctorTimeout)
					defer cancelTimeout()
				}

				results[idx] = doctor.InspectServer(probeCtx, s, exec)
			}(i, srv)
		}

		wg.Wait()
		elapsed := time.Since(startTime)

		if err := renderDoctorTable(cmd.OutOrStdout(), results); err != nil {
			return err
		}

		return printDoctorSummary(cmd.OutOrStdout(), results, elapsed)
	},
}

func printDoctorSummary(w io.Writer, results []doctor.ServerHealth, elapsed time.Duration) error {
	var (
		healthyCount, warnCount, critCount, unreachCount int
		unknownKeyCount, mismatchKeyCount                int
		unknownKeyServers                                []string
		mismatchKeyServers                               []string
	)
	for _, r := range results {
		switch r.OverallStatus {
		case doctor.StatusHealthy:
			healthyCount++
		case doctor.StatusWarning:
			warnCount++
		case doctor.StatusCritical:
			critCount++
		case doctor.StatusUnreachable:
			unreachCount++
		case doctor.StatusUnknownHostKey:
			unknownKeyCount++
			unknownKeyServers = append(unknownKeyServers, r.Name)
		case doctor.StatusHostKeyMismatch:
			mismatchKeyCount++
			mismatchKeyServers = append(mismatchKeyServers, r.Name)
		}
	}

	summary := fmt.Sprintf("\n--> Checked %d servers in %.2fs: %d Healthy, %d Warning, %d Critical, %d Unreachable",
		len(results), elapsed.Seconds(), healthyCount, warnCount, critCount, unreachCount)
	if unknownKeyCount > 0 {
		summary += fmt.Sprintf(", %d Unknown Host Key", unknownKeyCount)
	}
	if mismatchKeyCount > 0 {
		summary += fmt.Sprintf(", %d Host Key Mismatch", mismatchKeyCount)
	}
	_, _ = fmt.Fprintln(w, summary)

	if len(unknownKeyServers) > 0 {
		_, _ = fmt.Fprintf(w, "\n⚠️  Server(s) with unrecorded SSH host key (skipped in batch to prevent stdin deadlock):\n")
		for _, name := range unknownKeyServers {
			_, _ = fmt.Fprintf(w, "   - %s: run 'ops test %s' to inspect fingerprint and trust\n", name, name)
		}
		_, _ = fmt.Fprintln(w, "   Or set OPSPULSE_TRUST_NEW_HOST_KEY=1 for non-interactive auto-enrollment.")
	}

	if len(mismatchKeyServers) > 0 {
		_, _ = fmt.Fprintf(w, "\n🚨 Server(s) with MISMATCHED SSH host key (potential MITM attack or OS reinstalled):\n")
		for _, name := range mismatchKeyServers {
			_, _ = fmt.Fprintf(w, "   - %s: run 'ssh-keygen -R <host>' or inspect known_hosts\n", name)
		}
	}

	if critCount > 0 || unreachCount > 0 || unknownKeyCount > 0 || mismatchKeyCount > 0 {
		totalProblems := critCount + unreachCount + unknownKeyCount + mismatchKeyCount
		if unknownKeyCount == 0 && mismatchKeyCount == 0 {
			return fmt.Errorf("cluster health check detected %d critical / unreachable server(s)", totalProblems)
		}
		return fmt.Errorf("cluster health check detected %d critical / unreachable / unverified server(s)", totalProblems)
	}

	return nil
}

func renderDoctorTable(w io.Writer, results []doctor.ServerHealth) error {
	tw := cliutil.NewTabWriter(w)
	_, _ = fmt.Fprintln(tw, "SERVER\tADDRESS\tPING\tDISK (ROOT)\tDOCKER\tSTATUS")
	_, _ = fmt.Fprintln(tw, "------\t-------\t----\t-----------\t------\t------")

	for _, r := range results {
		addr := fmt.Sprintf("%s:%d", r.Host, r.Port)
		if r.Port == 0 || r.Port == 22 {
			addr = r.Host
		}

		ping := r.FormatLatency()
		disk := r.FormatDisk()
		dockerStr := r.FormatDocker()
		status := r.FormatStatus()

		if r.OverallStatus == doctor.StatusUnreachable ||
			r.OverallStatus == doctor.StatusUnknownHostKey ||
			r.OverallStatus == doctor.StatusHostKeyMismatch {
			ping = "-"
			disk = "-"
			dockerStr = "-"
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Name, addr, ping, disk, dockerStr, status)
	}

	return tw.Flush()
}

func init() {
	doctorCmd.Flags().StringVarP(&doctorFilter, "filter", "f", "all", "过滤目标服务器（如 'all'、'provider=oracle' 或 tag）")
	doctorCmd.Flags().StringVarP(&doctorParallel, "parallel", "j", "", "服务器并发探测上限（默认 5，'unlimited' 不设上限）")
	doctorCmd.Flags().DurationVarP(&doctorTimeout, "timeout", "T", 15*time.Second, "单台服务器探测超时")
	doctorCmd.Flags().BoolVar(&doctorIncludeSkipped, "include-skipped", false, "健康巡检时包含配置了 skip_batch 的服务器")

	rootCmd.AddCommand(doctorCmd)
}
