package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/volcano6/opspulse/internal/cliutil"
	"github.com/volcano6/opspulse/internal/executor"
	"github.com/volcano6/opspulse/internal/server"
)

var (
	execTimeout         time.Duration
	execFilter          string
	execParallel        string
	execIncludeSkipped  bool
	execNoControlMaster bool
)

var execCmd = &cobra.Command{
	Use:   "exec [server] <command...>",
	Short: "在远端服务器上执行命令",
	Long: `在指定远端服务器上执行任意 shell 命令，或经过滤器在多台服务器上批量执行。

flag 必须写在服务器名之前：服务器名之后的一切都是远程命令，因此
'ops exec vps-1 df -h /' 可直接使用。命令之前仍可加 '--'，用于传递自身包含
--filter 的命令。

示例：
  ops exec vps-1 uptime                           # 单台服务器
  ops exec vps-1 df -h /                          # -h 属于远程命令
  ops exec --filter all "uptime"                  # 全部服务器并发执行
  ops exec --filter "provider=racknerd" "df -h"   # 按 label 或 tag 过滤
  ops exec -f all -j 10 "docker ps -q | wc -l"    # 每次 10 台（默认 5，'unlimited' 不设上限）`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Resolve --parallel before connecting anywhere: a typo should not cost
		// a round trip to the first server. It is validated on the single-server
		// path too, where the flag is accepted but unused.
		parallel, err := cliutil.ParseParallelism(execParallel, cmd.Flags().Changed("parallel"), os.Stderr)
		if err != nil {
			return err
		}

		store := server.NewDefaultStore()
		exec := executor.NewSSHExecutor().
			WithServerResolver(store.Get).
			WithWarnWriter(os.Stderr).
			WithDisableControlMaster(execNoControlMaster)

		if execFilter != "" {
			if len(args) < 1 {
				return errors.New("command is required when using --filter (e.g. ops exec --filter all 'uptime')")
			}
			// --filter takes no server name. A configured name in the first
			// position means both forms were written at once, which would
			// otherwise run the name as part of the remote command.
			if cmd.Flags().ArgsLenAtDash() < 0 {
				if _, err := store.Get(args[0]); err == nil {
					return mixedExecFormsError(args[0])
				}
			}
			commandStr := strings.Join(args, " ")
			return executeFiltered(store, exec, os.Stdout, os.Stderr, execFilter, commandStr, parallel, execTimeout, execIncludeSkipped)
		}

		if len(args) < 2 {
			return errors.New("accepts at least 2 arg(s), received " + strconv.Itoa(len(args)) +
				" (Usage: ops exec <server> <command...> or ops exec --filter <filter> <command...>)")
		}

		serverName := args[0]
		srv, err := store.Get(serverName)
		if err != nil {
			return err
		}

		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()

		return executeSingleServer(ctx, exec, srv, args[1:], os.Stdout, os.Stderr, execTimeout, execNoControlMaster)
	},
}

