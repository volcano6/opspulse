package server

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/volcano6/opspulse/internal/config"
	"github.com/volcano6/opspulse/internal/filelock"
	"gopkg.in/yaml.v3"
)

// Store handles persistence of server configurations to a YAML file.
type Store struct {
	filePath     string
	mu           sync.RWMutex
	cache        *ConfigFile
	cacheModTime time.Time
	cacheSize    int64
}

// NewStore creates a new Store instance with a custom file path.
func NewStore(filePath string) *Store {
	return &Store{
		filePath: filePath,
	}
}

// NewDefaultStore creates a Store using the default servers.yaml path in the config directory.
func NewDefaultStore() *Store {
	path := filepath.Join(config.Dir(), "servers.yaml")
	return NewStore(path)
}

// FilePath returns the file path used by this store.
func (s *Store) FilePath() string {
	return s.filePath
}

// List returns all configured servers.
func (s *Store) List() ([]Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cf, err := s.read()
	if err != nil {
		return nil, err
	}
	return cf.Servers, nil
}

// Get retrieves a server by its unique name.
func (s *Store) Get(name string) (*Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cf, err := s.read()
	if err != nil {
		return nil, err
	}
	for i := range cf.Servers {
		if cf.Servers[i].Name == name {
			return &cf.Servers[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrServerNotFound, name)
}

// Save adds a new server or updates an existing one by name.
func (s *Store) Save(srv Server) error {
	if err := srv.Validate(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := filelock.Lock(s.filePath)
	if err != nil {
		return fmt.Errorf("failed to acquire file lock: %w", err)
	}
	defer unlock()

	cf, err := s.read()
	if err != nil {
		return err
	}

	found := false
	for i := range cf.Servers {
		if cf.Servers[i].Name == srv.Name {
			cf.Servers[i] = srv
			found = true
			break
		}
	}
	if !found {
		cf.Servers = append(cf.Servers, srv)
	}

	if err := validateJumpHosts(cf.Servers); err != nil {
		return err
	}

	return s.write(cf)
}

// Rename changes a server's name and updates every direct jump-host reference
// in the same inventory write. It returns the servers whose JumpHost was
// updated.
func (s *Store) Rename(oldName, newName string) ([]Server, error) {
	if oldName == newName {
		return nil, fmt.Errorf("new server name must differ from %q", oldName)
	}
	if err := ValidateServerName(newName); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := filelock.Lock(s.filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to acquire file lock: %w", err)
	}
	defer unlock()

	cf, err := s.read()
	if err != nil {
		return nil, err
	}

	oldIndex := -1
	for i := range cf.Servers {
		switch cf.Servers[i].Name {
		case oldName:
			oldIndex = i
		case newName:
			return nil, fmt.Errorf("server %q already exists", newName)
		}
	}
	if oldIndex == -1 {
		return nil, fmt.Errorf("%w: %s", ErrServerNotFound, oldName)
	}

	cf.Servers[oldIndex].Name = newName
	var dependents []Server
	for i := range cf.Servers {
		if cf.Servers[i].JumpHost != oldName {
			continue
		}
		cf.Servers[i].JumpHost = newName
		dependents = append(dependents, cloneServer(cf.Servers[i]))
	}

	if err := validateServers(cf.Servers); err != nil {
		return nil, err
	}
	if err := s.write(cf); err != nil {
		return nil, err
	}
	return dependents, nil
}

// Delete removes a server by its name.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := filelock.Lock(s.filePath)
	if err != nil {
		return fmt.Errorf("failed to acquire file lock: %w", err)
	}
	defer unlock()

	cf, err := s.read()
	if err != nil {
		return err
	}

	found := false
	filtered := make([]Server, 0, len(cf.Servers))
	for _, srv := range cf.Servers {
		if srv.Name == name {
			found = true
			continue
		}
		filtered = append(filtered, srv)
	}

	if !found {
		return fmt.Errorf("%w: %s", ErrServerNotFound, name)
	}

	cf.Servers = filtered
	return s.write(cf)
}

// GetDependents returns all servers that use the given server as their JumpHost.
func (s *Store) GetDependents(name string) ([]Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cf, err := s.read()
	if err != nil {
		return nil, err
	}
	var dependents []Server
	for _, srv := range cf.Servers {
		if srv.JumpHost == name {
			dependents = append(dependents, srv)
		}
	}
	return dependents, nil
}

// Validate checks a complete inventory document without writing it.
func (s *Store) Validate(data []byte) error {
	_, err := parseAndValidateConfig(data)
	return err
}

// ParseConfig parses and validates a complete servers document and returns the
// servers it holds. It is the read side of Replace: a document that passes this
// can be written back verbatim, so a restored backup is checked before it is
// allowed anywhere near servers.yaml.
func ParseConfig(data []byte) ([]Server, error) {
	cf, err := parseAndValidateConfig(data)
	if err != nil {
		return nil, err
	}
	return cf.Servers, nil
}

// Replace validates and replaces the complete inventory while preserving the
// caller-provided YAML formatting and comments. Plaintext passwords are transparently
// encrypted with DPAPI/fallback before writing to disk.
func (s *Store) Replace(data []byte) error {
	cf, err := parseAndValidateConfig(data)
	if err != nil {
		return err
	}

	toWrite := data
	hasPlain := false
	for _, srv := range cf.Servers {
		if srv.Password != "" && !IsEncrypted(srv.Password) {
			hasPlain = true
			break
		}
	}
	if hasPlain {
		for i := range cf.Servers {
			if cf.Servers[i].Password != "" && !IsEncrypted(cf.Servers[i].Password) {
				enc, encErr := EncryptPassword(cf.Servers[i].Password)
				if encErr != nil {
					return fmt.Errorf("encrypt password for %q: %w", cf.Servers[i].Name, encErr)
				}
				cf.Servers[i].Password = enc
			}
		}
		var marshalErr error
		toWrite, marshalErr = yaml.Marshal(cf)
		if marshalErr != nil {
			return fmt.Errorf("marshal encrypted inventory: %w", marshalErr)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateCache()
	unlock, err := filelock.Lock(s.filePath)
	if err != nil {
		return fmt.Errorf("failed to acquire file lock: %w", err)
	}
	defer unlock()

	dir := filepath.Dir(s.filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	tmpFile, err := os.CreateTemp(dir, filepath.Base(s.filePath)+".tmp.*")
	if err != nil {
		return fmt.Errorf("failed to create temporary servers file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	if _, err := tmpFile.Write(toWrite); err != nil {
		return fmt.Errorf("failed to write temporary servers file: %w", err)
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		return fmt.Errorf("failed to set permissions on %q: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary servers file: %w", err)
	}

	if err := os.Rename(tmpPath, s.filePath); err != nil {
		return fmt.Errorf("failed to replace servers file: %w", err)
	}
	return nil
}

func cloneServer(srv Server) Server {
	clone := srv
	if srv.Tags != nil {
		clone.Tags = append([]string(nil), srv.Tags...)
	}
	if srv.Labels != nil {
		clone.Labels = make(map[string]string, len(srv.Labels))
		for key, value := range srv.Labels {
			clone.Labels[key] = value
		}
	}
	return clone
}

func cloneConfigFile(cf *ConfigFile) *ConfigFile {
	clone := &ConfigFile{Servers: make([]Server, len(cf.Servers))}
	for i, srv := range cf.Servers {
		clone.Servers[i] = cloneServer(srv)
	}
	return clone
}

func (s *Store) invalidateCache() {
	s.cache = nil
	s.cacheModTime = time.Time{}
	s.cacheSize = 0
}

// validateServers checks a list of server definitions, normalising each entry's
// defaults in place. It is shared with the 1Password backup parser so that a
// document OpsPulse is willing to write and a document it is willing to read are
// held to the same rules.
func parseAndValidateConfig(data []byte) (*ConfigFile, error) {
	var cf ConfigFile
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cf); err != nil {
		return nil, fmt.Errorf("failed to parse servers YAML: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("failed to parse servers YAML: multiple documents are not supported")
		}
		return nil, fmt.Errorf("failed to parse servers YAML: %w", err)
	}
	if err := validateServers(cf.Servers); err != nil {
		return nil, err
	}
	return &cf, nil
}

// validateServers checks a list of server definitions, normalising each entry's
// defaults in place. It is shared with the 1Password backup parser so that a
// document OpsPulse is willing to write and a document it is willing to read are
// held to the same rules.
func validateServers(servers []Server) error {
	seen := make(map[string]struct{}, len(servers))
	for i := range servers {
		if err := servers[i].Validate(); err != nil {
			return fmt.Errorf("invalid server entry %d: %w", i+1, err)
		}
		if _, exists := seen[servers[i].Name]; exists {
			return fmt.Errorf("duplicate server name %q", servers[i].Name)
		}
		seen[servers[i].Name] = struct{}{}
	}
	return validateJumpHosts(servers)
}

func validateJumpHosts(servers []Server) error {
	serverMap := make(map[string]Server, len(servers))
	for _, s := range servers {
		serverMap[s.Name] = s
	}

	for _, s := range servers {
		if s.JumpHost == "" {
			continue
		}
		visited := make(map[string]bool)
		curr := s.Name
		for curr != "" {
			if visited[curr] {
				return fmt.Errorf("%w: loop involving %q", ErrJumpHostCycle, curr)
			}
			visited[curr] = true
			target, exists := serverMap[curr]
			if !exists {
				// JumpHost refers to external target or not in inventory, end of inventory chain
				break
			}
			curr = target.JumpHost
		}
	}
	return nil
}

func (s *Store) read() (*ConfigFile, error) {
	info, err := os.Stat(s.filePath)
	if os.IsNotExist(err) {
		s.invalidateCache()
		return &ConfigFile{Servers: []Server{}}, nil
	}
	if err != nil {
		s.invalidateCache()
		return nil, fmt.Errorf("failed to stat servers file: %w", err)
	}

	if s.cache != nil && s.cacheSize == info.Size() && s.cacheModTime.Equal(info.ModTime()) {
		return cloneConfigFile(s.cache), nil
	}

	data, err := os.ReadFile(s.filePath)
	if err != nil {
		s.invalidateCache()
		return nil, fmt.Errorf("failed to read servers file: %w", err)
	}

	var cf *ConfigFile
	if len(data) == 0 {
		cf = &ConfigFile{Servers: []Server{}}
	} else {
		cf, err = parseAndValidateConfig(data)
		if err != nil {
			s.invalidateCache()
			return nil, err
		}
	}

	for i := range cf.Servers {
		if IsEncrypted(cf.Servers[i].Password) {
			decrypted, err := DecryptPassword(cf.Servers[i].Password)
			if err != nil {
				s.invalidateCache()
				return nil, fmt.Errorf("decrypt password for server %q: %w", cf.Servers[i].Name, err)
			}
			cf.Servers[i].Password = decrypted
		}
	}

	s.cache = cloneConfigFile(cf)
	s.cacheModTime = info.ModTime()
	s.cacheSize = info.Size()
	return cloneConfigFile(s.cache), nil
}

func (s *Store) write(cf *ConfigFile) error {
	s.invalidateCache()
	dir := filepath.Dir(s.filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	toWrite := cloneConfigFile(cf)
	for i := range toWrite.Servers {
		if toWrite.Servers[i].Password != "" && !IsEncrypted(toWrite.Servers[i].Password) {
			encrypted, err := EncryptPassword(toWrite.Servers[i].Password)
			if err != nil {
				return fmt.Errorf("encrypt password for server %q: %w", toWrite.Servers[i].Name, err)
			}
			toWrite.Servers[i].Password = encrypted
		}
	}

	data, err := yaml.Marshal(toWrite)
	if err != nil {
		return fmt.Errorf("failed to marshal servers YAML: %w", err)
	}

	tmpFile, err := os.CreateTemp(dir, filepath.Base(s.filePath)+".tmp.*")
	if err != nil {
		return fmt.Errorf("failed to create temporary servers file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	if _, err := tmpFile.Write(data); err != nil {
		return fmt.Errorf("failed to write temporary servers file: %w", err)
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		return fmt.Errorf("failed to set permissions on %q: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary servers file: %w", err)
	}

	if err := os.Rename(tmpPath, s.filePath); err != nil {
		return fmt.Errorf("failed to replace servers file: %w", err)
	}

	return nil
}
