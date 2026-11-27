package executor

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/volcano6/opspulse/internal/server"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func saveControlMasterHooks(t *testing.T) {
	t.Helper()
	origLookPath := lookPathSSH
	origEnabled := controlMasterEnabled
	origEnsureDir := ensureControlMasterDir
	origSocketFor := controlMasterSocketFor
	origIsActive := isControlMasterActive
	origCleanup := cleanupControlMaster
	origRunCM := runControlMasterCommand
	origStartAsync := startControlMasterAsync

	t.Cleanup(func() {
		lookPathSSH = origLookPath
		controlMasterEnabled = origEnabled
		ensureControlMasterDir = origEnsureDir
		controlMasterSocketFor = origSocketFor
		isControlMasterActive = origIsActive
		cleanupControlMaster = origCleanup
		runControlMasterCommand = origRunCM
		startControlMasterAsync = origStartAsync
	})
}

func startKeyMockSSHServer(t *testing.T, homeDir, name string) (net.Listener, server.Server) {
	t.Helper()

	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientPriv)
	if err != nil {
		t.Fatal(err)
	}
	clientPEM, err := ssh.MarshalPrivateKey(clientPriv, "opspulse:test")
	if err != nil {
		t.Fatal(err)
	}

	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(sshDir, "id_test_cm")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(clientPEM), 0o600); err != nil {
		t.Fatal(err)
	}

	authorizedKey := string(ssh.MarshalAuthorizedKey(clientSigner.PublicKey()))
	serverConfig := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, pub ssh.PublicKey) (*ssh.Permissions, error) {
			if string(ssh.MarshalAuthorizedKey(pub)) == authorizedKey {
				return nil, nil
			}
			return nil, fmt.Errorf("unauthorized key")
		},
	}
	serverConfig.AddHostKey(hostSigner)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	host, portStr, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portStr)

	khLine := knownhosts.Line([]string{net.JoinHostPort(host, portStr)}, hostSigner.PublicKey()) + "\n"
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(khLine), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := server.Server{
		Name:    name,
		Host:    host,
		Port:    port,
		User:    "root",
		KeyPath: keyPath,
	}

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				sshConn, chans, reqs, err := ssh.NewServerConn(c, serverConfig)
				if err != nil {
					_ = c.Close()
					return
				}
				defer func() { _ = sshConn.Close() }()
				go ssh.DiscardRequests(reqs)
				for newChannel := range chans {
					if newChannel.ChannelType() != "session" {
						_ = newChannel.Reject(ssh.UnknownChannelType, "unknown channel type")
						continue
					}
					channel, requests, err := newChannel.Accept()
					if err != nil {
						continue
					}
					go func(in <-chan *ssh.Request, ch ssh.Channel) {
						defer func() { _ = ch.Close() }()
						for req := range in {
							if req.Type != "exec" {
								_ = req.Reply(false, nil)
								continue
							}
							_ = req.Reply(true, nil)
							scriptBytes, _ := io.ReadAll(ch)
							_, _ = fmt.Fprintf(ch, "FALLBACK_RAN:%s", strings.TrimSpace(string(scriptBytes)))
							_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
							return
						}
					}(requests, channel)
				}
			}(conn)
		}
	}()

	return listener, srv
}

func TestControlMaster_ReusesActiveSocket(t *testing.T) {
	saveControlMasterHooks(t)

	const wantSock = "/tmp/opspulse-test-cm/ubuntu@10.0.0.1:2222"
	controlMasterEnabled = func() bool { return true }
	lookPathSSH = func() (string, error) { return "/usr/bin/ssh", nil }
	controlMasterSocketFor = func(user, host string, port int) (string, error) {
		return wantSock, nil
	}
	isControlMasterActive = func(sshPath, user, host string, port int) bool {
		return sshPath == "/usr/bin/ssh" && user == "ubuntu" && host == "10.0.0.1" && port == 2222
	}

	asyncTriggered := false
	startControlMasterAsync = func(sshPath, sockPath string, args []string) error {
		asyncTriggered = true
		return nil
	}

	var gotArgs []string
	var gotStdin string
	runControlMasterCommand = func(ctx context.Context, sshPath string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		gotArgs = append([]string(nil), args...)
		b, _ := io.ReadAll(stdin)
		gotStdin = string(b)
		_, _ = io.WriteString(stdout, "fast-path-output\n")
		return 0, nil
	}

	execInst := NewSSHExecutor()
	srv := server.Server{Name: "cm-box", Host: "10.0.0.1", Port: 2222, User: "ubuntu"}
	var out bytes.Buffer
	res, err := execInst.Execute(context.Background(), NewServerTarget(srv), "diag", "uname -a", &out)
	if err != nil {
		t.Fatalf("Execute() via ControlMaster unexpected error: %v", err)
	}
	if !res.Success || res.ExitCode != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if asyncTriggered {
		t.Error("ControlMaster reuse should not trigger async dial")
	}
	if out.String() != "fast-path-output\n" {
		t.Errorf("stdout = %q, want 'fast-path-output\\n'", out.String())
	}
	if !strings.Contains(gotStdin, "uname -a") {
		t.Errorf("stdin script = %q, want 'uname -a'", gotStdin)
	}

	joined := strings.Join(gotArgs, " ")
	for _, want := range []string{"-o BatchMode=yes", "-o ControlMaster=no", "-S " + wantSock, "-p 2222", "ubuntu@10.0.0.1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("ControlMaster ssh args missing %q: %v", want, gotArgs)
		}
	}
}

