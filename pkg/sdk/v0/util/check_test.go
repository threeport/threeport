package util

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dave/jennifer/jen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jenFileWithHeader returns a file with a one-function body and the header.
func jenFileWithHeader(header, fn string) *jen.File {
	f := jen.NewFile("cmd")
	f.HeaderComment(header)
	f.Func().Id(fn).Params().Block()
	return f
}

// writeFile writes a file under the working directory.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
}

// startCheck enters a temp dir and check mode.
func startCheck(t *testing.T, excludeFiles ...string) {
	t.Helper()
	t.Chdir(t.TempDir())
	EnableCheck(excludeFiles)
	t.Cleanup(DisableCheck)
}

// snapshot lists everything under the working directory with its content.
func snapshot(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			files[path+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		files[path] = string(b)
		return err
	}))
	return files
}

func TestCheckPassesOnFreshlyGeneratedCode(t *testing.T) {
	t.Chdir(t.TempDir())
	_, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenNoEdit, "A"), "cmd/a_gen.go", true)
	require.NoError(t, err)

	EnableCheck(nil)
	t.Cleanup(DisableCheck)
	written, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenNoEdit, "A"), "cmd/a_gen.go", true)
	require.NoError(t, err)
	assert.False(t, written)

	report, err := FinishCheck()
	require.NoError(t, err)
	assert.False(t, report.Failed(), "%+v", report.Failures)
}

func TestCheckWritesNothing(t *testing.T) {
	startCheck(t)
	before := snapshot(t)

	// neither a new boilerplate file nor a new scaffold, in a directory that
	// does not exist, is created
	_, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenNoEdit, "A"), "new/dir/a_gen.go", true)
	require.NoError(t, err)
	_, err = WriteCodeToFile(jenFileWithHeader(HeaderCommentGenMod, "B"), "other/dir/b.go", false)
	require.NoError(t, err)

	assert.Equal(t, before, snapshot(t))
}

func TestCheckFailsOnAnEditedBoilerplateFile(t *testing.T) {
	startCheck(t)
	writeFile(t, "cmd/a_gen.go", "package cmd // hand edit\n")

	_, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenNoEdit, "A"), "cmd/a_gen.go", true)
	require.NoError(t, err)

	report, err := FinishCheck()
	require.NoError(t, err)
	require.True(t, report.Failed())
	assert.Equal(t, "cmd/a_gen.go", report.Failures[0].Path)
	assert.Contains(t, report.Failures[0].Message, "differs")

	// the file is as it was
	b, _ := os.ReadFile("cmd/a_gen.go")
	assert.Equal(t, "package cmd // hand edit\n", string(b))
}

func TestCheckFailsOnAMissingBoilerplateFile(t *testing.T) {
	startCheck(t)

	_, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenNoEdit, "A"), "cmd/a_gen.go", true)
	require.NoError(t, err)

	report, err := FinishCheck()
	require.NoError(t, err)
	require.True(t, report.Failed())
	assert.Contains(t, report.Failures[0].Message, "missing")
}

func TestCheckReportsAnOutdatedScaffoldWithoutFailing(t *testing.T) {
	startCheck(t)
	writeFile(t, "cmd/install.go", "// "+HeaderCommentGenMod+"\n\npackage cmd\n\nfunc Old() {}\n")

	_, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenMod, "New"), "cmd/install.go", false)
	require.NoError(t, err)

	report, err := FinishCheck()
	require.NoError(t, err)
	assert.False(t, report.Failed())
	require.Len(t, report.Scaffolds, 1)
	assert.Equal(t, "cmd/install.go", report.Scaffolds[0].Path)
	assert.Positive(t, report.Scaffolds[0].Added)
	assert.Positive(t, report.Scaffolds[0].Removed)
}

func TestCheckIgnoresAScaffoldThatMatchesOrIsMissing(t *testing.T) {
	startCheck(t)
	scaffold := jenFileWithHeader(HeaderCommentGenMod, "Same")
	_, err := scaffoldToDisk(scaffold, "cmd/same.go")
	require.NoError(t, err)

	_, err = WriteCodeToFile(scaffold, "cmd/same.go", false)
	require.NoError(t, err)
	_, err = WriteCodeToFile(scaffold, "cmd/never_created.go", false)
	require.NoError(t, err)

	report, err := FinishCheck()
	require.NoError(t, err)
	assert.False(t, report.Failed())
	assert.Empty(t, report.Scaffolds)
}

// scaffoldToDisk writes a file as gen would, outside check mode.
func scaffoldToDisk(f *jen.File, path string) (bool, error) {
	saved := active
	active = nil
	defer func() { active = saved }()
	return WriteCodeToFile(f, path, true)
}

func TestCheckFailsOnAnExcludedFileWithTheBoilerplateHeader(t *testing.T) {
	startCheck(t, "cmd/install_gen.go")
	writeFile(t, "cmd/install_gen.go", "// "+HeaderCommentGenNoEdit+"\n\npackage cmd\n")

	report, err := FinishCheck()
	require.NoError(t, err)
	require.True(t, report.Failed())
	assert.Equal(t, "cmd/install_gen.go", report.Failures[0].Path)
	assert.Contains(t, report.Failures[0].Message, "ExcludeFiles")
}

