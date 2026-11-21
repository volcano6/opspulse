package sftp

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/volcano6/opspulse/internal/server"
	"github.com/volcano6/opspulse/internal/shellquote"
)

func TestDetectAvailableClients(t *testing.T) {
	clients := DetectAvailableClients()
	// Should not panic, and if sftp or any client is present, return it
	t.Logf("Detected %d clients on %s", len(clients), runtime.GOOS)
	for _, c := range clients {
		t.Logf(" - [%s] %s (%s, GUI=%v)", c.Type, c.Name, c.Path, c.IsGUI)
	}
}

func TestLaunchAsyncReapsWithoutBlocking(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestLaunchAsyncHelperProcess$")
	cmd.Env = append(os.Environ(), "GO_WANT_LAUNCH_ASYNC_HELPER=1")

	started := time.Now()
	done := make(chan struct{})
	if err := launchAsync(cmd, func() { close(done) }); err != nil {
		t.Fatalf("LaunchAsync() error: %v", err)
	}
	if elapsed := time.Since(started); elapsed >= 750*time.Millisecond {
		t.Fatalf("LaunchAsync() blocked for %v", elapsed)
	}
	if cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
		t.Fatal("LaunchAsync() did not detach the child standard streams")
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("LaunchAsync() did not reap the child process within 5 seconds")
	}
	if cmd.ProcessState == nil {
		t.Fatal("LaunchAsync() did not record the child process state")
	}
	if !cmd.ProcessState.Exited() {
		t.Fatalf("child process state = %v, want exited", cmd.ProcessState)
	}
}

func TestLaunchAsyncStartError(t *testing.T) {
	cmd := exec.Command(filepath.Join(t.TempDir(), "missing-launch-async-command"))

	err := LaunchAsync(cmd)
	if err == nil {
		t.Fatal("LaunchAsync() error = nil, want start error")
	}
	if cmd.Process != nil || cmd.ProcessState != nil {
		t.Fatal("LaunchAsync() started or waited for a process after Start failed")
	}
	if cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
		t.Fatal("LaunchAsync() did not preserve detached standard streams after Start failed")
	}
}

func TestLaunchAsyncHelperProcess(_ *testing.T) {
	if os.Getenv("GO_WANT_LAUNCH_ASYNC_HELPER") != "1" {
		return
	}
	time.Sleep(time.Second)
	os.Exit(0)
}

