// 用途：從產生碼檢查入口驗證檔案差異、隔離產生及更新行為。

package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRun_CheckDetectsGeneratedChangesWithoutChangingWorkspace(t *testing.T) {
	cases := []struct {
		name    string
		current map[string]string
		wanted  map[string]string
		diff    string
	}{
		{"unchanged", map[string]string{"db.go": "package generated\n"}, map[string]string{"db.go": "package generated\n"}, ""},
		{"missing file", map[string]string{"db.go": "package generated\n"}, map[string]string{"db.go": "package generated\n", "new.sql.go": "package generated\n"}, "新增 internal/example/sqlcgen/new.sql.go"},
		{"changed file", map[string]string{"db.go": "package old\n"}, map[string]string{"db.go": "package generated\n"}, "修改 internal/example/sqlcgen/db.go"},
		{"stale file", map[string]string{"db.go": "package generated\n", "old.sql.go": "package generated\n"}, map[string]string{"db.go": "package generated\n"}, "刪除 internal/example/sqlcgen/old.sql.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, tc.current)
			before := readFiles(t, root)
			var output bytes.Buffer
			err := run(context.Background(), root, generator(t, tc.wanted, false), false, &output)
			if tc.diff == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.Contains(t, output.String(), tc.diff)
			}
			require.Equal(t, before, readFiles(t, root), "檢查不能改動產生碼或其他未提交檔案")
		})
	}
}

func TestRun_WriteSynchronizesGeneratedFilesAndPreservesOtherChanges(t *testing.T) {
	root := fixture(t, map[string]string{"db.go": "package old\n", "stale.sql.go": "package old\n"})
	wanted := map[string]string{"db.go": "package generated\n", "new.sql.go": "package generated\n"}
	var output bytes.Buffer
	require.NoError(t, run(context.Background(), root, generator(t, wanted, false), true, &output))

	require.Equal(t, "package generated\n", readFiles(t, root)["internal/example/sqlcgen/db.go"])
	require.Equal(t, "package generated\n", readFiles(t, root)["internal/example/sqlcgen/new.sql.go"])
	require.NotContains(t, readFiles(t, root), "internal/example/sqlcgen/stale.sql.go")
	require.Equal(t, "dirty application change\n", readFiles(t, root)["internal/example/feature.go"])
	require.Equal(t, "dirty notes\n", readFiles(t, root)["README.md"])
	require.NoError(t, run(context.Background(), root, generator(t, wanted, false), false, &output))
}

func TestRun_GeneratorFailurePreservesWorkspace(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run(fmt.Sprintf("write=%t", write), func(t *testing.T) {
			root := fixture(t, map[string]string{"db.go": "package original\n"})
			before := readFiles(t, root)
			var output bytes.Buffer
			err := run(context.Background(), root, generator(t, map[string]string{"partial.go": "partial\n"}, true), write, &output)
			require.Error(t, err)
			require.Contains(t, err.Error(), "產生失敗")
			require.Equal(t, before, readFiles(t, root))
		})
	}
}

func TestRun_WriteCreatesMissingGeneratedDirectory(t *testing.T) {
	root := fixture(t, nil)
	var output bytes.Buffer
	require.NoError(t, run(context.Background(), root, generator(t, map[string]string{"db.go": "package generated\n"}, false), true, &output))
	require.Equal(t, "package generated\n", readFiles(t, root)["internal/example/sqlcgen/db.go"])
}

func createDirLink(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		script := "$ErrorActionPreference = 'Stop'; New-Item -ItemType Junction -Path '" +
			strings.ReplaceAll(link, "'", "''") + "' -Target '" + strings.ReplaceAll(target, "'", "''") + "' | Out-Null"
		result, err := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
		require.NoError(t, err, string(result))
		return
	}
	require.NoError(t, os.Symlink(target, link))
}

func TestRun_RejectsLinkedGeneratedDirectory(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run(fmt.Sprintf("write=%t", write), func(t *testing.T) {
			root := fixture(t, nil)
			outside := t.TempDir()
			writeFile(t, filepath.Join(outside, "db.go"), "outside data\n")
			createDirLink(t, filepath.Join(root, "internal/example/sqlcgen"), outside)
			var output bytes.Buffer
			err := run(context.Background(), root, generator(t, map[string]string{"db.go": "package generated\n"}, false), write, &output)
			require.Error(t, err)
			require.Equal(t, map[string]string{"db.go": "outside data\n"}, readFiles(t, outside))
		})
	}
}