// executeSingleServer executes a remote command on a single server.
// If ControlMaster connection reuse is possible, it is tried first for near-zero handshake latency.
// Otherwise it falls back to the pure Go SSH executor.
func executeSingleServer(
	ctx context.Context,
	exec *executor.SSHExecutor,
	srv *server.Server,
	commandArgs []string,
	stdout, stderr io.Writer,
	timeout time.Duration,
	noControlMaster bool,
) error {
	if len(commandArgs) == 0 {
		return errors.New("command is required")
	}
	if commandArgs[0] == "--" {
		commandArgs = commandArgs[1:]
		if len(commandArgs) == 0 {
			return errors.New("command is required after '--'")
		}
	} else if hasExecFilterToken(commandArgs) {
		return mixedExecFormsError(srv.Name)
	}

	commandStr := strings.Join(commandArgs, " ")

	if timeout > 0 {
		var cancelTimeout context.CancelFunc
		ctx, cancelTimeout = context.WithTimeout(ctx, timeout)
		defer cancelTimeout()
	}

	if !noControlMaster {
		handled, cmErr := tryControlMasterExec(ctx, srv, commandStr, stdout, stderr)
		if handled {
			return cmErr
		}
	}

	target := executor.NewServerTarget(*srv)
	execToUse := *exec
	if noControlMaster {
		execToUse.DisableControlMaster = true
	} else {
		// tryControlMasterExec already checked for an active ControlMaster socket;
		// skip repeating that check inside Execute while still allowing async warm-up.
		execToUse.SkipControlMasterExec = true
	}
	res, err := execToUse.Execute(ctx, target, "exec", commandStr, stdout)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return fmt.Errorf("execution error on %s: %w", srv.Name, err)
	}
	if !res.Success {
		if res.ExitCode > 0 {
			execErr := &executor.ExecutionError{
				ExitCode: res.ExitCode,
				Server:   srv.Name,
				Message:  fmt.Sprintf("command failed on %s (exit code %d): %v", srv.Name, res.ExitCode, res.Error),
			}
			return fmt.Errorf("command failed on %s (exit code %d): %w", srv.Name, res.ExitCode, execErr)
		}
		return fmt.Errorf("command failed on %s (exit code %d): %v", srv.Name, res.ExitCode, res.Error)
	}
	return nil
}

var serverColors = []string{
	"\033[36m", // Cyan
	"\033[33m", // Yellow
	"\033[32m", // Green
	"\033[35m", // Magenta
	"\033[34m", // Blue
	"\033[96m", // Bright Cyan
	"\033[93m", // Bright Yellow
	"\033[92m", // Bright Green
}

// LinePrefixWriter writes each line with a synchronized, color-coded prefix.
type LinePrefixWriter struct {
	prefix string
	color  string
	out    io.Writer
	mu     *sync.Mutex
	buf    bytes.Buffer
}

// NewLinePrefixWriter creates a LinePrefixWriter writing to out protected by mu.
func NewLinePrefixWriter(prefix, color string, out io.Writer, mu *sync.Mutex) *LinePrefixWriter {
	return &LinePrefixWriter{
		prefix: prefix,
		color:  color,
		out:    out,
		mu:     mu,
	}
}

func (w *LinePrefixWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for _, b := range p {
		w.buf.WriteByte(b)
		if b == '\n' {
			line := w.buf.String()
			w.buf.Reset()
			w.writeFormattedLine(line)
		}
	}
	return len(p), nil
}

func (w *LinePrefixWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.buf.Len() > 0 {
		line := w.buf.String()
		w.buf.Reset()
		if !strings.HasSuffix(line, "\n") {
			line += "\n"
		}
		w.writeFormattedLine(line)
	}
}

func (w *LinePrefixWriter) writeFormattedLine(line string) {
	prefixStr := fmt.Sprintf("[%s] ", w.prefix)
	if w.color != "" {
		prefixStr = fmt.Sprintf("%s[%s]\033[0m ", w.color, w.prefix)
	}
	_, _ = fmt.Fprint(w.out, prefixStr+line)
}

// selectBatchServers filters a server list for batch operations.
// Servers with SkipBatch=true are excluded unless includeSkipped is true.
func selectBatchServers(servers []server.Server, filter string, includeSkipped bool) (targets []server.Server, skipped []string) {
	for _, s := range servers {
		if !s.MatchFilter(filter) {
			continue
		}
		if s.SkipBatch && !includeSkipped {
			skipped = append(skipped, s.Name)
			continue
		}
		targets = append(targets, s)
	}
	return targets, skipped
}