func TestControlMaster_FallbackAndTriggersAsyncWhenMissing(t *testing.T) {
	saveControlMasterHooks(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	listener, srv := startKeyMockSSHServer(t, home, "fallback-box")
	defer func() { _ = listener.Close() }()

	controlMasterEnabled = func() bool { return true }
	lookPathSSH = func() (string, error) { return "/usr/bin/ssh", nil }
	ensureControlMasterDir = func() error { return nil }
	controlMasterSocketFor = func(user, host string, port int) (string, error) {
		return filepath.Join(home, "cm.sock"), nil
	}
	isControlMasterActive = func(sshPath, user, host string, port int) bool {
		return false
	}

	var mu sync.Mutex
	var asyncCalls int
	var asyncArgs []string
	startControlMasterAsync = func(sshPath, sockPath string, args []string) error {
		mu.Lock()
		defer mu.Unlock()
		asyncCalls++
		asyncArgs = append([]string(nil), args...)
		inFlightMasterDials.Delete(sockPath)
		return nil
	}

	execInst := NewSSHExecutor()
	var out bytes.Buffer
	res, err := execInst.Execute(context.Background(), NewServerTarget(srv), "diag", "hostname", &out)
	if err != nil {
		t.Fatalf("Execute() fallback error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected fallback success, got: %+v", res)
	}
	if !strings.Contains(out.String(), "FALLBACK_RAN:hostname") {
		t.Errorf("output = %q, want FALLBACK_RAN:hostname", out.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if asyncCalls != 1 {
		t.Fatalf("asyncCalls = %d, want 1", asyncCalls)
	}
	joined := strings.Join(asyncArgs, " ")
	for _, want := range []string{"-o ControlMaster=auto", "-o ControlPersist=", "-o BatchMode=yes", "-i " + srv.KeyPath, "true"} {
		if !strings.Contains(joined, want) {
			t.Errorf("async connect args missing %q: %v", want, asyncArgs)
		}
	}
}

func TestControlMaster_StaleSocketTriggersCleanupAndFallback(t *testing.T) {
	saveControlMasterHooks(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	listener, srv := startKeyMockSSHServer(t, home, "stale-box")
	defer func() { _ = listener.Close() }()

	controlMasterEnabled = func() bool { return true }
	lookPathSSH = func() (string, error) { return "/usr/bin/ssh", nil }
	ensureControlMasterDir = func() error { return nil }
	controlMasterSocketFor = func(user, host string, port int) (string, error) {
		return filepath.Join(home, "stale.sock"), nil
	}
	isControlMasterActive = func(sshPath, user, host string, port int) bool {
		return true
	}
	runControlMasterCommand = func(ctx context.Context, sshPath string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		_, _ = io.WriteString(stderr, "Control socket connect(/tmp/stale.sock): Connection refused\n")
		return 255, errors.New("exit status 255")
	}

	cleaned := false
	cleanupControlMaster = func(sshPath, user, host string, port int) error {
		cleaned = true
		return nil
	}

	asyncTriggered := false
	startControlMasterAsync = func(sshPath, sockPath string, args []string) error {
		asyncTriggered = true
		inFlightMasterDials.Delete(sockPath)
		return nil
	}

	execInst := NewSSHExecutor()
	var out bytes.Buffer
	res, err := execInst.Execute(context.Background(), NewServerTarget(srv), "diag", "uptime", &out)
	if err != nil {
		t.Fatalf("Execute() stale socket fallback error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected fallback success, got %+v", res)
	}
	if !cleaned {
		t.Error("expected stale socket cleanup to be called")
	}
	if !asyncTriggered {
		t.Error("expected async ControlMaster warm-up after stale socket fallback")
	}
	if !strings.Contains(out.String(), "FALLBACK_RAN:uptime") {
		t.Errorf("output = %q, want FALLBACK_RAN:uptime", out.String())
	}
}

func TestControlMaster_PropagatesExitCodeAndBashUnavailable(t *testing.T) {
	saveControlMasterHooks(t)

	controlMasterEnabled = func() bool { return true }
	lookPathSSH = func() (string, error) { return "/usr/bin/ssh", nil }
	controlMasterSocketFor = func(user, host string, port int) (string, error) {
		return "/tmp/cm.sock", nil
	}
	isControlMasterActive = func(sshPath, user, host string, port int) bool {
		return true
	}

	execInst := NewSSHExecutor()
	srv := server.Server{Name: "cm-err", Host: "10.0.0.9", Port: 22, User: "root"}

	t.Run("non-zero remote exit code becomes ExecutionError", func(t *testing.T) {
		runControlMasterCommand = func(ctx context.Context, sshPath string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
			return 7, errors.New("exit status 7")
		}
		res, err := execInst.Execute(context.Background(), NewServerTarget(srv), "fail", "exit 7", io.Discard)
		var execErr *ExecutionError
		if !errors.As(err, &execErr) || execErr.ExitCode != 7 {
			t.Fatalf("err = %v, want ExecutionError{ExitCode: 7}", err)
		}
		if res.ExitCode != 7 || res.Success {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("missing bash marker becomes BashUnavailableError", func(t *testing.T) {
		runControlMasterCommand = func(ctx context.Context, sshPath string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
			_, _ = io.WriteString(stderr, remoteBashUnavailableMarker+"\n")
			return remoteBashUnavailableExitCode, errors.New("exit status 126")
		}
		_, err := execInst.Execute(context.Background(), NewServerTarget(srv), "bash-check", "echo hi", io.Discard)
		var bashErr *BashUnavailableError
		if !errors.As(err, &bashErr) {
			t.Fatalf("err = %v, want BashUnavailableError", err)
		}
	})
}

func TestControlMaster_SkipsAsyncForPasswordOnlyAndRespectsDisable(t *testing.T) {
	saveControlMasterHooks(t)

	controlMasterEnabled = func() bool { return true }
	lookPathSSH = func() (string, error) { return "/usr/bin/ssh", nil }
	ensureControlMasterDir = func() error { return nil }
	controlMasterSocketFor = func(user, host string, port int) (string, error) {
		return "/tmp/skip.sock", nil
	}

	asyncCalls := 0
	startControlMasterAsync = func(sshPath, sockPath string, args []string) error {
		asyncCalls++
		inFlightMasterDials.Delete(sockPath)
		return nil
	}

	execInst := NewSSHExecutor()
	pwOnly := server.Server{Name: "pw-only", Host: "10.0.0.5", User: "root", Password: "secret"}
	execInst.TriggerControlMasterAsync(NewServerTarget(pwOnly))
	if asyncCalls != 0 {
		t.Errorf("password-only server should not trigger async BatchMode master, got %d calls", asyncCalls)
	}

	disabledExec := NewSSHExecutor().WithDisableControlMaster(true)
	keySrv := server.Server{Name: "key-box", Host: "10.0.0.6", User: "root", KeyPath: "~/.ssh/id_ed25519"}
	disabledExec.TriggerControlMasterAsync(NewServerTarget(keySrv))
	if asyncCalls != 0 {
		t.Errorf("DisableControlMaster should suppress async master dial, got %d calls", asyncCalls)
	}
}

func TestControlMaster_InFlightDeduplication(t *testing.T) {
	saveControlMasterHooks(t)

	const sock = "/tmp/dedup-test.sock"
	inFlightMasterDials.Delete(sock)
	t.Cleanup(func() { inFlightMasterDials.Delete(sock) })

	controlMasterEnabled = func() bool { return true }
	lookPathSSH = func() (string, error) { return "/usr/bin/ssh", nil }
	ensureControlMasterDir = func() error { return nil }
	controlMasterSocketFor = func(user, host string, port int) (string, error) {
		return sock, nil
	}

	asyncCalls := 0
	startControlMasterAsync = func(sshPath, sockPath string, args []string) error {
		asyncCalls++
		// Intentionally leave sock in inFlightMasterDials to simulate in-flight dial
		return nil
	}

	execInst := NewSSHExecutor()
	keySrv := server.Server{Name: "dedup-box", Host: "10.0.0.7", User: "root", KeyPath: "~/.ssh/id_ed25519"}
	execInst.TriggerControlMasterAsync(NewServerTarget(keySrv))
	execInst.TriggerControlMasterAsync(NewServerTarget(keySrv))
	execInst.TriggerControlMasterAsync(NewServerTarget(keySrv))

	if asyncCalls != 1 {
		t.Fatalf("asyncCalls = %d, want 1 due to in-flight deduplication", asyncCalls)
	}
}
