package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/volcano6/opspulse/internal/server"
	"golang.org/x/crypto/ssh"
)

// ErrInvalidTarget is returned when a target does not match the executor's requirements.
var ErrInvalidTarget = errors.New("invalid target for executor")

var (
	inFlightMasterDials sync.Map

	lookPathSSH             = func() (string, error) { return exec.LookPath("ssh") }
	controlMasterEnabled    = server.ControlMasterEnabled
	ensureControlMasterDir  = server.EnsureControlMasterDir
	controlMasterSocketFor  = server.ControlMasterSocketFor
	isControlMasterActive   = server.IsControlMasterActive
	cleanupControlMaster    = server.CleanupControlMaster
	runControlMasterCommand = defaultRunControlMasterCommand
	startControlMasterAsync = defaultStartControlMasterAsync
)

// SSHExecutor handles executing scripts and commands over SSH.
type SSHExecutor struct {
	ConnectTimeout        time.Duration
	ExecuteTimeout        time.Duration
	ServerResolver        func(name string) (*server.Server, error)
	WarnWriter            io.Writer
	UnknownHostKeyHandler UnknownHostKeyHandler
	DisableControlMaster  bool
	SkipControlMasterExec bool
}

// NewSSHExecutor creates a new SSHExecutor with sensible default timeouts.
func NewSSHExecutor() *SSHExecutor {
	return &SSHExecutor{
		ConnectTimeout: 15 * time.Second,
		ExecuteTimeout: 0,
	}
}

// WithDisableControlMaster configures whether SSH ControlMaster reuse and warm-up are disabled.
func (e *SSHExecutor) WithDisableControlMaster(disable bool) *SSHExecutor {
	e.DisableControlMaster = disable
	return e
}

// WithServerResolver sets the server resolver callback and returns the executor.
func (e *SSHExecutor) WithServerResolver(resolver func(name string) (*server.Server, error)) *SSHExecutor {
	e.ServerResolver = resolver
	return e
}

// WithWarnWriter sets the warn writer for host key warnings and audit notices.
func (e *SSHExecutor) WithWarnWriter(w io.Writer) *SSHExecutor {
	e.WarnWriter = w
	return e
}

// WithUnknownHostKeyHandler allows an interactive caller to inspect and
// explicitly trust a host key that is not yet recorded. A nil handler keeps the
// default fail-closed policy.
func (e *SSHExecutor) WithUnknownHostKeyHandler(handler UnknownHostKeyHandler) *SSHExecutor {
	e.UnknownHostKeyHandler = handler
	return e
}

// DialTarget establishes an SSH client connection to the target server, optionally
// tunneling through target.JumpServer via SSH direct-tcpip port forwarding.
// The caller must invoke the returned cleanup function when finished.
func (e *SSHExecutor) DialTarget(ctx context.Context, target Target) (*ssh.Client, func(), error) {
	var safeWarnWriter io.Writer
	if e.WarnWriter != nil {
		safeWarnWriter = NewSyncWriter(e.WarnWriter)
	}
	return e.DialTargetWithWriter(ctx, target, safeWarnWriter)
}

// wrapHandshakeError classifies an ssh.NewClientConn handshake failure.
//
// Authentication rejections (bad key, wrong password, no accepted method) are
// user-credential problems and become *AuthError. Everything else — host key
// verification failures, unsupported algorithm negotiation, banners, mid-
// handshake resets — is a connection/trust problem, not a credential problem,
// and becomes *NetworkError so the user is not sent to fix their keys.
func wrapHandshakeError(user, host string, err error) error {
	if isAuthHandshakeError(err) {
		return &AuthError{User: user, Host: host, Reason: err}
	}
	return &NetworkError{Host: host, Reason: err}
}

