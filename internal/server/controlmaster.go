package server

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/volcano6/opspulse/internal/config"
)

// ControlMasterDirName is the ~/.ssh subdirectory holding the multiplexing
// sockets. They live in their own directory rather than in ~/.ssh itself so a
// stray socket is never mistaken for user-managed key material.
const ControlMasterDirName = "opspulse-cm"

// ControlPersist is how long an authenticated connection stays reusable after
// the last client detaches. Long enough to cover the usual "connect, look
// around, open a second session" burst, short enough that a forgotten socket
// does not outlive the work.
const ControlPersist = "10m"

// ServerAliveInterval is how often (in seconds) the client sends a keepalive probe.
// This prevents intermediate NAT gateways and firewalls from dropping idle connections.
const ServerAliveInterval = "15"

// ServerAliveCountMax is the number of unanswered keepalive probes before the client
// severs the connection and cleans up the ControlMaster socket.
const ServerAliveCountMax = "3"

// ControlMasterEnabled reports whether connection multiplexing is worth
// injecting on this platform.
//
// Windows' bundled OpenSSH does not implement the unix sockets ControlPath
// needs, so the flags are left out there rather than handed to a client that
// cannot honour them.
//
// Users can also disable connection multiplexing explicitly by setting
// OPSPULSE_SSH_CONTROL_MASTER=0 (or "false"/"off"/"no").
func ControlMasterEnabled() bool {
	if env := os.Getenv("OPSPULSE_SSH_CONTROL_MASTER"); env != "" {
		if env == "0" || strings.EqualFold(env, "false") || strings.EqualFold(env, "off") || strings.EqualFold(env, "no") {
			return false
		}
	}
	return runtime.GOOS != "windows"
}

// ControlMasterDir returns the directory holding the multiplexing sockets.
func ControlMasterDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determine user home directory: %w", err)
	}
	return filepath.Join(home, ".ssh", ControlMasterDirName), nil
}

// ControlMasterPath returns the ControlPath pattern.
//
// The %r/%h/%p tokens keep one socket per user@host:port, so two inventory
// entries that resolve to the same machine reuse a session while a second port
// on that machine does not collide with the first.
func ControlMasterPath() (string, error) {
	dir, err := ControlMasterDir()
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(dir, "%r@%h:%p")), nil
}

// ControlMasterSocketFor returns the concrete filesystem path of the multiplexing
// socket for a given user, host, and port.
func ControlMasterSocketFor(user, host string, port int) (string, error) {
	dir, err := ControlMasterDir()
	if err != nil {
		return "", err
	}
	if user == "" {
		user = "root"
	}
	if port <= 0 {
		port = 22
	}
	return filepath.ToSlash(filepath.Join(dir, fmt.Sprintf("%s@%s:%d", user, host, port))), nil
}

// CleanupControlMaster cleans up any active or stale multiplexing socket for the given target.
// If sshPath is provided, it attempts a graceful 'ssh -O exit' with a short timeout before
// removing the socket file.
func CleanupControlMaster(sshPath, user, host string, port int) error {
	sock, err := ControlMasterSocketFor(user, host, port)
	if err != nil {
		return err
	}
	if _, err := os.Stat(sock); err != nil {
		return nil
	}
	if sshPath != "" {
		dest := host
		if port > 0 && port != 22 {
			dest = fmt.Sprintf("%s:%d", host, port)
		}
		if user != "" {
			dest = fmt.Sprintf("%s@%s", user, dest)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		_ = exec.CommandContext(ctx, sshPath, "-O", "exit", "-S", sock, dest).Run()
	}
	_ = os.Remove(sock)
	return nil
}

// EnsureControlMasterDir creates the socket directory with 0700.
//
// The directory has to exist before ssh runs. Measured on OpenSSH 9.6: when the
// ControlPath's parent is missing, ssh authenticates and then dies with
//
//	unix_listener: cannot bind to path ...: No such file or directory
//
// and exit status 255 - ControlMaster=auto does NOT fall back to a plain
// connection. So a missing directory must mean "omit the flags", never "pass a
// path ssh will fail to bind".
func EnsureControlMasterDir() error {
	if !ControlMasterEnabled() {
		return nil
	}
	dir, err := ControlMasterDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create SSH multiplexing directory %s: %w", dir, err)
	}
	return nil
}