func TestRun_AllowsUnrelatedSymlinkUnderInternal(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run(fmt.Sprintf("write=%t", write), func(t *testing.T) {
			root := fixture(t, map[string]string{"db.go": "package generated\n"})
			outsideDir := t.TempDir()
			writeFile(t, filepath.Join(outsideDir, "sample.json"), "{}\n")

			testdataDir := filepath.Join(root, "internal/example/testdata")
			require.NoError(t, os.MkdirAll(testdataDir, 0o700))
			createDirLink(t, filepath.Join(testdataDir, "linked-dir"), outsideDir)
			brokenTarget := t.TempDir()
			createDirLink(t, filepath.Join(testdataDir, "broken-link"), brokenTarget)
			require.NoError(t, os.RemoveAll(brokenTarget))
			if runtime.GOOS != "windows" {
				outsideFile := filepath.Join(t.TempDir(), "file.json")
				writeFile(t, outsideFile, "{}\n")
				require.NoError(t, os.Symlink(outsideFile, filepath.Join(testdataDir, "linked-file.json")))
			}

			var output bytes.Buffer
			err := run(context.Background(), root, generator(t, map[string]string{"db.go": "package generated\n"}, false), write, &output)
			require.NoError(t, err)
		})
	}
}

func TestRun_RejectsLinkedAncestorOfGeneratedDirectory(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run(fmt.Sprintf("write=%t", write), func(t *testing.T) {
			root := fixture(t, nil)
			outside := t.TempDir()
			writeFile(t, filepath.Join(outside, "sqlcgen/db.go"), "outside data\n")
			require.NoError(t, os.RemoveAll(filepath.Join(root, "internal/example")))
			createDirLink(t, filepath.Join(root, "internal/example"), outside)

			var output bytes.Buffer
			err := run(context.Background(), root, generator(t, map[string]string{"db.go": "package generated\n"}, false), write, &output)
			require.Error(t, err)
			require.Equal(t, "outside data\n", readFiles(t, outside)["sqlcgen/db.go"])
		})
	}
}

func TestOutputPath_RejectsPathsOutsideGeneratedScope(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"../outside.go", "internal/example/feature.go", "internal/example/sqlcgen/../../feature.go"} {
		_, err := outputPath(root, name)
		require.Error(t, err, name)
	}
}

// TestFixtureGenerator 是外部產生器的手寫替身，只在子程序收到 fixture 參數時執行。
func TestFixtureGenerator(t *testing.T) {
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) != 3 {
		return
	}
	for _, input := range []string{"sqlc.yaml", "go.mod", "go.sum", "db/queries/example.sql", "db/migrations/example.sql"} {
		_, err := os.Stat(input)
		require.NoError(t, err)
	}
	for name, content := range readFiles(t, args[1]) {
		writeFile(t, filepath.Join("internal/example/sqlcgen", filepath.FromSlash(name)), content)
	}
	if args[2] == "fail" {
		os.Exit(2)
	}
}

func generator(t *testing.T, files map[string]string, fail bool) []string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		writeFile(t, filepath.Join(dir, name), content)
	}
	executable, err := os.Executable()
	require.NoError(t, err)
	mode := "ok"
	if fail {
		mode = "fail"
	}
	return []string{executable, "-test.run=^TestFixtureGenerator$", "--", dir, mode}
}

func fixture(t *testing.T, generated map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"sqlc.yaml":                   "version: \"2\"\n",
		"go.mod":                      "module example\n",
		"go.sum":                      "",
		"db/queries/example.sql":      "SELECT 1;\n",
		"db/migrations/example.sql":   "CREATE SCHEMA example;\n",
		"internal/example/feature.go": "dirty application change\n",
		"README.md":                   "dirty notes\n",
	} {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	for name, content := range generated {
		writeFile(t, filepath.Join(root, "internal/example/sqlcgen", name), content)
	}
	return root
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func readFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[strings.ReplaceAll(rel, "\\", "/")] = string(content)
		return nil
	}))
	return files
}