// isAuthHandshakeError reports whether a handshake error is an authentication
// rejection rather than a protocol or trust failure.
func isAuthHandshakeError(err error) bool {
	if err == nil {
		return false
	}
	var authErr *ssh.ServerAuthError
	if errors.As(err, &authErr) {
		return true
	}
	// Credential rejections surface only as text: the client never sees the
	// server's *ServerAuthError, and the *disconnectMsg it does receive is
	// unexported, so no sentinel is available for errors.As. Matching is
	// case-insensitive because OpenSSH sshd emits "Too many authentication
	// failures" (auth.c) while x/crypto's server emits the lowercase form.
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unable to authenticate") ||
		strings.Contains(msg, "no supported methods") ||
		strings.Contains(msg, "too many authentication failures") ||
		strings.Contains(msg, "too many authentication attempts")
}

// DialTargetWithWriter establishes an SSH client connection to the target server,
// routing any host key warnings to the provided warnWriter.
func (e *SSHExecutor) DialTargetWithWriter(ctx context.Context, target Target, warnWriter io.Writer) (*ssh.Client, func(), error) {
	if target.Server == nil {
		return nil, nil, fmt.Errorf("%w: SSHExecutor requires a server target", ErrInvalidTarget)
	}
	srv := *target.Server

	targetConfig, err := buildClientConfig(srv, e.ConnectTimeout, warnWriter, e.UnknownHostKeyHandler)
	if err != nil {
		return nil, nil, err
	}

	jumpSrv := target.JumpServer
	if jumpSrv == nil && srv.JumpHost != "" && e.ServerResolver != nil {
		resolved, err := e.ServerResolver(srv.JumpHost)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to resolve jump host %q for server %q: %w", srv.JumpHost, srv.Name, err)
		}
		jumpSrv = resolved
	}

	dialer := net.Dialer{Timeout: e.ConnectTimeout}

	// 1. If Jump Host is configured, establish direct-tcpip tunnel through it
	if jumpSrv != nil {
		jumpConfig, err := buildClientConfig(*jumpSrv, e.ConnectTimeout, warnWriter, e.UnknownHostKeyHandler)
		if err != nil {
			return nil, nil, fmt.Errorf("jump host %s config error: %w", jumpSrv.Name, err)
		}

		jumpConn, err := dialer.DialContext(ctx, "tcp", jumpSrv.Address())
		if err != nil {
			return nil, nil, &NetworkError{Host: jumpSrv.Host, Reason: fmt.Errorf("connect to jump host: %w", err)}
		}

		jumpSSHConn, chans, reqs, err := ssh.NewClientConn(jumpConn, jumpSrv.Address(), jumpConfig)
		if err != nil {
			_ = jumpConn.Close()
			return nil, nil, wrapHandshakeError(jumpSrv.User, jumpSrv.Host, fmt.Errorf("handshake with jump host: %w", err))
		}
		jumpClient := ssh.NewClient(jumpSSHConn, chans, reqs)

		tunnelConn, err := jumpClient.Dial("tcp", srv.Address())
		if err != nil {
			_ = jumpClient.Close()
			return nil, nil, &NetworkError{Host: srv.Host, Reason: fmt.Errorf("open tunnel through jump host %s: %w", jumpSrv.Name, err)}
		}

		targetSSHConn, tChans, tReqs, err := ssh.NewClientConn(tunnelConn, srv.Address(), targetConfig)
		if err != nil {
			_ = tunnelConn.Close()
			_ = jumpClient.Close()
			return nil, nil, wrapHandshakeError(srv.User, srv.Host, err)
		}
		targetClient := ssh.NewClient(targetSSHConn, tChans, tReqs)

		cleanup := func() {
			_ = targetClient.Close()
			_ = tunnelConn.Close()
			_ = jumpClient.Close()
		}
		return targetClient, cleanup, nil
	}

	// 2. Direct connection
	addr := srv.Address()
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, &NetworkError{Host: srv.Host, Reason: err}
	}

	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, targetConfig)
	if err != nil {
		_ = conn.Close()
		return nil, nil, wrapHandshakeError(srv.User, srv.Host, err)
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	cleanup := func() {
		_ = client.Close()
	}
	return client, cleanup, nil
}

