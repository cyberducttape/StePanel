package password

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		minimum int
		wantErr bool
	}{
		{name: "minimum length", value: strings.Repeat("a", MinPasswordBytes), minimum: MinPasswordBytes},
		{name: "maximum bcrypt length", value: strings.Repeat("a", MaxBcryptBytes), minimum: MinPasswordBytes},
		{name: "short password", value: strings.Repeat("a", MinPasswordBytes-1), minimum: MinPasswordBytes, wantErr: true},
		{name: "over bcrypt limit", value: strings.Repeat("a", MaxBcryptBytes+1), minimum: MinPasswordBytes, wantErr: true},
		{name: "length is measured in bytes", value: strings.Repeat("é", MinPasswordBytes/2), minimum: MinPasswordBytes},
		{name: "NUL", value: "valid-password\x00", minimum: MinPasswordBytes, wantErr: true},
		{name: "line break", value: "valid-password\n", minimum: MinPasswordBytes, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := Validate(test.value, test.minimum)
			if (err != nil) != test.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}
