package v0

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPinnedThreeportVersion covers which version is installed for each way a
// go.mod can pin Threeport, and the pins that cannot be installed.
func TestPinnedThreeportVersion(t *testing.T) {
	const require080 = "require github.com/threeport/threeport v0.8.0\n"
	tests := []struct {
		name    string
		goMod   string
		want    string
		wantErr string
	}{
		{
			name:  "tag",
			goMod: require080,
			want:  "v0.8.0",
		},
		{
			name:  "pseudo-version",
			goMod: "require github.com/threeport/threeport v0.8.0-rc.3.0.20261217165859-eb239bfda049\n",
			want:  "v0.8.0-rc.3.0.20261217165859-eb239bfda049",
		},
		{
			name:    "not required",
			goMod:   "require github.com/spf13/cobra v1.8.0\n",
			wantErr: "does not require",
		},
		{
			name:  "replaced with another version",
			goMod: require080 + "replace github.com/threeport/threeport => github.com/threeport/threeport v0.8.1\n",
			want:  "v0.8.1",
		},
		{
			name: "replacement of the required version wins, listed first",
			goMod: require080 +
				"replace github.com/threeport/threeport v0.8.0 => github.com/threeport/threeport v0.8.2\n" +
				"replace github.com/threeport/threeport => github.com/threeport/threeport v0.8.1\n",
			want: "v0.8.2",
		},
		{
			name: "replacement of the required version wins, listed last",
			goMod: require080 +
				"replace github.com/threeport/threeport => github.com/threeport/threeport v0.8.1\n" +
				"replace github.com/threeport/threeport v0.8.0 => github.com/threeport/threeport v0.8.2\n",
			want: "v0.8.2",
		},
		{
			name:  "replacement of a different version does not apply",
			goMod: require080 + "replace github.com/threeport/threeport v0.7.0 => ../threeport\n",
			want:  "v0.8.0",
		},
		{
			name:    "replaced with a local path",
			goMod:   require080 + "replace github.com/threeport/threeport => ../threeport\n",
			wantErr: "local path ../threeport",
		},
		{
			name:    "replaced with a fork",
			goMod:   require080 + "replace github.com/threeport/threeport => github.com/example/threeport v0.8.0\n",
			wantErr: "github.com/example/threeport v0.8.0",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := pinnedThreeportVersion([]byte("module example.com/widget\n\n" + test.goMod))
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

// TestSdkInstallArgs covers that an SDK installed from a pseudo-version is
// stamped with its commit and one installed from a tag is not, even when
// HEAD_COMMIT is set for the module's own build.
func TestSdkInstallArgs(t *testing.T) {
	t.Setenv(HeadCommitEnv, "a1b2c3d")

	args, err := sdkInstallArgs("v0.8.0-rc.3")
	require.NoError(t, err)
	assert.Equal(t, []string{"install", "github.com/threeport/threeport/cmd/sdk@v0.8.0-rc.3"}, args)

	args, err = sdkInstallArgs("v0.8.0-rc.3.0.20261217165859-eb239bfda049")
	require.NoError(t, err)
	assert.Equal(t, []string{
		"install",
		"-ldflags=-X=github.com/threeport/threeport/internal/version.Commit=eb239bf",
		"github.com/threeport/threeport/cmd/sdk@v0.8.0-rc.3.0.20261217165859-eb239bfda049",
	}, args)
}

// TestGoBinDir covers GOBIN being used when set and the first GOPATH entry
// when it is not.
func TestGoBinDir(t *testing.T) {
	first, second, gobin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("GOENV", "off")
	t.Setenv("GOPATH", first+string(os.PathListSeparator)+second)

	t.Setenv("GOBIN", "")
	got, err := goBinDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(first, "bin"), got)

	t.Setenv("GOBIN", gobin)
	got, err = goBinDir()
	require.NoError(t, err)
	assert.Equal(t, gobin, got)
}

// TestSdkPathWarning covers the warning given when the shell would not run the
// SDK that was installed.
func TestSdkPathWarning(t *testing.T) {
	installed, other := t.TempDir(), t.TempDir()
	target := filepath.Join(installed, sdkBinaryName)
	for _, dir := range []string{installed, other} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, sdkBinaryName), []byte("#!/bin/sh\n"), 0o755))
	}

	t.Setenv("PATH", installed+string(os.PathListSeparator)+other)
	assert.Empty(t, sdkPathWarning(target))

	t.Setenv("PATH", other+string(os.PathListSeparator)+installed)
	assert.Contains(t, sdkPathWarning(target), filepath.Join(other, sdkBinaryName))

	t.Setenv("PATH", t.TempDir())
	assert.Contains(t, sdkPathWarning(target), "not on your PATH")
}
