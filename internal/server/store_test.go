package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServer_Validate(t *testing.T) {
	tests := []struct {
		name    string
		srv     Server
		wantErr bool
	}{
		{
			name: "valid server",
			srv: Server{
				Name: "vps-01",
				Host: "192.168.1.10",
				Port: 22,
				User: "root",
			},
			wantErr: false,
		},
		{
			name: "missing name",
			srv: Server{
				Host: "192.168.1.10",
			},
			wantErr: true,
		},
		{
			name: "missing host",
			srv: Server{
				Name: "vps-01",
			},
			wantErr: true,
		},
		{
			name: "default port and user fallback",
			srv: Server{
				Name: "vps-02",
				Host: "1.1.1.1",
			},
			wantErr: false,
		},
		{
			name: "reject path traversal relative parent",
			srv: Server{
				Name: "../id_rsa",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject double dot",
			srv: Server{
				Name: "..",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject single dot",
			srv: Server{
				Name: ".",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject slash in name",
			srv: Server{
				Name: "prod/web",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject backslash in name",
			srv: Server{
				Name: "prod\\web",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject colon in name",
			srv: Server{
				Name: "web:01",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject leading dot",
			srv: Server{
				Name: ".hidden_server",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject leading dash",
			srv: Server{
				Name: "-badflag",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
		{
			name: "reject spaces in name",
			srv: Server{
				Name: "web server 01",
				Host: "1.1.1.1",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.srv.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				if tt.srv.Port != 22 && tt.srv.Name == "vps-02" {
					t.Errorf("expected default port 22, got %d", tt.srv.Port)
				}
				if tt.srv.User != "root" && tt.srv.Name == "vps-02" {
					t.Errorf("expected default user 'root', got %s", tt.srv.User)
				}
			}
		})
	}
}

func TestValidateServerName(t *testing.T) {
	valid := []string{
		"web",
		"web-01",
		"vps-prod-backup",
		"Web-1",
		"host123",
	}
	for _, name := range valid {
		if err := ValidateServerName(name); err != nil {
			t.Errorf("ValidateServerName(%q) unexpected error: %v", name, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		" leading-space",
		"trailing-space ",
		".",
		"..",
		"../id_rsa",
		"../../etc/passwd",
		"a/b",
		"a\\b",
		"c:drive",
		".hidden",
		"-flag",
		"trailing-",
		"db_master",
		"vps.prod.backup",
		"admin@node1",
		"has space",
		"invalid*char",
		"invalid?char",
	}
	for _, name := range invalid {
		if err := ValidateServerName(name); err == nil {
			t.Errorf("ValidateServerName(%q) expected error, got nil", name)
		}
	}
}

func TestNormalizeServerName(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "web_01", want: "web-01"},
		{in: "a__b", want: "a--b"},
		{in: "web-01", want: "web-01"},
		{in: "web.01", want: "web.01"},
	}
	for _, tc := range tests {
		if got := NormalizeServerName(tc.in); got != tc.want {
			t.Errorf("NormalizeServerName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Normalisation has one job. A dotted name must still fail validation, so
	// callers cannot mistake NormalizeServerName for a full sanitiser.
	if err := ValidateServerName(NormalizeServerName("web.01")); err == nil {
		t.Error("a dotted name passed validation after normalisation")
	}
}

func TestServer_Address(t *testing.T) {
	tests := []struct {
		name string
		srv  Server
		want string
	}{
		{
			name: "IPv4 with custom port",
			srv:  Server{Host: "10.0.0.1", Port: 2222},
			want: "10.0.0.1:2222",
		},
		{
			name: "IPv4 with default port",
			srv:  Server{Host: "10.0.0.2"},
			want: "10.0.0.2:22",
		},
		{
			name: "IPv6 standard address",
			srv:  Server{Host: "2001:db8::1", Port: 22},
			want: "[2001:db8::1]:22",
		},
		{
			name: "IPv6 loopback with custom port",
			srv:  Server{Host: "::1", Port: 2222},
			want: "[::1]:2222",
		},
		{
			name: "Domain name",
			srv:  Server{Host: "vps.example.com", Port: 2200},
			want: "vps.example.com:2200",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.srv.Address(); got != tt.want {
				t.Errorf("Address() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestServer_LabelsAndFilter(t *testing.T) {
	srv := Server{
		Name: "oracle-sg",
		Host: "1.1.1.1",
		Tags: []string{"prod", "web"},
		Labels: map[string]string{
			"provider": "oracle",
			"region":   "singapore",
		},
	}

	// 1. FormatLabels
	formatted := srv.FormatLabels()
	if formatted != "provider=oracle,region=singapore" {
		t.Errorf("FormatLabels() = %q, want %q", formatted, "provider=oracle,region=singapore")
	}

	srvEmpty := Server{Name: "empty"}
	if srvEmpty.FormatLabels() != "-" {
		t.Errorf("FormatLabels() on empty = %q, want '-'", srvEmpty.FormatLabels())
	}

	// 2. MatchFilter
	if !srv.MatchFilter("") {
		t.Error("expected empty filter to match")
	}
	if !srv.MatchFilter("all") || !srv.MatchFilter("ALL") {
		t.Error("expected 'all' filter to match")
	}
	if !srv.MatchFilter("provider=oracle") {
		t.Error("expected provider=oracle to match")
	}
	if srv.MatchFilter("provider=aws") {
		t.Error("expected provider=aws to NOT match")
	}
	if !srv.MatchFilter("singapore") {
		t.Error("expected value singapore to match")
	}
	if !srv.MatchFilter("prod") {
		t.Error("expected tag prod to match")
	}
	if !srv.MatchFilter("oracle-sg") {
		t.Error("expected name oracle-sg to match")
	}
}

func TestStore_Lifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "servers.yaml")
	store := NewStore(filePath)

	if store.FilePath() != filePath {
		t.Errorf("FilePath() = %q, want %q", store.FilePath(), filePath)
	}

	// 1. Initial list should be empty
	list, err := store.List()
	if err != nil {
		t.Fatalf("List() unexpected error: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 servers, got %d", len(list))
	}

	// 2. Save a server
	s1 := Server{
		Name:        "web-prod",
		Host:        "1.2.3.4",
		Port:        22,
		User:        "ubuntu",
		KeyPath:     "~/.ssh/id_rsa",
		Tags:        []string{"prod", "web"},
		Labels:      map[string]string{"provider": "oracle"},
		Description: "Production web server",
	}
	if err := store.Save(s1); err != nil {
		t.Fatalf("Save(s1) error: %v", err)
	}

	// 3. Get server
	got, err := store.Get("web-prod")
	if err != nil {
		t.Fatalf("Get('web-prod') error: %v", err)
	}
	if got.Host != "1.2.3.4" || got.User != "ubuntu" || got.Labels["provider"] != "oracle" {
		t.Errorf("Get() returned unexpected server: %+v", got)
	}

	// 4. Update server
	s1Updated := s1
	s1Updated.Host = "1.2.3.5"
	if err := store.Save(s1Updated); err != nil {
		t.Fatalf("Save(updated) error: %v", err)
	}

	gotUpdated, err := store.Get("web-prod")
	if err != nil {
		t.Fatalf("Get('web-prod') error: %v", err)
	}
	if gotUpdated.Host != "1.2.3.5" {
		t.Errorf("expected updated host '1.2.3.5', got %q", gotUpdated.Host)
	}

	// 5. Save second server
	s2 := Server{
		Name: "db-prod",
		Host: "1.2.3.10",
		User: "root",
	}
	if err := store.Save(s2); err != nil {
		t.Fatalf("Save(s2) error: %v", err)
	}

	list, err = store.List()
	if err != nil {
		t.Fatalf("List() error: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 servers, got %d", len(list))
	}

	// 6. Delete server
	if err := store.Delete("web-prod"); err != nil {
		t.Fatalf("Delete('web-prod') error: %v", err)
	}

	_, err = store.Get("web-prod")
	if err == nil {
		t.Error("expected error getting deleted server, got nil")
	}

	// 7. Delete non-existent server
	if err := store.Delete("non-existent"); err == nil {
		t.Error("expected error deleting non-existent server, got nil")
	}
}

func TestStoreReplaceValidationIsAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	store := NewStore(path)
	if err := store.Save(Server{Name: "web-01", Host: "192.0.2.10", Port: 22}); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	invalid := []byte("servers: [\n")
	if err := store.Replace(invalid); err == nil {
		t.Fatal("expected invalid YAML replacement to fail")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatal("invalid replacement changed the original configuration")
	}

	duplicate := []byte("servers:\n  - name: same\n    host: 192.0.2.1\n  - name: same\n    host: 192.0.2.2\n")
	if err := store.Validate(duplicate); err == nil {
		t.Fatal("expected duplicate server names to fail validation")
	}
}

func TestStoreReadRejectsInvalidConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	data := []byte("servers:\n  - name: same\n    host: 192.0.2.1\n  - name: same\n    host: 192.0.2.2\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path).List(); err == nil {
		t.Fatal("List() accepted duplicate server names")
	}
}

func TestStoreReadCacheTracksFileIdentityAndCopiesResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	initial := []byte("servers:\n  - name: web-01\n    host: 192.0.2.1\n    tags: [web]\n    labels:\n      env: prod\n")
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}

	store := NewStore(path)
	got, err := store.Get("web-01")
	if err != nil {
		t.Fatal(err)
	}
	got.Tags[0] = "mutated"
	got.Labels["env"] = "mutated"
	got, err = store.Get("web-01")
	if err != nil {
		t.Fatal(err)
	}
	if got.Tags[0] != "web" || got.Labels["env"] != "prod" {
		t.Fatalf("cached result was not deeply copied: %+v", got)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := []byte("servers:\n  - name: web-01\n    host: 192.0.2.2\n    tags: [web]\n    labels:\n      env: prod\n")
	if len(updated) != len(initial) {
		t.Fatalf("test data sizes differ: %d != %d", len(updated), len(initial))
	}
	if err := os.WriteFile(path, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err = store.Get("web-01")
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "192.0.2.2" {
		t.Fatalf("external edit was not observed: got host %q", got.Host)
	}

	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cached := []byte("servers:\n  - name: web-01\n    host: 192.0.2.3\n    tags: [web]\n    labels:\n      env: prod\n")
	if err := os.WriteFile(path, cached, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	got, err = store.Get("web-01")
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "192.0.2.2" {
		t.Fatalf("same mtime and size did not use cache: got host %q", got.Host)
	}
}

func TestStoreReadRejectsUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	data := []byte("servers:\n  - name: web-01\n    host: 192.0.2.1\n    typo_field: value\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path).List(); err == nil {
		t.Fatal("List() accepted an unknown server field")
	}
}

func TestServer_Validate_JumpHostSelfReference(t *testing.T) {
	srv := Server{
		Name:     "vps-01",
		Host:     "192.168.1.10",
		JumpHost: "vps-01",
	}
	if err := srv.Validate(); err != ErrSelfReferencingJumpHost {
		t.Fatalf("expected ErrSelfReferencingJumpHost, got %v", err)
	}
}

func TestStore_JumpHostCycleDetection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	store := NewStore(path)

	// Save vps1
	if err := store.Save(Server{Name: "vps1", Host: "1.1.1.1"}); err != nil {
		t.Fatal(err)
	}
	// Save vps2 with JumpHost vps1
	if err := store.Save(Server{Name: "vps2", Host: "10.0.0.2", JumpHost: "vps1"}); err != nil {
		t.Fatal(err)
	}
	// Save vps3 with JumpHost vps2
	if err := store.Save(Server{Name: "vps3", Host: "10.0.0.3", JumpHost: "vps2"}); err != nil {
		t.Fatal(err)
	}

	// Try updating vps1 to jump via vps3 (creating cycle vps1 -> vps3 -> vps2 -> vps1)
	err := store.Save(Server{Name: "vps1", Host: "1.1.1.1", JumpHost: "vps3"})
	if err == nil {
		t.Fatal("expected cyclic jump host error, got nil")
	}

	// Direct two-node cycle: vps1 -> vps2, vps2 -> vps1
	err = store.Save(Server{Name: "vps1", Host: "1.1.1.1", JumpHost: "vps2"})
	if err == nil {
		t.Fatal("expected direct cyclic jump host error, got nil")
	}
}

func TestStore_GetDependents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	store := NewStore(path)

	_ = store.Save(Server{Name: "bastion", Host: "1.1.1.1"})
	_ = store.Save(Server{Name: "internal-1", Host: "10.0.0.1", JumpHost: "bastion"})
	_ = store.Save(Server{Name: "internal-2", Host: "10.0.0.2", JumpHost: "bastion"})
	_ = store.Save(Server{Name: "standalone", Host: "2.2.2.2"})

	deps, err := store.GetDependents("bastion")
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 2 {
		t.Fatalf("expected 2 dependents, got %d", len(deps))
	}

	standaloneDeps, err := store.GetDependents("standalone")
	if err != nil {
		t.Fatal(err)
	}
	if len(standaloneDeps) != 0 {
		t.Fatalf("expected 0 dependents for standalone, got %d", len(standaloneDeps))
	}
}

func TestStore_RenameUpdatesJumpHostReferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	store := NewStore(path)

	for _, srv := range []Server{
		{Name: "amd2", Host: "1.1.1.1"},
		{Name: "web-1", Host: "10.0.0.1", JumpHost: "amd2"},
		{Name: "db-1", Host: "10.0.0.2", JumpHost: "amd2"},
		{Name: "standalone", Host: "2.2.2.2"},
	} {
		if err := store.Save(srv); err != nil {
			t.Fatal(err)
		}
	}

	dependents, err := store.Rename("amd2", "oracle-amd2")
	if err != nil {
		t.Fatal(err)
	}
	if len(dependents) != 2 || dependents[0].Name != "web-1" || dependents[1].Name != "db-1" {
		t.Fatalf("unexpected dependents: %+v", dependents)
	}

	if _, err := store.Get("amd2"); err == nil {
		t.Fatal("old server name still resolves")
	}
	renamed, err := store.Get("oracle-amd2")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Host != "1.1.1.1" {
		t.Fatalf("renamed server lost fields: %+v", renamed)
	}
	for _, name := range []string{"web-1", "db-1"} {
		srv, err := store.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		if srv.JumpHost != "oracle-amd2" {
			t.Errorf("%s JumpHost = %q, want oracle-amd2", name, srv.JumpHost)
		}
	}
}

func TestStore_RenamePreservesJumpHostChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	store := NewStore(path)

	for _, srv := range []Server{
		{Name: "edge", Host: "1.1.1.1"},
		{Name: "bastion", Host: "10.0.0.1", JumpHost: "edge"},
		{Name: "internal", Host: "10.0.0.2", JumpHost: "bastion"},
	} {
		if err := store.Save(srv); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Rename("bastion", "oracle-bastion"); err != nil {
		t.Fatal(err)
	}

	internal, err := store.Get("internal")
	if err != nil {
		t.Fatal(err)
	}
	if internal.JumpHost != "oracle-bastion" {
		t.Fatalf("internal JumpHost = %q, want oracle-bastion", internal.JumpHost)
	}
	renamed, err := store.Get("oracle-bastion")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.JumpHost != "edge" {
		t.Fatalf("renamed jump host's upstream changed to %q", renamed.JumpHost)
	}
}

func TestStore_RenameRejectsInvalidOrConflictingNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	store := NewStore(path)
	for _, srv := range []Server{
		{Name: "amd2", Host: "1.1.1.1"},
		{Name: "taken", Host: "2.2.2.2"},
	} {
		if err := store.Save(srv); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.Rename("missing", "new-name"); err == nil {
		t.Fatal("expected missing server to fail")
	}
	if _, err := store.Rename("amd2", "taken"); err == nil {
		t.Fatal("expected existing target name to fail")
	}
	if _, err := store.Rename("amd2", "bad_name"); err == nil {
		t.Fatal("expected invalid target name to fail")
	}
	if _, err := store.Rename("amd2", "amd2"); err == nil {
		t.Fatal("expected unchanged name to fail")
	}
	if _, err := store.Get("amd2"); err != nil {
		t.Fatalf("failed rename changed the inventory: %v", err)
	}
}

func TestServer_SkipBatchAndMatchBatchFilter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	store := NewStore(path)

	// 1. Save servers (one normal, one with SkipBatch=true)
	normal := Server{Name: "personal-vps", Host: "1.2.3.4", Tags: []string{"web"}}
	protected := Server{Name: "company-vps", Host: "10.0.0.1", SkipBatch: true, Tags: []string{"prod", "web"}}

	if err := store.Save(normal); err != nil {
		t.Fatalf("save normal server failed: %v", err)
	}
	if err := store.Save(protected); err != nil {
		t.Fatalf("save protected server failed: %v", err)
	}

	// 2. Reload and verify persistence
	loadedNormal, err := store.Get("personal-vps")
	if err != nil {
		t.Fatal(err)
	}
	if loadedNormal.SkipBatch {
		t.Errorf("expected loadedNormal.SkipBatch to be false, got true")
	}

	loadedProtected, err := store.Get("company-vps")
	if err != nil {
		t.Fatal(err)
	}
	if !loadedProtected.SkipBatch {
		t.Errorf("expected loadedProtected.SkipBatch to be true, got false")
	}

	// 3. Verify normal MatchFilter remains completely intact
	if !loadedProtected.MatchFilter("all") {
		t.Error("MatchFilter('all') should still be true for protected server")
	}
	if !loadedProtected.MatchFilter("prod") {
		t.Error("MatchFilter('prod') should still be true for protected server")
	}
	if !loadedProtected.MatchFilter("company-vps") {
		t.Error("MatchFilter('company-vps') should still be true for protected server")
	}

	// 4. Verify MatchBatchFilter:
	// When includeSkipped is false, any batch filter excludes protected server
	if loadedProtected.MatchBatchFilter("all", false) {
		t.Error("MatchBatchFilter('all', false) should be false for SkipBatch server")
	}
	if loadedProtected.MatchBatchFilter("prod", false) {
		t.Error("MatchBatchFilter('prod', false) should be false for SkipBatch server")
	}
	if loadedProtected.MatchBatchFilter("company-vps", false) {
		t.Error("MatchBatchFilter('company-vps', false) should be false for SkipBatch server")
	}

	// When includeSkipped is true, protected server is included
	if !loadedProtected.MatchBatchFilter("all", true) {
		t.Error("MatchBatchFilter('all', true) should be true for SkipBatch server")
	}
	if !loadedProtected.MatchBatchFilter("prod", true) {
		t.Error("MatchBatchFilter('prod', true) should be true for SkipBatch server")
	}

	// Normal server is always matched regardless of includeSkipped
	if !loadedNormal.MatchBatchFilter("all", false) {
		t.Error("MatchBatchFilter('all', false) should be true for normal server")
	}
	if !loadedNormal.MatchBatchFilter("all", true) {
		t.Error("MatchBatchFilter('all', true) should be true for normal server")
	}
}

func TestStore_TransparentPasswordEncryption(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "servers.yaml")
	store := NewStore(path)

	plainPW := "SuperSecretPassword123!"
	srv := Server{
		Name:     "dpapi-box",
		Host:     "10.0.0.1",
		User:     "admin",
		Password: plainPW,
		AllowAI:  true,
	}

	// 1. Save should encrypt password on disk
	if err := store.Save(srv); err != nil {
		t.Fatalf("store.Save() failed: %v", err)
	}

	diskBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read disk file: %v", err)
	}
	diskContent := string(diskBytes)
	if !strings.Contains(diskContent, "enc:") {
		t.Fatalf("disk file does not contain 'enc:' prefix: %s", diskContent)
	}
	if strings.Contains(diskContent, plainPW) {
		t.Fatalf("disk file leaks plaintext password: %s", diskContent)
	}

	// 2. Read should transparently decrypt password
	got, err := store.Get("dpapi-box")
	if err != nil {
		t.Fatalf("store.Get() failed: %v", err)
	}
	if got.Password != plainPW {
		t.Errorf("got decrypted password %q, want %q", got.Password, plainPW)
	}
	if !got.AllowAI {
		t.Errorf("got AllowAI = false, want true")
	}

	// 3. Replace should also transparently encrypt plaintext passwords
	replaceYAML := `servers:
  - name: replaced-box
    host: 10.0.0.2
    user: root
    password: AnotherPlainPassword456!
`
	if err := store.Replace([]byte(replaceYAML)); err != nil {
		t.Fatalf("store.Replace() failed: %v", err)
	}

	diskBytes2, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read disk file after Replace: %v", err)
	}
	diskContent2 := string(diskBytes2)
	if !strings.Contains(diskContent2, "enc:") {
		t.Fatalf("disk file after Replace does not contain 'enc:': %s", diskContent2)
	}
	if strings.Contains(diskContent2, "AnotherPlainPassword456!") {
		t.Fatalf("disk file after Replace leaks plaintext password: %s", diskContent2)
	}

	got2, err := store.Get("replaced-box")
	if err != nil {
		t.Fatalf("store.Get('replaced-box') failed: %v", err)
	}
	if got2.Password != "AnotherPlainPassword456!" {
		t.Errorf("got decrypted password %q, want 'AnotherPlainPassword456!'", got2.Password)
	}
}