// executeFiltered runs commandStr on every server matched by filter.
//
// out carries the remote commands' own output and nothing else, so it stays safe
// to redirect ('ops exec -f all "cat /etc/nginx/nginx.conf" > conf.txt'). Every
// diagnostic OpsPulse adds itself -- the skipped-servers notice, per-server
// failure lines and the summary -- goes to errOut.
func executeFiltered(store *server.Store, exec executor.Executor, out, errOut io.Writer, filter, commandStr string, parallel int, timeout time.Duration, includeSkipped bool) error {
	allServers, err := store.List()
	if err != nil {
		return err
	}

	targets, skipped := selectBatchServers(allServers, filter, includeSkipped)

	if len(skipped) > 0 {
		fmt.Fprintf(errOut, "ℹ️  Skipped %d server(s) configured with skip_batch: %s (use --include-skipped to run on all)\n",
			len(skipped), strings.Join(skipped, ", "))
	}

	if len(targets) == 0 {
		fmt.Fprintf(errOut, "No servers matched filter %q.\n", filter)
		return nil
	}

	// --parallel is already resolved by the caller (cliutil.ParseParallelism);
	// a raw 0 must never reach the semaphore below, where a zero-sized channel
	// would block every worker forever.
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

	if timeout > 0 {
		var cancelTimeout context.CancelFunc
		ctx, cancelTimeout = context.WithTimeout(ctx, timeout)
		defer cancelTimeout()
	}

	startTime := time.Now()
	var (
		succeeded int32
		failed    int32
		sharedMu  sync.Mutex
		wg        sync.WaitGroup
	)

	sem := make(chan struct{}, parallel)

	for i, srv := range targets {
		wg.Add(1)
		color := serverColors[i%len(serverColors)]

		go func(s server.Server, clr string) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				atomic.AddInt32(&failed, 1)
				return
			}

			writer := NewLinePrefixWriter(s.Name, clr, out, &sharedMu)
			defer writer.Flush()

			target := executor.NewServerTarget(s)

			res, runErr := exec.Execute(ctx, target, "exec-batch", commandStr, writer)
			if runErr != nil || (res != nil && !res.Success) {
				atomic.AddInt32(&failed, 1)
				sharedMu.Lock()
				errMsg := ""
				if runErr != nil {
					errMsg = runErr.Error()
				} else if res != nil && res.Error != nil {
					errMsg = res.Error.Error()
				}
				if clr != "" {
					fmt.Fprintf(errOut, "%s[%s]\033[0m ❌ Command failed: %s\n", clr, s.Name, errMsg)
				} else {
					fmt.Fprintf(errOut, "[%s] ❌ Command failed: %s\n", s.Name, errMsg)
				}
				sharedMu.Unlock()
			} else {
				atomic.AddInt32(&succeeded, 1)
			}
		}(srv, color)
	}

	wg.Wait()
	elapsed := time.Since(startTime)

	fmt.Fprintf(errOut, "\n--> Summary: %d succeeded, %d failed across %d servers (took %.2fs)\n",
		succeeded, failed, len(targets), elapsed.Seconds())

	if failed > 0 {
		return fmt.Errorf("%d server(s) failed during execution", failed)
	}

	return nil
}

