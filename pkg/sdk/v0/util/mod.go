package util

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

const threeportGoPath string = "github.com/threeport/threeport"

// GetPathFromGoModule gets the path from the module directive in go.mod.
func GetPathFromGoModule() (string, error) {
	goModFile, err := parseModFile()
	if err != nil {
		return "", fmt.Errorf("failed to parse Go mod file: %s", err)
	}

	return goModFile.Module.Mod.Path, nil
}

// GetMajorMinorVersionFromGoModule gets the go version from go.mod excluding
// the bugfix version, e.g. 1.22.
func GetMajorMinorVersionFromGoModule() (string, error) {
	goModFile, err := parseModFile()
	if err != nil {
		return "", fmt.Errorf("failed to parse Go mod file: %s", err)
	}

	parsedVersion := strings.Split(goModFile.Go.Version, ".")
	version := fmt.Sprintf("%s.%s", parsedVersion[0], parsedVersion[1])

	return version, nil
}

// IsModule determines whether the sdk is being run from a module.
func IsModule() (bool, string, error) {
	modPath, err := GetPathFromGoModule()
	if err != nil {
		return false, "", fmt.Errorf("could not get go mod path: %w", err)
	}

	if modPath == threeportGoPath {
		return false, modPath, nil
	}

	return true, modPath, nil
}

// parseModFile parses the go module details from go.mod.
func parseModFile() (*modfile.File, error) {
	goModFilePath := "./go.mod"
	goModBytes, err := os.ReadFile(goModFilePath)
	if err != nil {
		return nil, fmt.Errorf("could not read go mod file from provided path %s: %w", goModFilePath, err)
	}

	goModFile, err := modfile.Parse("go.mod", goModBytes, nil)
	if err != nil {
		return nil, fmt.Errorf("could not parse go mod file: %w", err)
	}

	return goModFile, nil
}

// VersionCheck is the result of comparing the SDK's version with the Threeport
// version a module pins.
type VersionCheck struct {
	// Mismatch is set if the SDK does not match the module's pin. It fails the
	// check.
	Mismatch string

	// Warning is set if the pin could not be verified. It does not fail the
	// check.
	Warning string
}

// CheckModuleVersion compares the version of the SDK with the
// github.com/threeport/threeport version in the go.mod at goModPath. sdkVersion
// is the contents of the SDK's version.txt and sdkCommit is the short commit SHA
// of a Head build, empty for any other build.
//
// A module pinned to a tag matches an SDK of the same version. A Head build SDK
// matches only a module pinned to the pseudo-version of the commit it was built
// from: the module's pin is a commit, and a tag cannot be the same code as an
// untagged commit that is ahead of it.
func CheckModuleVersion(goModPath, sdkVersion, sdkCommit string) (VersionCheck, error) {
	goModBytes, err := os.ReadFile(goModPath)
	if err != nil {
		return VersionCheck{}, fmt.Errorf("could not read go mod file %s: %w", goModPath, err)
	}
	goModFile, err := modfile.Parse(goModPath, goModBytes, nil)
	if err != nil {
		return VersionCheck{}, fmt.Errorf("could not parse go mod file %s: %w", goModPath, err)
	}

	var pin string
	for _, req := range goModFile.Require {
		if req.Mod.Path == threeportGoPath {
			pin = req.Mod.Version
		}
	}
	if pin == "" {
		return VersionCheck{
			Warning: fmt.Sprintf("%s does not require %s, so the SDK version cannot be checked", goModPath, threeportGoPath),
		}, nil
	}

	// a replace directive decides what code is built. Go applies one: the
	// replacement of the required version, and a replacement of that exact
	// version wins over one for every version. It does not chain, so a
	// replacement's own version is never looked up again
	required := pin
	var replacement *modfile.Replace
	for _, rep := range goModFile.Replace {
		switch {
		case rep.Old.Path != threeportGoPath:
		case rep.Old.Version == required:
			replacement = rep
		case rep.Old.Version == "" && (replacement == nil || replacement.Old.Version == ""):
			replacement = rep
		}
	}
	if replacement != nil {
		if replacement.New.Version == "" {
			return VersionCheck{
				Warning: fmt.Sprintf(
					"%s replaces %s with the local path %s, so the SDK version cannot be checked",
					goModPath, threeportGoPath, replacement.New.Path,
				),
			}, nil
		}
		pin = replacement.New.Version
	}

	sdkVersion = strings.TrimSpace(sdkVersion)
	if sdkCommit == "" {
		if pin != sdkVersion {
			return VersionCheck{Mismatch: fmt.Sprintf(
				"the SDK is %s but go.mod pins %s %s: use an SDK of the same version",
				sdkVersion, threeportGoPath, pin,
			)}, nil
		}
		return VersionCheck{}, nil
	}

	headVersion := sdkVersion + "." + sdkCommit
	if !module.IsPseudoVersion(pin) {
		return VersionCheck{Mismatch: fmt.Sprintf(
			"the SDK is the Head build %s but go.mod pins %s %s, which is not that commit: "+
				"use an SDK of the pinned version, or pin the commit",
			headVersion, threeportGoPath, pin,
		)}, nil
	}
	rev, err := module.PseudoVersionRev(pin)
	if err != nil {
		return VersionCheck{}, fmt.Errorf("could not read the commit from pseudo-version %s: %w", pin, err)
	}
	if !strings.HasPrefix(rev, sdkCommit) {
		return VersionCheck{Mismatch: fmt.Sprintf(
			"the SDK is the Head build %s but go.mod pins %s %s, which is commit %s: "+
				"use an SDK built from that commit",
			headVersion, threeportGoPath, pin, rev,
		)}, nil
	}

	return VersionCheck{}, nil
}