// Test checks SSH connectivity and returns latency and system info.
func (e *SSHExecutor) Test(ctx context.Context, target Target) (time.Duration, string, error) {
	return e.TestWithWriter(ctx, target, e.WarnWriter)
}

// TestWithWriter checks SSH connectivity and returns latency and system info,
// routing any host key warnings to the provided warnWriter.
func (e *SSHExecutor) TestWithWriter(ctx context.Context, target Target, warnWriter io.Writer) (time.Duration, string, error) {
	start := time.Now()
	var safeWarnWriter io.Writer
	if warnWriter != nil {
		safeWarnWriter = NewSyncWriter(warnWriter)
	} else if e.WarnWriter != nil {
		safeWarnWriter = NewSyncWriter(e.WarnWriter)
	}

	client, cleanup, err := e.DialTargetWithWriter(ctx, target, safeWarnWriter)
	if err != nil {
		return 0, "", err
	}
	defer cleanup()

	session, err := client.NewSession()
	if err != nil {
		return 0, "", fmt.Errorf("failed to open SSH session: %w", err)
	}
	defer func() { _ = session.Close() }()

	type testOutput struct {
		output []byte
		err    error
	}
	outChan := make(chan testOutput, 1)
	go func() {
		out, runErr := session.Output("uname -srm || ver")
		outChan <- testOutput{output: out, err: runErr}
	}()

	select {
	case <-ctx.Done():
		_ = session.Close()
		return time.Since(start), "", ctx.Err()
	case res := <-outChan:
		duration := time.Since(start)
		if res.err != nil {
			return duration, "", fmt.Errorf("failed to execute test command: %w", res.err)
		}
		return duration, strings.TrimSpace(string(res.output)), nil
	}
}

// Execute runs a script on the remote server, streaming stdout/stderr to outputWriter.
func (e *SSHExecutor) Execute(ctx context.Context, target Target, taskName string, scriptContent string, outputWriter io.Writer) (*Result, error) {
	if e.ExecuteTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, e.ExecuteTimeout)
		defer cancel()
	}

	startTime := time.Now()
	res := &Result{
		ServerName: target.Name,
		Template:   taskName,
		StartTime:  startTime,
	}

	if target.Server == nil {
		res.Error = fmt.Errorf("%w: SSHExecutor requires a server target", ErrInvalidTarget)
		res.finish(startTime)
		return res, res.Error
	}
	srv := *target.Server
	scriptContent = normalizeScriptLineEndings(scriptContent)

	if !e.DisableControlMaster && !e.SkipControlMasterExec {
		handled, cmRes, cmErr := e.executeViaControlMaster(ctx, srv, taskName, scriptContent, outputWriter, startTime)
		if handled {
			return cmRes, cmErr
		}
	}

	var safeWarnWriter io.Writer
	if e.WarnWriter != nil {
		safeWarnWriter = NewSyncWriter(e.WarnWriter)
	} else if outputWriter != nil {
		safeWarnWriter = NewSyncWriter(outputWriter)
	}

	client, cleanup, err := e.DialTargetWithWriter(ctx, target, safeWarnWriter)
	if err != nil {
		res.Error = err
		res.finish(startTime)
		return res, err
	}
	defer cleanup()

	if !e.DisableControlMaster && controlMasterEnabled() {
		e.TriggerControlMasterAsync(target)
	}

	session, err := client.NewSession()
	if err != nil {
		sessErr := fmt.Errorf("failed to open session: %w", err)
		res.Error = sessErr
		res.finish(startTime)
		return res, sessErr
	}
	defer func() { _ = session.Close() }()

	// Stream stdout and stderr thread-safely (prevent data race on shared bytes.Buffer).
	// Keep a private copy of stderr so the bash preflight can be distinguished
	// from a user script that happens to exit with the same status.
	var remoteStderr bytes.Buffer
	if outputWriter != nil {
		safeOutWriter := NewSyncWriter(outputWriter)
		session.Stdout = safeOutWriter
		session.Stderr = io.MultiWriter(safeOutWriter, &remoteStderr)
	} else {
		session.Stderr = &remoteStderr
	}

	execCmd, stdin := remoteShellCommand(scriptContent)
	session.Stdin = stdin

	execErrChan := make(chan error, 1)
	go func() {
		execErrChan <- session.Run(execCmd)
	}()

	// Wait for execution or context cancellation
	select {
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGTERM)
		_ = session.Close()
		res.finish(startTime)
		res.Error = ctx.Err()
		return res, ctx.Err()
	case runErr := <-execErrChan:
		if runErr != nil {
			var exitErr *ssh.ExitError
			if errors.As(runErr, &exitErr) {
				return classifyExecutionExit(res, srv.Name, taskName, exitErr.ExitStatus(), remoteStderr.String(), startTime)
			}
			res.Error = runErr
			res.finish(startTime)
			return res, runErr
		}

		res.Success = true
		res.ExitCode = 0
		res.finish(startTime)
		return res, nil
	}
}

