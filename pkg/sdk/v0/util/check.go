package util

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/pmezard/go-difflib/difflib"
)

// checker records what 'threeport-sdk gen --check' finds. While it is active,
// WriteCodeToFile compares each file it is asked to write with the file on disk
// and writes nothing. It is package-level state because the 45 places that write
// generated code all go through WriteCodeToFile, and the check must reach every
// one of them without changing their signatures. Generation is single-threaded.
type checker struct {
	// excludeFiles are the paths in the SDK config's ExcludeFiles, as written.
	// Generation matches them exactly against the paths it builds, so the check
	// does too: a check that excluded a file generation would overwrite would
	// pass on what gen then destroys.
	excludeFiles []string

	// seen are the paths the generators asked to write.
	seen map[string]bool

	boilerplate []Finding
	scaffolds   []FileDrift
	excluded    []FileDrift
}

var active *checker

// Finding is a problem that fails the check.
type Finding struct {
	// Path is the file the finding is about. Empty if it is about the project.
	Path string

	// Message says what is wrong.
	Message string
}

// FileDrift is how far a file on disk is from what the SDK generates now.
type FileDrift struct {
	// Path is the file.
	Path string

	// Added is the number of lines the generated version has that the file
	// lacks.
	Added int

	// Removed is the number of lines the file has that the generated version
	// lacks.
	Removed int

	// Missing is true if the file is not on disk.
	Missing bool

	// NotCompared is true if the SDK generated nothing to compare the file with.
	NotCompared bool
}

// CheckReport is the result of a check.
type CheckReport struct {
	// Failures make the check fail.
	Failures []Finding

	// Scaffolds are scaffolded files that differ from what the SDK would
	// scaffold today. They are reported, not failed: scaffolds are meant to be
	// edited.
	Scaffolds []FileDrift

	// Excluded are the files in ExcludeFiles and how far each is from the
	// generated version.
	Excluded []FileDrift

	// IgnoredExclusions are ExcludeFiles entries that generation never matches,
	// because they are not written the way the SDK builds paths, such as
	// "./cmd/main_gen.go". Generation overwrites those files.
	IgnoredExclusions []string
}

// Failed returns true if the check found anything that fails it.
func (r CheckReport) Failed() bool {
	return len(r.Failures) > 0
}

// EnableCheck puts the SDK in check mode: generated code is compared with the
// files on disk instead of written. excludeFiles are the paths in the SDK
// config's ExcludeFiles.
func EnableCheck(excludeFiles []string) {
	active = &checker{excludeFiles: slices.Clone(excludeFiles), seen: map[string]bool{}}
}

// DisableCheck leaves check mode and discards what was recorded.
func DisableCheck() {
	active = nil
}

// CheckEnabled returns true in check mode.
func CheckEnabled() bool {
	return active != nil
}

// IsExcluded returns true if path is in excludeFiles, so the generator skips it.
// In check mode it returns false, so the generator takes its write path:
// WriteCodeToFile then measures how far the excluded file is from the generated
// version instead of writing.
func IsExcluded(excludeFiles []string, path string) bool {
	if CheckEnabled() {
		return false
	}
	return slices.Contains(excludeFiles, path)
}

// isExcluded applies the rule generation applies: an exact match.
func (c *checker) isExcluded(path string) bool {
	return slices.Contains(c.excludeFiles, path)
}

// CheckJenFile compares generated code with the file on disk and records the
// result. See CheckFile.
func CheckJenFile(jenFile *jen.File, path string, overwrite bool) error {
	var buf bytes.Buffer
	if err := jenFile.Render(&buf); err != nil {
		return fmt.Errorf("failed to render generated source code at filepath %s: %w", path, err)
	}
	return CheckFile(path, buf.Bytes(), overwrite)
}

