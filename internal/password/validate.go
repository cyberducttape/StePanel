// Package password contains shared password constraints for bcrypt-backed
// authentication. Bcrypt accepts at most 72 input bytes.
package password

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// MinPasswordBytes and MaxBcryptBytes are the accepted password length range.
// Keep the lower bound shared by interactive and command-line enrollment.
const (
	MinPasswordBytes = 12
	MaxBcryptBytes   = 72
)

// Validate checks a password's byte length and rejects characters that cannot
// be safely carried through the setup and command-line interfaces.
func Validate(value string, minimumBytes int) error {
	length := len([]byte(value))
	if length < minimumBytes || length > MaxBcryptBytes {
		return fmt.Errorf("password must contain %d–%d bytes", minimumBytes, MaxBcryptBytes)
	}
	if strings.ContainsAny(value, "\x00\r\n") {
		return errors.New("password cannot contain NUL bytes or line breaks")
	}
	return nil
}

// Hash validates a password (at least one byte) and returns its bcrypt hash
// at the default cost.
func Hash(value string) (string, error) {
	if err := Validate(value, 1); err != nil {
		return "", err
	}
	generated, err := bcrypt.GenerateFromPassword([]byte(value), bcrypt.DefaultCost)
	return string(generated), err
}
