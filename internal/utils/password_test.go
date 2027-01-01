package utils

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// TestCostDefaultsAndTestOverride covers the production cost and the cheap test cost.
func TestCostDefaultsAndTestOverride(t *testing.T) {
	check := func(expected int) {
		hash, err := HashPassword([]byte("fictional-password"))
		require.NoError(t, err)
		require.NoError(t, bcrypt.CompareHashAndPassword(hash, []byte("fictional-password")))
		for _, h := range [][]byte{hash, DummyPasswordHash()} {
			got, err := bcrypt.Cost(h)
			require.NoError(t, err)
			require.Equal(t, expected, got)
		}
	}
	check(bcrypt.DefaultCost)
	t.Cleanup(func() { passwordCost = bcrypt.DefaultCost; dummyPasswordHash = sync.OnceValue(mustDummyPasswordHash) })
	UseMinimumPasswordCostForTests()
	check(bcrypt.MinCost)
}

// TestProductionCodeKeepsTheCost fails if non-test code lowers the cost or hashes on its own.
func TestProductionCodeKeepsTheCost(t *testing.T) {
	root := filepath.Join("..", "..")
	var offences []string
	files := 0
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "backlog") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			filepath.ToSlash(path) == "../../internal/utils/password.go" || strings.Contains(filepath.ToSlash(path), "/scripts/experiments/") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		files++
		ast.Inspect(parsed, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok {
				switch selector.Sel.Name {
				case "UseMinimumPasswordCostForTests", "GenerateFromPassword":
					offences = append(offences, path+": "+selector.Sel.Name)
				}
			}
			return true
		})
		return nil
	}))
	require.Greater(t, files, 100, "the walk must cover the repository")
	require.Empty(t, offences)
}
