package fixture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestErrorPathDoesNotAcknowledge covers every generated error path.
// Each path requeues the message and does not acknowledge it.
func TestErrorPathDoesNotAcknowledge(t *testing.T) {
	// find the generated reconcilers
	files := generatedReconcilers(t, moduleRoot(t))
	require.NotEmpty(t, files)

	// check each error path requeues and does not acknowledge
	for _, path := range files {
		source, err := os.ReadFile(path)
		require.NoError(t, err)
		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, path, source, 0)
		require.NoError(t, err)

		blocks := 0
		ast.Inspect(file, func(node ast.Node) bool {
			statement, ok := node.(*ast.IfStmt)
			if !ok || !operationErrCheck(statement.Cond) {
				return true
			}
			blocks++
			requeue, release := requeueAndRelease(statement.Body)
			if requeue == 0 || release != 0 {
				position := fileSet.Position(statement.Pos())
				t.Errorf("%s:%d requeues %d times and acknowledges %d times", position.Filename, position.Line, requeue, release)
			}
			return true
		})
		require.NotZero(t, blocks, path)
	}
}

// moduleRoot returns the module directory that contains this test.
func moduleRoot(t *testing.T) string {
	t.Helper()

	// walk up from this file to the module directory
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, parent, dir)
		dir = parent
	}
}

// generatedReconcilers returns generated reconciler sources under root.
func generatedReconcilers(t *testing.T, root string) []string {
	t.Helper()

	// collect generated reconciler sources
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && (entry.Name() == "vendor" || entry.Name() == ".git") {
			return fs.SkipDir
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), "_reconciler_gen.go") {
			files = append(files, path)
		}
		return nil
	})
	require.NoError(t, err)
	return files
}

// operationErrCheck reports whether cond is the handler error check.
func operationErrCheck(cond ast.Expr) bool {
	// compare the handler error to nil
	comparison, ok := cond.(*ast.BinaryExpr)
	if !ok || comparison.Op != token.NEQ {
		return false
	}
	left, leftOK := comparison.X.(*ast.Ident)
	right, rightOK := comparison.Y.(*ast.Ident)
	return leftOK && rightOK && left.Name == "operationErr" && right.Name == "nil"
}

// requeueAndRelease counts requeue calls and acknowledge calls in body.
func requeueAndRelease(body ast.Node) (requeue int, release int) {
	// count requeue and acknowledge calls
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch selector.Sel.Name {
		case "UnlockAndRequeue":
			requeue++
		case "ReleaseLock":
			release++
		}
		return true
	})
	return requeue, release
}
