// Package password contains shared password constraints for bcrypt-backed
// authentication. Bcrypt accepts at most 72 input bytes.
package password

import (
	"errors"
	"fmt"
	"strings"
)

// MaxBcryptBytes is the maximum input length accepted by bcrypt.
const MaxBcryptBytes = 72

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
