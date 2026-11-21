package server

import (
	"encoding/base64"
	"fmt"
	"strings"
)

// EncryptedPrefix marks a password string as transparently encrypted by OpsPulse.
const EncryptedPrefix = "enc:"

// IsEncrypted reports whether a password string starts with the encrypted prefix.
func IsEncrypted(password string) bool {
	return strings.HasPrefix(password, EncryptedPrefix)
}

// EncryptPassword encrypts a plaintext password and returns it prefixed with "enc:".
// If the password is empty or already encrypted, it returns the input unchanged.
func EncryptPassword(plaintext string) (string, error) {
	if plaintext == "" || IsEncrypted(plaintext) {
		return plaintext, nil
	}
	encrypted, err := encryptBytes([]byte(plaintext))
	if err != nil {
		return "", fmt.Errorf("encrypt password: %w", err)
	}
	return EncryptedPrefix + base64.StdEncoding.EncodeToString(encrypted), nil
}

// DecryptPassword decrypts an encrypted password string prefixed with "enc:".
// If the password is not encrypted, it returns the input unchanged (plaintext fallback).
func DecryptPassword(value string) (string, error) {
	if !IsEncrypted(value) {
		return value, nil
	}
	rawB64 := strings.TrimPrefix(value, EncryptedPrefix)
	ciphertext, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return "", fmt.Errorf("decode encrypted password base64: %w", err)
	}
	plain, err := decryptBytes(ciphertext)
	if err != nil {
		return "", fmt.Errorf("decrypt password: %w", err)
	}
	return string(plain), nil
}
