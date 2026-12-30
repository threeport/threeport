package v0

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestInstallHooksConfigIsValidated checks the SDK config rejects install
// hooks the generated installer could not call.
func TestInstallHooksConfigIsValidated(t *testing.T) {
	const path = "example.com/widget-module/pkg/installer/v0/hooks"

	tests := []struct {
		name    string
		hooks   *InstallHooks
		wantErr string
	}{
		{name: "none configured", hooks: nil},
		{name: "valid", hooks: &InstallHooks{PackagePath: path, FuncName: "NewInstallHooks"}},
		{name: "no package path", hooks: &InstallHooks{FuncName: "NewInstallHooks"}, wantErr: "PackagePath is required"},
		{name: "no function name", hooks: &InstallHooks{PackagePath: path}, wantErr: "FuncName is required"},
		{name: "unexported function", hooks: &InstallHooks{PackagePath: path, FuncName: "newInstallHooks"}, wantErr: "exported Go function name"},
		{name: "not an identifier", hooks: &InstallHooks{PackagePath: path, FuncName: "New-Hooks"}, wantErr: "exported Go function name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateInstallHooks(tt.hooks)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