func classifyExecutionExit(res *Result, srvName, taskName string, exitCode int, stderrStr string, startTime time.Time) (*Result, error) {
	res.ExitCode = exitCode
	if exitCode == remoteBashUnavailableExitCode && strings.Contains(stderrStr, remoteBashUnavailableMarker) {
		bashErr := &BashUnavailableError{Target: srvName}
		res.Error = bashErr
		res.finish(startTime)
		return res, bashErr
	}
	execError := &ExecutionError{
		ExitCode: exitCode,
		Server:   srvName,
		Message:  fmt.Sprintf("script '%s' exited with code %d", taskName, exitCode),
	}
	res.Error = execError
	res.finish(startTime)
	return res, execError
}

func (e *SSHExecutor) executeViaControlMaster(ctx context.Context, srv server.Server, taskName, scriptContent string, outputWriter io.Writer, startTime time.Time) (bool, *Result, error) {
	if !controlMasterEnabled() {
		return false, nil, nil
	}
	if err := srv.RejectLegacy1PRefs(); err != nil {
		res := &Result{ServerName: srv.Name, Template: taskName, StartTime: startTime, Error: err}
		res.finish(startTime)
		return true, res, err
	}

	sshPath, err := lookPathSSH()
	if err != nil {
		return false, nil, nil
	}
	sockPath, err := controlMasterSocketFor(srv.User, srv.Host, srv.Port)
	if err != nil {
		return false, nil, nil
	}
	if !isControlMasterActive(sshPath, srv.User, srv.Host, srv.Port) {
		return false, nil, nil
	}

	execCmd, stdin := remoteShellCommand(scriptContent)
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
	args = append(args, fmt.Sprintf("%s@%s", user, srv.Host), execCmd)

	var remoteStderr bytes.Buffer
	var stdout, stderr io.Writer
	if outputWriter != nil {
		safeOut := NewSyncWriter(outputWriter)
		stdout = safeOut
		stderr = io.MultiWriter(safeOut, &remoteStderr)
	} else {
		stdout = io.Discard
		stderr = &remoteStderr
	}

	exitCode, runErr := runControlMasterCommand(ctx, sshPath, args, stdin, stdout, stderr)
	if runErr == nil {
		res := &Result{
			ServerName: srv.Name,
			Template:   taskName,
			StartTime:  startTime,
			Success:    true,
			ExitCode:   0,
		}
		res.finish(startTime)
		return true, res, nil
	}

	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res := &Result{ServerName: srv.Name, Template: taskName, StartTime: startTime, Error: ctx.Err()}
		res.finish(startTime)
		return true, res, ctx.Err()
	}

	if exitCode == 255 && isStaleControlSocketError(remoteStderr.String()) {
		_ = cleanupControlMaster(sshPath, srv.User, srv.Host, srv.Port)
		return false, nil, nil
	}

	if exitCode > 0 {
		res := &Result{ServerName: srv.Name, Template: taskName, StartTime: startTime}
		classifiedRes, classifiedErr := classifyExecutionExit(res, srv.Name, taskName, exitCode, remoteStderr.String(), startTime)
		return true, classifiedRes, classifiedErr
	}

	return false, nil, nil
}