// CheckFile compares generated content with the file on disk and records the
// result. boilerplate is true for a file the SDK regenerates on every run.
func CheckFile(path string, generated []byte, boilerplate bool) error {
	c := active
	if c == nil {
		return errors.New("check mode is not enabled")
	}
	c.seen[path] = true

	onDisk, err := os.ReadFile(path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return fmt.Errorf("failed to read %s to check it: %w", path, err)
	}

	added, removed := 0, 0
	if !missing {
		added, removed = lineDiff(string(onDisk), string(generated))
	}
	drift := FileDrift{Path: path, Added: added, Removed: removed, Missing: missing}

	switch {
	case c.isExcluded(path):
		c.excluded = append(c.excluded, drift)
	case boilerplate:
		if missing {
			c.boilerplate = append(c.boilerplate, Finding{
				Path:    path,
				Message: "boilerplate file is missing: run 'threeport-sdk gen'",
			})
		} else if added > 0 || removed > 0 {
			c.boilerplate = append(c.boilerplate, Finding{
				Path: path,
				Message: fmt.Sprintf(
					"boilerplate file differs from what the SDK generates (+%d -%d lines): run 'threeport-sdk gen'",
					added, removed,
				),
			})
		}
	default:
		// a missing scaffold is created by the next gen, and an edited one is
		// expected
		if !missing && (added > 0 || removed > 0) {
			c.scaffolds = append(c.scaffolds, drift)
		}
	}

	return nil
}

// FinishCheck ends the check and returns its report. It also checks every file
// in ExcludeFiles for the boilerplate header: a file the module has taken over
// but that still says "do not edit" is a file nobody has taken ownership of.
func FinishCheck() (CheckReport, error) {
	c := active
	if c == nil {
		return CheckReport{}, errors.New("check mode is not enabled")
	}

	report := CheckReport{
		Failures:  append([]Finding{}, c.boilerplate...),
		Scaffolds: c.scaffolds,
		Excluded:  c.excluded,
	}

	for _, path := range c.excludeFiles {
		// generation never matches an entry that is not clean, so it does not
		// exclude the file: it is not a file the module has taken over
		if filepath.Clean(path) != path {
			report.IgnoredExclusions = append(report.IgnoredExclusions, path)
			continue
		}

		onDisk, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return CheckReport{}, fmt.Errorf("failed to read excluded file %s: %w", path, err)
		}
		if hasBoilerplateHeader(onDisk) {
			report.Failures = append(report.Failures, Finding{
				Path: path,
				Message: "file is in ExcludeFiles but still carries the boilerplate header, " +
					"so it looks like generated code nobody maintains: " +
					"remove it from ExcludeFiles to have the SDK generate it, " +
					"or replace the header to take it over",
			})
		}
		if !c.seen[path] {
			report.Excluded = append(report.Excluded, FileDrift{Path: path, NotCompared: true})
		}
	}

	sort.Slice(report.Failures, func(i, j int) bool { return report.Failures[i].Path < report.Failures[j].Path })
	sort.Slice(report.Scaffolds, func(i, j int) bool { return report.Scaffolds[i].Path < report.Scaffolds[j].Path })
	sort.Slice(report.Excluded, func(i, j int) bool { return report.Excluded[i].Path < report.Excluded[j].Path })

	return report, nil
}

// hasBoilerplateHeader returns true if the file starts with a comment holding
// the boilerplate header. Only the leading comment counts: a file that quotes
// the header further down is not boilerplate. Generated YAML comments with #.
func hasBoilerplateHeader(content []byte) bool {
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "//"), strings.HasPrefix(line, "#"):
			if strings.Contains(line, HeaderCommentGenNoEdit) {
				return true
			}
		default:
			return false
		}
	}
	return false
}

// lineDiff counts the lines b has that a lacks and the lines a has that b lacks.
func lineDiff(a, b string) (added, removed int) {
	matcher := difflib.NewMatcher(difflib.SplitLines(a), difflib.SplitLines(b))
	for _, op := range matcher.GetOpCodes() {
		switch op.Tag {
		case 'r':
			removed += op.I2 - op.I1
			added += op.J2 - op.J1
		case 'd':
			removed += op.I2 - op.I1
		case 'i':
			added += op.J2 - op.J1
		}
	}
	return added, removed
}
