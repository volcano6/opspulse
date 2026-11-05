// Package executor handles SSH connection, authentication, and remote command execution.
package executor

import (
	"errors"
	"fmt"
	"strings"
)

// ErrBashUnavailable indicates that an execution target has no bash binary.
// OpsPulse-generated scripts use bash-only syntax, so falling back to sh would
// either fail halfway through or mis-execute the script.
var ErrBashUnavailable = errors.New("bash is required but not available")

// BashUnavailableError identifies the target whose bash preflight failed.
type BashUnavailableError struct {
	Target string
}

func (e *BashUnavailableError) Error() string {
	return fmt.Sprintf("bash is required on %s, but it is not installed or not in PATH", e.Target)
}

func (e *BashUnavailableError) Unwrap() error {
	return ErrBashUnavailable
}

// AuthError indicates an SSH authentication failure.
type AuthError struct {
	User   string
	Host   string
	Reason error
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("authentication failed for %s@%s: %v", e.User, e.Host, e.Reason)
}

func (e *AuthError) Unwrap() error {
	return e.Reason
}

// NetworkError indicates a connection or network-level error.
type NetworkError struct {
	Host   string
	Reason error
}

func (e *NetworkError) Error() string {
	return fmt.Sprintf("network connection error to %s: %v", e.Host, e.Reason)
}

func (e *NetworkError) Unwrap() error {
	return e.Reason
}

// ExecutionError indicates that a remote command or script exited with a non-zero status.
type ExecutionError struct {
	ExitCode int
	Server   string
	Message  string
}

func (e *ExecutionError) Error() string {
	return fmt.Sprintf("execution failed on %s (exit code %d): %s", e.Server, e.ExitCode, e.Message)
}

// ErrUnknownHostKey indicates that an SSH host key is not recorded in known_hosts.
var ErrUnknownHostKey = errors.New("SSH host key is not recorded")

// UnknownHostKeyError describes a host key that is not recorded in known_hosts.
type UnknownHostKeyError struct {
	Address        string
	Host           string
	Port           string
	KeyType        string
	Fingerprint    string
	KnownHostsPath string
}

func (e *UnknownHostKeyError) Error() string {
	return fmt.Sprintf("verify SSH host key for %s: host key not recorded in %s (key type: %s, fingerprint: %s). Connect once with 'ssh %s' to accept the key or set OPSPULSE_TRUST_NEW_HOST_KEY=1 to trust new hosts on first use",
		e.Address, e.KnownHostsPath, e.KeyType, e.Fingerprint, sshHostHint(e.Host, e.Port))
}

func (e *UnknownHostKeyError) Unwrap() error {
	return ErrUnknownHostKey
}

// ErrHostKeyMismatch indicates that an SSH host key differs from the one recorded in known_hosts.
var ErrHostKeyMismatch = errors.New("SSH host key mismatch")

// HostKeyMismatchError describes a host key that conflicts with an existing entry in known_hosts.
type HostKeyMismatchError struct {
	Hostname  string
	HostOnly  string
	Locations []string
}

func (e *HostKeyMismatchError) Error() string {
	return fmt.Sprintf("verify SSH host key for %s: knownhosts key mismatch (existing key recorded at %s). Run 'ssh-keygen -R %s' or remove the old key line to accept the new key",
		e.Hostname, strings.Join(e.Locations, ", "), e.HostOnly)
}

func (e *HostKeyMismatchError) Unwrap() error {
	return ErrHostKeyMismatch
}