// TriggerControlMasterAsync asynchronously establishes a background SSH ControlMaster
// session for key-authenticated targets when multiplexing is enabled and no socket is active.
func (e *SSHExecutor) TriggerControlMasterAsync(target Target) {
	if e.DisableControlMaster || !controlMasterEnabled() || target.Server == nil {
		return
	}
	srv := *target.Server
	if err := srv.RejectLegacy1PRefs(); err != nil {
		return
	}
	// Password-only targets cannot establish a silent non-interactive BatchMode master.
	if srv.Password != "" && srv.KeyPath == "" {
		return
	}

	jumpSrv := target.JumpServer
	if jumpSrv == nil && srv.JumpHost != "" && e.ServerResolver != nil {
		resolved, err := e.ServerResolver(srv.JumpHost)
		if err != nil {
			return
		}
		jumpSrv = resolved
	}
	if jumpSrv != nil {
		if err := jumpSrv.RejectLegacy1PRefs(); err != nil {
			return
		}
		if jumpSrv.Password != "" && jumpSrv.KeyPath == "" {
			return
		}
	}

	sshPath, err := lookPathSSH()
	if err != nil {
		return
	}
	if err := ensureControlMasterDir(); err != nil {
		return
	}
	sockPath, err := controlMasterSocketFor(srv.User, srv.Host, srv.Port)
	if err != nil {
		return
	}

	if _, loaded := inFlightMasterDials.LoadOrStore(sockPath, struct{}{}); loaded {
		return
	}

	args := server.BuildControlMasterConnectArgs(sockPath, srv, jumpSrv)
	if err := startControlMasterAsync(sshPath, sockPath, args); err != nil {
		inFlightMasterDials.Delete(sockPath)
	}
}

func isStaleControlSocketError(stderrStr string) bool {
	return strings.Contains(stderrStr, "Control socket") ||
		strings.Contains(stderrStr, "Connection refused") ||
		strings.Contains(stderrStr, "No such file")
}

func defaultRunControlMasterCommand(ctx context.Context, sshPath string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, sshPath, args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), err
	}
	return -1, err
}

func defaultStartControlMasterAsync(sshPath, sockPath string, args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	cmd := exec.CommandContext(ctx, sshPath, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = detachedSysProcAttr()
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	go func() {
		defer cancel()
		defer inFlightMasterDials.Delete(sockPath)
		_ = cmd.Wait()
	}()
	return nil
}

func remoteShellCommand(scriptContent string) (string, io.Reader) {
	// Require bash before execution and automatically elevate with
	// passwordless sudo if the remote session user is non-root. Never fall back
	// to sh: every generated script relies on bash-only semantics.
	//
	// The script always travels over stdin. Inlining it into the command line
	// (base64 or otherwise) would publish its contents - backup scripts carry
	// resolved credentials in their env block - to every process on the target
	// host via ps(1).
	return fmt.Sprintf("if ! command -v bash >/dev/null 2>&1; then echo '%s' >&2; exit %d; fi; if [ \"$(id -u)\" -ne 0 ] && command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then sudo -E bash -s; else bash -s; fi", remoteBashUnavailableMarker, remoteBashUnavailableExitCode), strings.NewReader(scriptContent)
}

const (
	remoteBashUnavailableExitCode = 126
	remoteBashUnavailableMarker   = "OpsPulse: bash is required on the target but was not found in PATH"
)