func TestFormatSFTPURL(t *testing.T) {
	tests := []struct {
		name            string
		user            string
		password        string
		host            string
		port            int
		path            string
		includePassword bool
		want            string
	}{
		{
			name:            "Standard user without password",
			user:            "ubuntu",
			password:        "secret",
			host:            "1.2.3.4",
			port:            22,
			path:            "/var/www",
			includePassword: false,
			want:            "sftp://ubuntu@1.2.3.4:22/var/www",
		},
		{
			name:            "Standard user with password",
			user:            "root",
			password:        "p@ss:word",
			host:            "192.168.1.10",
			port:            2222,
			path:            "/home/root",
			includePassword: true,
			want:            "sftp://root:p%40ss%3Aword@192.168.1.10:2222/home/root",
		},
		{
			name:            "IPv6 host",
			user:            "admin",
			password:        "",
			host:            "2001:db8::1",
			port:            22,
			path:            "/etc",
			includePassword: false,
			want:            "sftp://admin@[2001:db8::1]:22/etc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatSFTPURL(tt.user, tt.password, tt.host, tt.port, tt.path, tt.includePassword)
			if got != tt.want {
				t.Errorf("formatSFTPURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildLaunchCommand(t *testing.T) {
	srv := server.Server{
		Name:     "web-prod",
		Host:     "10.0.0.1",
		Port:     2200,
		User:     "deploy",
		Password: "secret-password",
		KeyPath:  "/home/user/.ssh/id_ed25519",
	}

	t.Run("WinSCP with key path", func(t *testing.T) {
		client := ClientInfo{Type: ClientWinSCP, Name: "WinSCP", Path: "winscp.exe"}
		cmd, err := BuildLaunchCommand(client, srv, nil, "/var/log")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cmd.Args) < 3 {
			t.Fatalf("expected at least 3 args, got %v", cmd.Args)
		}
		if cmd.Args[1] != "sftp://deploy@10.0.0.1:2200/var/log" {
			t.Errorf("unexpected URL arg: %s", cmd.Args[1])
		}
		expectedKeyArg := "/privatekey=" + filepath.Clean(srv.KeyPath)
		if cmd.Args[2] != expectedKeyArg {
			t.Errorf("unexpected key arg: %s, want %s", cmd.Args[2], expectedKeyArg)
		}
	})

	t.Run("Xftp with password is refused", func(t *testing.T) {
		srvPass := server.Server{
			Name:     "web-pass",
			Host:     "10.0.0.2",
			Port:     22,
			User:     "root",
			Password: "mysecret",
		}
		client := ClientInfo{Type: ClientXftp, Name: "Xftp", Path: "xftp.exe", IsGUI: true}
		_, err := BuildLaunchCommand(client, srvPass, nil, "/root")
		if err == nil {
			t.Fatal("expected password-only GUI launch to be refused")
		}
		for _, want := range []string{"--cli", "ops cp", "command line"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %q", err, want)
			}
		}
	})

	t.Run("FileZilla", func(t *testing.T) {
		client := ClientInfo{Type: ClientFileZilla, Name: "FileZilla", Path: "filezilla"}
		cmd, err := BuildLaunchCommand(client, srv, nil, "/srv/app")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cmd.Args) < 2 || !strings.HasPrefix(cmd.Args[1], "sftp://") {
			t.Errorf("unexpected args for FileZilla: %v", cmd.Args)
		}
	})

	t.Run("Cyberduck macOS", func(t *testing.T) {
		client := ClientInfo{Type: ClientCyberduck, Name: "Cyberduck", Path: "/Applications/Cyberduck.app"}
		cmd, err := BuildLaunchCommand(client, srv, nil, "/srv/app")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cmd.Args[0] != "open" || cmd.Args[1] != "-a" || cmd.Args[2] != "Cyberduck" {
			t.Errorf("unexpected args for Cyberduck: %v", cmd.Args)
		}
	})

	t.Run("OpenSSH CLI", func(t *testing.T) {
		client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}
		cmd, err := BuildLaunchCommand(client, srv, nil, "/var/www")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Expect: sftp -P 2200 -i <key> deploy@10.0.0.1:/var/www
		argsStr := strings.Join(cmd.Args, " ")
		if !strings.Contains(argsStr, "-P 2200") {
			t.Errorf("missing -P 2200 in args: %s", argsStr)
		}
		if !strings.Contains(argsStr, "-i ") {
			t.Errorf("missing -i in args: %s", argsStr)
		}
		// Without this, an ssh-agent offering keys the user never chose can
		// exhaust the server's authentication attempts before the real key.
		if !strings.Contains(argsStr, "-o IdentitiesOnly=yes") {
			t.Errorf("missing IdentitiesOnly in args: %s", argsStr)
		}
		if !strings.Contains(argsStr, "deploy@10.0.0.1:/var/www") {
			t.Errorf("missing target in args: %s", argsStr)
		}
		// Options must precede the destination, otherwise sftp reads them as a
		// remote path.
		if strings.Index(argsStr, "deploy@10.0.0.1") < strings.Index(argsStr, "-i ") {
			t.Errorf("destination precedes options in args: %s", argsStr)
		}
	})
}

func TestBuildLaunchCommandGUIOmitsPasswordWhenKeyIsConfigured(t *testing.T) {
	t.Setenv("OPSPULSE_WINDOWS_USER_HOME", t.TempDir())
	srv := server.Server{
		Name:     "web-prod",
		Host:     "10.0.0.1",
		Port:     2200,
		User:     "deploy",
		Password: "secret-password",
		KeyPath:  filepath.Join(t.TempDir(), "id_ed25519"),
	}
	if err := os.WriteFile(srv.KeyPath, []byte("test key"), 0o600); err != nil {
		t.Fatalf("write test key: %v", err)
	}

	for _, client := range []ClientInfo{
		{Type: ClientWinSCP, Name: "WinSCP", Path: "winscp.exe", IsGUI: true},
		{Type: ClientXftp, Name: "Xftp", Path: "xftp.exe", IsGUI: true},
		{Type: ClientFileZilla, Name: "FileZilla", Path: "filezilla", IsGUI: true},
	} {
		t.Run(client.Name, func(t *testing.T) {
			cmd, err := BuildLaunchCommand(client, srv, nil, "/var/log")
			if err != nil {
				t.Fatalf("BuildLaunchCommand() error: %v", err)
			}
			if args := strings.Join(cmd.Args, " "); strings.Contains(args, srv.Password) {
				t.Errorf("GUI args expose the inventory password: %s", args)
			}
		})
	}
}

