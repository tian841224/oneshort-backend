// Command checkgenerate 在隔離目錄產生 sqlc 程式碼，再比較或更新工作目錄中的產生檔。
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func main() {
	write := flag.Bool("write", false, "更新工作目錄中的 sqlc 產生檔")
	flag.Parse()
	root, err := os.Getwd()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err = run(ctx, root, flag.Args(), *write, os.Stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run 先在空目錄執行產生器；檢查模式不寫入工作目錄，更新模式只同步 sqlcgen 內的 Go 檔案。
func run(ctx context.Context, root string, command []string, write bool, output io.Writer) error {
	if len(command) == 0 {
		return fmt.Errorf("請提供 sqlc 產生指令")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(absRoot)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "oneshort-generated-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	for _, name := range []string{"sqlc.yaml", "go.mod", "go.sum", "db"} {
		if err := copyInput(root, scratch, name); err != nil {
			return fmt.Errorf("複製產生器輸入失敗：%w", err)
		}
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = scratch
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sqlc 產生失敗：%w", err)
	}
	wanted, err := generatedFiles(scratch)
	if err != nil {
		return err
	}
	current, err := generatedFiles(root)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(current)+len(wanted))
	for name := range current {
		names = append(names, name)
	}
	for name := range wanted {
		if _, exists := current[name]; !exists {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var changed []string
	for _, name := range names {
		before, existsBefore := current[name]
		after, existsAfter := wanted[name]
		if existsBefore == existsAfter && bytes.Equal(before, after) {
			continue
		}
		if _, err := outputPath(root, name); err != nil {
			return err
		}
		changed = append(changed, name)
	}
	for _, name := range changed {
		action := "修改"
		if _, exists := current[name]; !exists {
			action = "新增"
		} else if _, exists := wanted[name]; !exists {
			action = "刪除"
		}
		if write {
			path, err := outputPath(root, name)
			if err != nil {
				return err
			}
			if content, exists := wanted[name]; exists {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					return fmt.Errorf("更新產生碼 %s 失敗（請重新執行 make generate 收斂）：%w", name, err)
				}
				if err := os.WriteFile(path, content, 0o600); err != nil {
					return fmt.Errorf("更新產生碼 %s 失敗（請重新執行 make generate 收斂）：%w", name, err)
				}
			} else if err := os.Remove(path); err != nil {
				return fmt.Errorf("更新產生碼 %s 失敗（請重新執行 make generate 收斂）：%w", name, err)
			}
		}
		_, _ = fmt.Fprintf(output, "%s %s\n", action, name)
	}
	if len(changed) > 0 && !write {
		return fmt.Errorf("產生碼與 SQL 不一致，請執行 make generate")
	}
	return nil
}

func copyInput(root, destination, name string) error {
	source := filepath.Join(root, name)
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("產生器輸入不能使用符號連結：%s", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("產生器輸入必須是一般檔案：%s", path)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o600)
	})
}

func generatedFiles(root string) (map[string][]byte, error) {
	files := map[string][]byte{}
	base := filepath.Join(root, "internal")
	baseInfo, err := os.Lstat(base)
	if os.IsNotExist(err) {
		return files, nil
	}
	if err != nil {
		return nil, err
	}
	if baseInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("產生碼目錄與其上層不能使用符號連結：%s", base)
	}
	err = filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.Type()&os.ModeSymlink != 0 {
			if isGeneratedScope(rel) {
				return fmt.Errorf("產生碼目錄與其上層不能使用符號連結：%s", path)
			}
			info, statErr := os.Stat(path)
			if os.IsNotExist(statErr) {
				return nil
			}
			if statErr != nil {
				return statErr
			}
			if info.IsDir() {
				resolved, resolveErr := filepath.EvalSymlinks(path)
				if resolveErr != nil {
					return resolveErr
				}
				hasGenerated, walkErr := containsGeneratedDir(resolved)
				if walkErr != nil {
					return walkErr
				}
				if hasGenerated {
					return fmt.Errorf("產生碼目錄與其上層不能使用符號連結：%s", path)
				}
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if !strings.Contains(rel, "/sqlcgen/") || filepath.Ext(path) != ".go" {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("產生碼必須是一般檔案：%s", path)
		}
		files[rel], err = os.ReadFile(path)
		return err
	})
	return files, err
}

func isGeneratedScope(rel string) bool {
	return rel == "internal/sqlcgen" || strings.HasSuffix(rel, "/sqlcgen") || strings.Contains(rel, "/sqlcgen/")
}

var errFoundGeneratedDir = errors.New("found generated dir")

func containsGeneratedDir(dir string) (bool, error) {
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == "sqlcgen" && (entry.IsDir() || entry.Type()&os.ModeSymlink != 0) {
			return errFoundGeneratedDir
		}
		return nil
	})
	if errors.Is(err, errFoundGeneratedDir) {
		return true, nil
	}
	return false, err
}

// outputPath 限制更新位置，並拒絕既有符號連結或 junction 導向 repo 外的路徑。
func outputPath(root, name string) (string, error) {
	if filepath.ToSlash(filepath.Clean(filepath.FromSlash(name))) != name ||
		!filepath.IsLocal(name) || !strings.HasPrefix(name, "internal/") ||
		!strings.Contains(name, "/sqlcgen/") || filepath.Ext(name) != ".go" {
		return "", fmt.Errorf("產生碼路徑不合法：%s", name)
	}
	target := filepath.Join(root, filepath.FromSlash(name))
	for path := target; path != root; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("產生碼路徑不能使用符號連結：%s", path)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil || !filepath.IsLocal(rel) {
			return "", fmt.Errorf("產生碼路徑超出 repo：%s", path)
		}
	}
	return target, nil
}
