package util

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// goMod writes a go.mod and returns its path.
func goMod(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "go.mod")
	require.NoError(t, os.WriteFile(path, []byte("module example.com/mod\n\ngo 1.22\n\n"+body), 0644))
	return path
}

func TestCheckModuleVersion(t *testing.T) {
	const tp = "github.com/threeport/threeport"

	tests := []struct {
		name         string
		goMod        string
		version      string
		commit       string
		wantMismatch bool
		wantWarning  bool
	}{
		{"tag matches", "require " + tp + " v0.8.0-rc.3\n", "v0.8.0-rc.3\n", "", false, false},
		{"tag differs", "require " + tp + " v0.8.0-rc.2\n", "v0.8.0-rc.3", "", true, false},
		{"release against rc", "require " + tp + " v0.8.0\n", "v0.8.0-rc.3", "", true, false},
		{"pseudo-version against a tagged sdk", "require " + tp + " v0.8.0-rc.3.0.20261201120000-a1b2c3d4e5f6\n", "v0.8.0-rc.3", "", true, false},
		{"head sdk matches its pseudo-version", "require " + tp + " v0.8.0-rc.4.0.20261201120000-a1b2c3d4e5f6\n", "v0.8.0-rc.3", "a1b2c3d", false, false},
		{"head sdk, another commit", "require " + tp + " v0.8.0-rc.4.0.20261201120000-ffffffffffff\n", "v0.8.0-rc.3", "a1b2c3d", true, false},
		{"head sdk against a tag", "require " + tp + " v0.8.0-rc.3\n", "v0.8.0-rc.3", "a1b2c3d", true, false},
		{"replaced by a version", "require " + tp + " v0.7.0\nreplace " + tp + " => github.com/fork/threeport v0.8.0-rc.3\n", "v0.8.0-rc.3", "", false, false},
		{"replaced by a local path", "require " + tp + " v0.7.0\nreplace " + tp + " => ../threeport\n", "v0.8.0-rc.3", "", false, true},
		// Go applies one replacement, to the required version. It does not chain
		{"replacements do not chain", "require " + tp + " v0.7.0\nreplace " + tp + " v0.7.0 => " + tp + " v0.8.0\nreplace " + tp + " v0.8.0 => " + tp + " v0.9.0\n", "v0.8.0", "", false, false},
		{"replacements do not chain, so the chained version fails", "require " + tp + " v0.7.0\nreplace " + tp + " v0.7.0 => " + tp + " v0.8.0\nreplace " + tp + " v0.8.0 => " + tp + " v0.9.0\n", "v0.9.0", "", true, false},
		{"a replacement of another version is ignored", "require " + tp + " v0.7.0\nreplace " + tp + " v0.6.0 => " + tp + " v0.8.0\n", "v0.7.0", "", false, false},
		{"an exact replacement beats a wildcard one", "require " + tp + " v0.7.0\nreplace " + tp + " => ../threeport\nreplace " + tp + " v0.7.0 => " + tp + " v0.8.0\n", "v0.8.0", "", false, false},
		{"an exact replacement beats a wildcard one declared after it", "require " + tp + " v0.7.0\nreplace " + tp + " v0.7.0 => " + tp + " v0.8.0\nreplace " + tp + " => ../threeport\n", "v0.8.0", "", false, false},
		{"a wildcard replacement applies to any version", "require " + tp + " v0.7.0\nreplace " + tp + " => " + tp + " v0.8.0\n", "v0.8.0", "", false, false},
		{"not required", "require github.com/other/thing v1.0.0\n", "v0.8.0-rc.3", "", false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CheckModuleVersion(goMod(t, tc.goMod), tc.version, tc.commit)
			require.NoError(t, err)
			assert.Equal(t, tc.wantMismatch, got.Mismatch != "", "mismatch: %q", got.Mismatch)
			assert.Equal(t, tc.wantWarning, got.Warning != "", "warning: %q", got.Warning)
		})
	}
}

func TestCheckModuleVersionWithoutGoMod(t *testing.T) {
	_, err := CheckModuleVersion(filepath.Join(t.TempDir(), "go.mod"), "v0.8.0", "")
	assert.Error(t, err)
}