func TestBuildLaunchCommandRejectsLegacy1PRefs(t *testing.T) {
	client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}

	t.Run("op:// key path", func(t *testing.T) {
		srv := server.Server{
			Name:    "legacy-key",
			Host:    "10.0.0.3",
			Port:    22,
			User:    "deploy",
			KeyPath: "op://Vault/Item/private_key",
		}
		_, err := BuildLaunchCommand(client, srv, nil, "/var/log")
		if err == nil {
			t.Fatal("expected error for op:// key path, got nil")
		}
		if !strings.Contains(err.Error(), "ops 1p restore") {
			t.Errorf("expected error to point at 'ops 1p restore', got: %v", err)
		}
	})

	t.Run("op:// password", func(t *testing.T) {
		srv := server.Server{
			Name:     "legacy-pass",
			Host:     "10.0.0.4",
			Port:     22,
			User:     "root",
			Password: "op://Vault/Item/password",
		}
		_, err := BuildLaunchCommand(client, srv, nil, "/root")
		if err == nil {
			t.Fatal("expected error for op:// password, got nil")
		}
		if !strings.Contains(err.Error(), "ops 1p restore") {
			t.Errorf("expected error to point at 'ops 1p restore', got: %v", err)
		}
	})
}

func TestBuildLaunchCommandOpenSSHReusesControlMaster(t *testing.T) {
	if !server.ControlMasterEnabled() {
		t.Skip("connection multiplexing is disabled on this platform")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}
	srv := server.Server{Name: "web", Host: "10.0.0.1", Port: 22, User: "deploy"}

	// Before the socket directory exists the flags are withheld: ssh and sftp
	// fail outright on a ControlPath they cannot bind.
	cmd, err := BuildLaunchCommand(client, srv, nil, "/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if argsStr := strings.Join(cmd.Args, " "); strings.Contains(argsStr, "ControlMaster") {
		t.Fatalf("args = %s, want no multiplexing before the directory exists", argsStr)
	}

	if err := server.EnsureControlMasterDir(); err != nil {
		t.Fatalf("EnsureControlMasterDir() error: %v", err)
	}
	cmd, err = BuildLaunchCommand(client, srv, nil, "/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	argsStr := strings.Join(cmd.Args, " ")
	// Same ControlPath pattern the ssh command uses, which is what lets an
	// 'ops ssh' session be reused here instead of authenticating again.
	for _, want := range []string{"-o ControlMaster=auto", "-o ControlPath=", "-o ControlPersist=10m"} {
		if !strings.Contains(argsStr, want) {
			t.Errorf("args = %s, missing %q", argsStr, want)
		}
	}
	if strings.Index(argsStr, "ControlPath") > strings.Index(argsStr, "deploy@10.0.0.1") {
		t.Errorf("destination precedes the multiplexing options: %s", argsStr)
	}
}

func TestBuildLaunchCommandOpenSSHLegacyHost(t *testing.T) {
	client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}

	legacy := server.Server{
		Name: "legacy-1", Host: "192.0.2.10", Port: 22, User: "www",
		Password: "secret", Tags: []string{"legacy-ssh"},
	}
	cmd, err := BuildLaunchCommand(client, legacy, nil, "/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	argsStr := strings.Join(cmd.Args, " ")
	// OpenSSH 9.x refuses ssh-rsa host keys unless they are re-enabled, and a
	// legacy-only daemon offers nothing else - so without this sftp dies at
	// negotiation while ops ssh, which does inject it, connects fine.
	if !strings.Contains(argsStr, "HostKeyAlgorithms=+ssh-rsa,ssh-dss") {
		t.Errorf("args = %s, want the legacy host key algorithms re-enabled", argsStr)
	}

	modern := server.Server{Name: "web", Host: "10.0.0.1", Port: 22, User: "deploy"}
	cmd, err = BuildLaunchCommand(client, modern, nil, "/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if argsStr := strings.Join(cmd.Args, " "); strings.Contains(argsStr, "HostKeyAlgorithms") {
		t.Errorf("args = %s, want no weak algorithms for a modern host", argsStr)
	}
}

func TestBuildLaunchCommandOpenSSHPasswordServer(t *testing.T) {
	client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}
	srv := server.Server{
		Name: "jump-1", Host: "192.168.10.100", Port: 22, User: "root",
		Password: "secret",
	}

	cmd, err := BuildLaunchCommand(client, srv, nil, "/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	argsStr := strings.Join(cmd.Args, " ")
	if !strings.Contains(argsStr, "-o PubkeyAuthentication=no") {
		t.Errorf("args = %s, want pubkey auth disabled for a password-only server", argsStr)
	}
	if !strings.Contains(argsStr, "-o PreferredAuthentications=password,keyboard-interactive") {
		t.Errorf("args = %s, want password auth preferred", argsStr)
	}
	// There is no identity to pin, so pinning one would be wrong.
	if strings.Contains(argsStr, "IdentitiesOnly") {
		t.Errorf("args = %s, want no IdentitiesOnly without a key", argsStr)
	}
	if !strings.HasSuffix(argsStr, "root@192.168.10.100") {
		t.Errorf("args = %s, want the destination last", argsStr)
	}
}

func TestBuildLaunchCommandOpenSSHJumpHost(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}
	jump := &server.Server{
		Name: "bastion", Host: "203.0.113.9", Port: 2222, User: "ops",
		KeyPath: "~/.ssh/bastion.pem",
	}
	target := server.Server{Name: "internal", Host: "10.0.0.5", Port: 22, User: "deploy", JumpHost: "bastion"}

	cmd, err := BuildLaunchCommand(client, target, jump, "/var/log")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	argsStr := strings.Join(cmd.Args, " ")
	if !strings.Contains(argsStr, "ProxyCommand=ssh -W %h:%p") {
		t.Fatalf("args = %s, want a ProxyCommand tunnel through the jump host", argsStr)
	}
	// Every hop detail comes from the jump host's own inventory entry: using
	// the target's user, port or key would authenticate against the bastion
	// with credentials meant for the machine behind it.
	wantKey := shellquote.Quote(filepath.Join(home, ".ssh/bastion.pem"))
	for _, want := range []string{"-i " + wantKey, "-p 2222", shellquote.Quote("ops@203.0.113.9")} {
		if !strings.Contains(argsStr, want) {
			t.Errorf("args = %s, missing %q", argsStr, want)
		}
	}
	if !strings.HasSuffix(argsStr, "deploy@10.0.0.5:/var/log") {
		t.Errorf("args = %s, want the target destination last", argsStr)
	}
}