// controlMasterPathIfReady returns the ControlPath only once its directory
// exists.
//
// This is the guard that keeps the feature from making things worse: ssh treats
// an unbindable ControlPath as fatal (see EnsureControlMasterDir), so an absent
// directory has to mean "no multiplexing" rather than "hand ssh a path it will
// die on". Every caller below is argv- or config-shaped and cannot create
// anything, which is why the check lives here and the creation does not.
func controlMasterPathIfReady() (string, bool) {
	if !ControlMasterEnabled() {
		return "", false
	}
	path, err := ControlMasterPath()
	if err != nil {
		return "", false
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		return "", false
	}
	return path, true
}

// ControlMasterArgs returns the -o flags for the system ssh or sftp client, or
// nil when multiplexing is unavailable.
func ControlMasterArgs() []string {
	path, ok := controlMasterPathIfReady()
	if !ok {
		return nil
	}
	return []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + path,
		"-o", "ControlPersist=" + ControlPersist,
		"-o", "ServerAliveInterval=" + ServerAliveInterval,
		"-o", "ServerAliveCountMax=" + ServerAliveCountMax,
		"-o", "TCPKeepAlive=yes",
	}
}

// ControlMasterConfigLines returns the ssh_config equivalent for the exported
// managed block, or nil when multiplexing is unavailable.
func ControlMasterConfigLines() []string {
	path, ok := controlMasterPathIfReady()
	if !ok {
		return nil
	}
	return []string{
		"    ControlMaster auto",
		"    ControlPath " + path,
		"    ControlPersist " + ControlPersist,
		"    ServerAliveInterval " + ServerAliveInterval,
		"    ServerAliveCountMax " + ServerAliveCountMax,
		"    TCPKeepAlive yes",
	}
}

// IsControlMasterActive checks whether an active, responsive ControlMaster socket
// exists for the given user, host, and port. If a stale or unresponsive socket is
// detected, it is cleaned up and false is returned.
func IsControlMasterActive(sshPath, user, host string, port int) bool {
	if !ControlMasterEnabled() {
		return false
	}
	sockPath, err := ControlMasterSocketFor(user, host, port)
	if err != nil {
		return false
	}
	if _, err := os.Stat(sockPath); err != nil {
		return false
	}

	// 1. Fast standard-library check: does the unix socket answer connections?
	conn, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
	if err != nil {
		// Connection refused -> stale socket file from crashed/killed process
		_ = os.Remove(sockPath)
		return false
	}
	_ = conn.Close()

	// 2. The socket is listening. If sshPath is provided, verify that OpenSSH Master responds.
	if sshPath != "" {
		dest := host
		if port > 0 && port != 22 {
			dest = fmt.Sprintf("%s:%d", host, port)
		}
		if user != "" {
			dest = fmt.Sprintf("%s@%s", user, dest)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1000*time.Millisecond)
		defer cancel()
		cmd := exec.CommandContext(ctx, sshPath, "-O", "check", "-S", sockPath, dest)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Master running") {
			_ = CleanupControlMaster(sshPath, user, host, port)
			return false
		}
	}

	return true
}

// BuildControlMasterConnectArgs builds the ssh(1) arguments to establish a background
// ControlMaster session in strictly non-interactive mode (BatchMode=yes, StrictHostKeyChecking=yes).
// It runs 'true' so the foreground ssh process exits immediately after handshake while
// ControlPersist keeps the multiplexing socket alive in the background.
func BuildControlMasterConnectArgs(sockPath string, srv Server, jumpSrv *Server) []string {
	args := []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + sockPath,
		"-o", "ControlPersist=" + ControlPersist,
		"-o", "ServerAliveInterval=" + ServerAliveInterval,
		"-o", "ServerAliveCountMax=" + ServerAliveCountMax,
		"-o", "TCPKeepAlive=yes",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "ConnectTimeout=10",
	}

	if srv.IsLegacySSH() {
		args = append(args,
			"-o", "HostKeyAlgorithms=+ssh-rsa,ssh-dss",
			"-o", "PubkeyAcceptedKeyTypes=+ssh-rsa",
		)
	}
	if jumpSrv != nil {
		args = append(args, "-o", "ProxyCommand="+BuildJumpProxyCommand(jumpSrv))
	}
	if srv.KeyPath != "" {
		expanded := config.ExpandPath(srv.KeyPath)
		args = append(args, "-o", "IdentitiesOnly=yes", "-i", expanded)
	}
	if srv.Port > 0 && srv.Port != 22 {
		args = append(args, "-p", strconv.Itoa(srv.Port))
	}

	user := srv.User
	if user == "" {
		user = "root"
	}
	args = append(args, fmt.Sprintf("%s@%s", user, srv.Host), "true")
	return args
}