func completeExecArgs(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if execFilter != "" {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if len(args) == 0 {
		return completeServerNames(cmd, args, toComplete)
	}
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// mixedExecFormsError reports an invocation that names a server and passes
// --filter at the same time.
//
// The two forms are alternatives, so running either one as written would send
// the command somewhere the user did not ask for: the server name becomes part
// of the remote command, or the filter decides the machines.
func mixedExecFormsError(serverName string) error {
	return fmt.Errorf("'ops exec' takes either a server name or --filter, not both: use 'ops exec %s <command...>' or 'ops exec --filter <filter> <command...>'", serverName)
}

// hasExecFilterToken reports whether a positional argument is OpsPulse's own
// --filter flag rather than part of the remote command.
//
// Only --filter is looked for: it is the one flag whose survival into the
// command changes which servers the command runs on.
func hasExecFilterToken(args []string) bool {
	for _, a := range args {
		if a == "--filter" || strings.HasPrefix(a, "--filter=") {
			return true
		}
	}
	return false
}

// tryControlMasterExec attempts to execute commandStr on srv using an active ControlMaster socket.
// It returns handled=false if ControlMaster is disabled, unavailable, or failed to connect before running,
// signaling the caller to fall back to the standard executor.
func tryControlMasterExec(ctx context.Context, srv *server.Server, commandStr string, stdout, stderr io.Writer) (bool, error) {
	if !server.ControlMasterEnabled() {
		return false, nil
	}
	if err := srv.RejectLegacy1PRefs(); err != nil {
		return false, err
	}

	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		return false, nil
	}

	sockPath, err := server.ControlMasterSocketFor(srv.User, srv.Host, srv.Port)
	if err != nil {
		return false, nil
	}

	if !server.IsControlMasterActive(sshPath, srv.User, srv.Host, srv.Port) {
		return false, nil
	}

	args := buildControlMasterExecArgs(sockPath, *srv, commandStr)
	cmd := exec.CommandContext(ctx, sshPath, args...)
	cmd.Stdout = stdout

	var stderrBuf bytes.Buffer
	if stderr != nil {
		cmd.Stderr = io.MultiWriter(stderr, &stderrBuf)
	} else {
		cmd.Stderr = &stderrBuf
	}

	runErr := cmd.Run()
	if runErr == nil {
		return true, nil
	}

	if errors.Is(ctx.Err(), context.Canceled) {
		return true, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true, fmt.Errorf("execution on %s timed out: %w", srv.Name, ctx.Err())
	}

	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		exitCode := exitErr.ExitCode()
		stderrStr := stderrBuf.String()
		// If ssh failed to connect to the control socket before remote execution, clean up and fall back
		if exitCode == 255 && (strings.Contains(stderrStr, "Control socket") || strings.Contains(stderrStr, "Connection refused") || strings.Contains(stderrStr, "No such file")) {
			_ = server.CleanupControlMaster(sshPath, srv.User, srv.Host, srv.Port)
			return false, nil
		}

		execErr := &executor.ExecutionError{
			ExitCode: exitCode,
			Server:   srv.Name,
			Message:  fmt.Sprintf("command failed on %s (exit code %d)", srv.Name, exitCode),
		}
		return true, fmt.Errorf("command failed on %s (exit code %d): %w", srv.Name, exitCode, execErr)
	}

	return false, nil
}

func buildControlMasterExecArgs(sockPath string, srv server.Server, commandStr string) []string {
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "ControlMaster=no",
		"-S", sockPath,
	}
	if srv.Port > 0 && srv.Port != 22 {
		args = append(args, "-p", strconv.Itoa(srv.Port))
	}
	user := srv.User
	if user == "" {
		user = "root"
	}
	dest := fmt.Sprintf("%s@%s", user, srv.Host)
	args = append(args, dest, commandStr)
	return args
}

func init() {
	execCmd.Flags().DurationVarP(&execTimeout, "timeout", "T", 60*time.Second, "命令执行超时（传 0 禁用超时）")
	execCmd.Flags().StringVarP(&execFilter, "filter", "f", "", "过滤目标服务器（如 'all'、'provider=racknerd' 或 tag）")
	execCmd.Flags().StringVarP(&execParallel, "parallel", "j", "", "服务器并发执行上限（默认 5，'unlimited' 不设上限）")
	execCmd.Flags().BoolVar(&execIncludeSkipped, "include-skipped", false, "批量执行时包含配置了 skip_batch 的服务器")
	execCmd.Flags().BoolVar(&execNoControlMaster, "no-control-master", false, "禁用 ControlMaster 连接复用")
	execCmd.ValidArgsFunction = completeExecArgs
	// Everything after the server name is the remote command, so a command may
	// take arguments that start with '-' without an intervening '--'.
	execCmd.Flags().SetInterspersed(false)
	rootCmd.AddCommand(execCmd)
}