func TestJumpProxyCommandQuotesMetacharacters(t *testing.T) {
	jump := &server.Server{
		Name: "bastion", Host: "bastion.example", User: "root",
		KeyPath: "/tmp/my keys/$(touch pwned).pem",
	}

	got := server.BuildJumpProxyCommand(jump)

	// ssh(1) runs the string through /bin/sh -c, so an unquoted '$(' or space
	// would be interpreted by the shell instead of reaching ssh as one path.
	if !strings.Contains(got, shellquote.Quote(jump.KeyPath)) {
		t.Errorf("key path is not single-quoted: %s", got)
	}
	if strings.Contains(got, "-i "+jump.KeyPath) {
		t.Errorf("key path leaks into the shell unquoted: %s", got)
	}
	if !strings.Contains(got, shellquote.Quote("root@bastion.example")) {
		t.Errorf("jump destination is not single-quoted: %s", got)
	}
	// The tokens ssh(1) substitutes itself must survive as literals.
	if !strings.Contains(got, "-W %h:%p") {
		t.Errorf("placeholder tokens were mangled: %s", got)
	}
}

func TestBuildLaunchCommandRefusesGUIThroughJumpHost(t *testing.T) {
	target := server.Server{Name: "internal", Host: "10.0.0.5", User: "deploy", JumpHost: "bastion"}
	jump := &server.Server{Name: "bastion", Host: "203.0.113.9", User: "ops"}

	for _, client := range []ClientInfo{
		{Type: ClientWinSCP, Name: "WinSCP", Path: "winscp.exe", IsGUI: true},
		{Type: ClientFileZilla, Name: "FileZilla", Path: "filezilla", IsGUI: true},
		{Type: ClientSystem, Name: "xdg-open", Path: "xdg-open", IsGUI: true},
	} {
		t.Run(client.Name, func(t *testing.T) {
			_, err := BuildLaunchCommand(client, target, jump, "/")
			if err == nil {
				t.Fatal("a GUI client cannot tunnel; expected a refusal instead of a direct connection")
			}
			// The error has to name the limitation and a way forward, otherwise
			// the user is left with a client that fails to connect.
			for _, want := range []string{"jump host", "bastion", "ops cp", "--cli"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

func TestBuildLaunchCommandRejectsUnresolvedJumpHost(t *testing.T) {
	client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}
	target := server.Server{Name: "internal", Host: "10.0.0.5", JumpHost: "bastion"}

	// Without a resolved entry there is no way to build a tunnel, and building
	// a direct command would drop the configured hop silently.
	_, err := BuildLaunchCommand(client, target, nil, "/")
	if err == nil {
		t.Fatal("expected an error when the jump host was not resolved")
	}
	if !strings.Contains(err.Error(), "bastion") {
		t.Errorf("error %q does not name the unresolved jump host", err)
	}

	// A server without a jump host is unaffected by the missing entry.
	if _, err := BuildLaunchCommand(client, server.Server{Name: "direct", Host: "10.0.0.6"}, nil, "/"); err != nil {
		t.Fatalf("direct server should not require a jump host: %v", err)
	}
}

func TestBuildLaunchCommandRejectsInvalidServerFields(t *testing.T) {
	client := ClientInfo{Type: ClientOpenSSH, Name: "OpenSSH sftp", Path: "sftp"}

	tests := []struct {
		name  string
		srv   server.Server
		field string
		jump  *server.Server
	}{
		{
			name:  "target host injection",
			srv:   server.Server{Name: "web", Host: "10.0.0.1\nProxyCommand evil"},
			field: "host",
		},
		{
			name:  "target user injection",
			srv:   server.Server{Name: "web", Host: "10.0.0.1", User: "root\rroot"},
			field: "user",
		},
		{
			name:  "jump host injection",
			srv:   server.Server{Name: "web", Host: "10.0.0.1", JumpHost: "bastion"},
			jump:  &server.Server{Name: "bastion", Host: "10.0.0.2\nProxyCommand evil"},
			field: "host",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := BuildLaunchCommand(client, tt.srv, tt.jump, "/")
			if err == nil {
				t.Fatal("expected invalid inventory fields to be rejected")
			}
			if !strings.Contains(err.Error(), tt.field) || !strings.Contains(err.Error(), "control character") {
				t.Errorf("error = %q, want a %s control-character error", err, tt.field)
			}
		})
	}
}

func TestFindClient(t *testing.T) {
	// 1. Non-existent app
	_, err := FindClient("definitely-nonexistent-app-99999", false)
	if err == nil {
		t.Error("expected error for non-existent client preference, got nil")
	}

	// 2. Mock custom file path
	tmpDir := t.TempDir()
	customApp := filepath.Join(tmpDir, "my-winscp.exe")
	if err := os.WriteFile(customApp, []byte("echo"), 0o600); err != nil {
		t.Fatalf("failed to create temp app: %v", err)
	}

	found, err := FindClient(customApp, false)
	if err != nil {
		t.Fatalf("expected to find custom app path, got err: %v", err)
	}
	if found.Type != ClientWinSCP {
		t.Errorf("expected guessed type ClientWinSCP, got %v", found.Type)
	}
}

// listMaterialized1PKeys lists the server names of the legacy key directory.
// It only exists for these assertions: production code inspects the directory
// through ListMaterialized1PKeyDetails.
func listMaterialized1PKeys(t *testing.T) []string {
	t.Helper()
	details, err := ListMaterialized1PKeyDetails()
	if err != nil {
		t.Fatalf("ListMaterialized1PKeyDetails error: %v", err)
	}
	names := make([]string, 0, len(details))
	for _, d := range details {
		names = append(names, d.Name)
	}
	return names
}

func TestMaterialized1PKeyManagement(t *testing.T) {
	dir, err := Materialized1PKeyDir()
	if err != nil {
		t.Fatalf("Materialized1PKeyDir error: %v", err)
	}
	if !strings.HasSuffix(filepath.ToSlash(dir), ".ssh/opspulse-1p") {
		t.Errorf("expected path to end in .ssh/opspulse-1p, got: %s", dir)
	}

	// Create test directory and dummy keys
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("failed to create dir: %v", err)
	}
	dummyFile1 := filepath.Join(dir, "server-a")
	dummyFile2 := filepath.Join(dir, "server-b")
	_ = os.WriteFile(dummyFile1, []byte("fake-key-1"), 0o600)
	_ = os.WriteFile(dummyFile2, []byte("fake-key-2"), 0o600)

	// Set server-a to 25 hours ago to test staleness detection
	oldTime := time.Now().Add(-25 * time.Hour)
	_ = os.Chtimes(dummyFile1, oldTime, oldTime)

	details, err := ListMaterialized1PKeyDetails()
	if err != nil {
		t.Fatalf("ListMaterialized1PKeyDetails error: %v", err)
	}
	if len(details) < 2 {
		t.Errorf("expected at least 2 key details, got %d", len(details))
	}
	for _, d := range details {
		if d.Name == "server-a" && !d.IsStale {
			t.Errorf("expected server-a to be detected as stale (>24h)")
		}
		if d.Name == "server-b" && d.IsStale {
			t.Errorf("expected server-b not to be stale")
		}
	}

	keys := listMaterialized1PKeys(t)
	if len(keys) < 2 {
		t.Errorf("expected at least 2 keys, got %d (%v)", len(keys), keys)
	}

	// 1. Purge single server
	deletedSingle, err := PurgeMaterialized1PKeys("server-a")
	if err != nil {
		t.Fatalf("PurgeMaterialized1PKeys(server-a) error: %v", err)
	}
	if len(deletedSingle) != 1 || deletedSingle[0] != "server-a" {
		t.Errorf("expected [server-a] deleted, got %v", deletedSingle)
	}

	keysMid := listMaterialized1PKeys(t)
	if len(keysMid) != 1 || keysMid[0] != "server-b" {
		t.Errorf("expected only server-b remaining, got: %v", keysMid)
	}

	// 2. Purge nonexistent server
	deletedNone, err := PurgeMaterialized1PKeys("nonexistent")
	if err != nil {
		t.Fatalf("PurgeMaterialized1PKeys(nonexistent) error: %v", err)
	}
	if len(deletedNone) != 0 {
		t.Errorf("expected 0 deleted for nonexistent server, got %v", deletedNone)
	}

	// 3. Purge all remaining keys
	deletedAll, err := PurgeMaterialized1PKeys("")
	if err != nil {
		t.Fatalf("PurgeMaterialized1PKeys(\"\") error: %v", err)
	}
	if len(deletedAll) != 1 || deletedAll[0] != "server-b" {
		t.Errorf("expected [server-b] deleted in purge all, got: %v", deletedAll)
	}

	keysAfter := listMaterialized1PKeys(t)
	if len(keysAfter) != 0 {
		t.Errorf("expected 0 keys after purge, got: %v", keysAfter)
	}

	// 4. Purge when already clean
	deletedClean, err := PurgeMaterialized1PKeys("")
	if err != nil {
		t.Fatalf("PurgeMaterialized1PKeys on empty dir error: %v", err)
	}
	if len(deletedClean) != 0 {
		t.Errorf("expected 0 deleted on clean dir, got %v", deletedClean)
	}
}

func TestPurgeMaterialized1PKeys_PathTraversal(t *testing.T) {
	dir, err := Materialized1PKeyDir()
	if err != nil {
		t.Fatalf("Materialized1PKeyDir error: %v", err)
	}
	parentDir := filepath.Dir(dir)
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		t.Fatalf("failed to create parent dir: %v", err)
	}

	// Create a canary file in the parent directory (~/.ssh)
	canaryFile := filepath.Join(parentDir, "opspulse_test_canary_rsa")
	canaryContent := []byte("DO_NOT_DELETE_CANARY")
	if err := os.WriteFile(canaryFile, canaryContent, 0o600); err != nil {
		t.Fatalf("failed to write canary file: %v", err)
	}
	defer func() { _ = os.Remove(canaryFile) }()

	// Traversal attacks that should be firmly rejected
	attackVectors := []string{
		"..",
		".",
		"../opspulse_test_canary_rsa",
		filepath.Join("..", "opspulse_test_canary_rsa"),
		"../../etc/passwd",
		"/etc/passwd",
		"sub/key",
		"sub\\key",
		"C:\\Windows\\System32",
		".hidden",
		"-flag",
	}

	for _, attack := range attackVectors {
		t.Run(attack, func(t *testing.T) {
			deleted, err := PurgeMaterialized1PKeys(attack)
			if err == nil {
				t.Fatalf("expected error for attack vector %q, but got success with deleted=%v", attack, deleted)
			}
			if len(deleted) != 0 {
				t.Errorf("expected no deleted files for attack vector %q, got: %v", attack, deleted)
			}
		})
	}

	// Verify canary file is still safe and intact
	data, err := os.ReadFile(canaryFile)
	if err != nil {
		t.Fatalf("canary file was damaged or removed! error: %v", err)
	}
	if string(data) != string(canaryContent) {
		t.Errorf("canary file content modified, got: %s", string(data))
	}
}