func TestCheckPassesAnExcludedFileThatTheModuleOwns(t *testing.T) {
	startCheck(t, "cmd/install.go")
	writeFile(t, "cmd/install.go", "// installer maintained by the module\n\npackage cmd\n\nfunc Mine() {}\n")

	// check mode makes IsExcluded false so the generator reaches its write,
	// where the file is measured instead
	assert.False(t, IsExcluded([]string{"cmd/install.go"}, "cmd/install.go"))
	_, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenNoEdit, "Generated"), "cmd/install.go", true)
	require.NoError(t, err)

	report, err := FinishCheck()
	require.NoError(t, err)
	assert.False(t, report.Failed(), "%+v", report.Failures)
	require.Len(t, report.Excluded, 1)
	assert.Equal(t, "cmd/install.go", report.Excluded[0].Path)
	assert.Positive(t, report.Excluded[0].Added)
	assert.Positive(t, report.Excluded[0].Removed)
	assert.Empty(t, report.Scaffolds, "an excluded file is not also a scaffold")
}

func TestCheckListsAnExcludedFileTheGeneratorNeverReached(t *testing.T) {
	startCheck(t, "cmd/odd.go")
	writeFile(t, "cmd/odd.go", "package cmd\n")

	report, err := FinishCheck()
	require.NoError(t, err)
	require.Len(t, report.Excluded, 1)
	assert.True(t, report.Excluded[0].NotCompared)
}

func TestHasBoilerplateHeaderOnlyCountsTheLeadingComment(t *testing.T) {
	assert.True(t, hasBoilerplateHeader([]byte("// "+HeaderCommentGenNoEdit+"\n\npackage x\n")))
	assert.True(t, hasBoilerplateHeader([]byte("\n// other\n// "+HeaderCommentGenNoEdit+"\npackage x\n")))
	assert.False(t, hasBoilerplateHeader([]byte("// "+HeaderCommentGenMod+"\n\npackage x\n")))
	assert.False(t, hasBoilerplateHeader([]byte("package x\n\n// "+HeaderCommentGenNoEdit+"\n")))
	assert.True(t, hasBoilerplateHeader([]byte("# "+HeaderCommentGenNoEdit+"\n\nname: x\n")))
	assert.False(t, hasBoilerplateHeader([]byte("name: x\n\n# "+HeaderCommentGenNoEdit+"\n")))
	assert.False(t, hasBoilerplateHeader(nil))
}

func TestIsExcludedOutsideCheckModeIsContains(t *testing.T) {
	DisableCheck()
	assert.True(t, IsExcluded([]string{"a.go", "b.go"}, "b.go"))
	assert.False(t, IsExcluded([]string{"a.go"}, "c.go"))
}

func TestLineDiff(t *testing.T) {
	added, removed := lineDiff("a\nb\nc\n", "a\nb\nc\n")
	assert.Equal(t, 0, added+removed)
	added, removed = lineDiff("a\nb\nc\n", "a\nX\nc\nd\n")
	assert.Equal(t, 2, added)
	assert.Equal(t, 1, removed)
}

// TestCheckMatchesExcludeFilesTheWayGenerationDoes covers an entry that is not
// written the way the SDK builds paths. Generation compares exactly, so it
// ignores "./cmd/main_gen.go" and overwrites cmd/main_gen.go: a check that
// treated the file as excluded would pass on a file gen is about to destroy.
func TestCheckMatchesExcludeFilesTheWayGenerationDoes(t *testing.T) {
	const entry = "./cmd/main_gen.go"
	const generated = "cmd/main_gen.go"

	// outside check mode the entry does not exclude the generated path
	DisableCheck()
	assert.False(t, IsExcluded([]string{entry}, generated))

	startCheck(t, entry)
	writeFile(t, generated, "package cmd // the module's own code, no header\n")

	_, err := WriteCodeToFile(jenFileWithHeader(HeaderCommentGenNoEdit, "A"), generated, true)
	require.NoError(t, err)

	report, err := FinishCheck()
	require.NoError(t, err)

	// gen would overwrite the file, so the check fails on it as on any edited
	// boilerplate, and does not list it as excluded
	require.True(t, report.Failed())
	assert.Equal(t, generated, report.Failures[0].Path)
	assert.Contains(t, report.Failures[0].Message, "differs")
	assert.Empty(t, report.Excluded)
	assert.Equal(t, []string{entry}, report.IgnoredExclusions)
}

// TestCheckDoesNotReadAnIgnoredExclusionForTheBoilerplateHeader covers the
// entry's file carrying the header: generation owns it, so there is no
// "excluded but still boilerplate" to report, only the ignored entry.
func TestCheckDoesNotReadAnIgnoredExclusionForTheBoilerplateHeader(t *testing.T) {
	startCheck(t, "./cmd/main_gen.go")
	writeFile(t, "cmd/main_gen.go", "// "+HeaderCommentGenNoEdit+"\n\npackage cmd\n")

	report, err := FinishCheck()
	require.NoError(t, err)

	assert.False(t, report.Failed(), "%+v", report.Failures)
	assert.Empty(t, report.Excluded)
	assert.Equal(t, []string{"./cmd/main_gen.go"}, report.IgnoredExclusions)
}

func TestCheckReportsNoIgnoredExclusionsForCleanEntries(t *testing.T) {
	startCheck(t, "cmd/main_gen.go")

	report, err := FinishCheck()
	require.NoError(t, err)

	assert.Empty(t, report.IgnoredExclusions)
}
