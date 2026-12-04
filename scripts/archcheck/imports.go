// 用途：檢查套件之間的 import 規則（docs/framework/03 §1），例如模組之間只能透過對方的主套件溝通、
// 不能 import 對方的 sqlcgen；domain 子套件維持純淨；platform 不 import 業務模組；只有特定位置可以用 Gin。

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// modulePath 是本專案的 Go module 路徑。
const modulePath = "github.com/tian841224/oneshort-backend"

// pkg 是 `go list -json` 輸出中需要的欄位。Imports 不含只有測試才 import 的套件。
type pkg struct {
	ImportPath string
	Imports    []string
}

// listPackages 用 `go list` 列出專案所有套件與它們的 import。
func listPackages(root string) ([]pkg, error) {
	cmd := exec.CommandContext(context.Background(), "go", "list", "-json", "./...")
	cmd.Dir = root
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list: %w: %s", err, stderr.String())
	}
	var pkgs []pkg
	dec := json.NewDecoder(&out)
	for {
		var p pkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

// infra 是 internal/ 底下不是業務模組的目錄。
var infra = map[string]bool{"app": true, "events": true, "platform": true, "kernel": true, "testkit": true}

// classify 回傳 internal/<模組>[/<子套件>[/...]] 套件的（模組, 子套件）。
// 模組主套件的子套件是 ""；不是業務模組時 ok 為 false。
func classify(path string) (module, sub string, ok bool) {
	rest, found := strings.CutPrefix(path, modulePath+"/internal/")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if infra[parts[0]] {
		return "", "", false
	}
	if len(parts) == 1 {
		return parts[0], "", true
	}
	return parts[0], parts[1], true
}

// isStd 回報是否為 Go 標準函式庫套件。
func isStd(path string) bool {
	first := strings.SplitN(path, "/", 2)[0]
	return !strings.Contains(first, ".")
}

// internalPkg 回報 path 是否為 internal/<name> 或其子套件。
func internalPkg(path, name string) bool {
	p := modulePath + "/internal/" + name
	return path == p || strings.HasPrefix(path, p+"/")
}

// checkImports 對所有直接 import 套用 docs/framework/03 §1 的依賴規則表。
func checkImports(pkgs []pkg) []string {
	var v []string
	for _, p := range pkgs {
		for _, imp := range p.Imports {
			if msg := importViolation(p.ImportPath, imp); msg != "" {
				v = append(v, fmt.Sprintf("%s imports %s: %s", strings.TrimPrefix(p.ImportPath, modulePath+"/"), strings.TrimPrefix(imp, modulePath+"/"), msg))
			}
		}
	}
	return v
}

// importViolation 回傳 from import imp 違反的規則；沒違反時回傳空字串。
func importViolation(from, imp string) string {
	if internalPkg(imp, "testkit") && !internalPkg(from, "testkit") {
		return "testkit is for *_test.go files only"
	}
	if isGin(imp) && !mayUseGin(from) {
		return "only a business module's http*.go, platform/httpx and the composition root may use Gin"
	}
	if strings.HasPrefix(from, modulePath+"/scripts/") || strings.HasPrefix(from, modulePath+"/cmd/") ||
		internalPkg(from, "app") || internalPkg(from, "testkit") {
		return ""
	}
	if internalPkg(from, "events") {
		return allowOnly(imp, "github.com/google/uuid", "kernel")
	}
	if internalPkg(from, "kernel") {
		if isStd(imp) || imp == "github.com/google/uuid" || internalPkg(imp, "kernel") {
			return ""
		}
		return "kernel may import only the standard library, google/uuid and kernel"
	}
	if internalPkg(from, "platform") {
		if m, _, ok := classify(imp); ok {
			return "platform must not import business module " + m + " (define an interface in platform instead)"
		}
		if internalPkg(imp, "app") || internalPkg(imp, "events") {
			return "platform must not import the composition root or event payloads"
		}
		return ""
	}

	mod, sub, ok := classify(from)
	if !ok {
		return ""
	}
	impMod, impSub, impIsModule := classify(imp)
	if impIsModule && impMod != mod && impSub != "" {
		return "other modules may only be imported through their main package (" + impMod + "), never sqlcgen or other sub-packages"
	}
	if internalPkg(imp, "app") {
		return "business modules must not import the composition root"
	}

	switch sub {
	case "domain":
		if impIsModule && impMod != mod {
			return "domain must not import other modules"
		}
		if impIsModule && impSub != "domain" {
			return "domain must not import its module's main package or sqlcgen"
		}
		if impIsModule {
			return ""
		}
		return allowOnly(imp, "github.com/google/uuid", "kernel", "platform/apperr")
	case "sqlcgen":
		return "" // 產生碼，由 sqlc 決定 import
	default:
		// 主套件（與其他按需建立的子套件）可以 import 本模組子套件、其他模組主套件、kernel、platform、events。
		return ""
	}
}

// allowOnly 只允許標準函式庫與列出的路徑（internal 套件名稱相對於 internal/）。
func allowOnly(imp string, allowed ...string) string {
	if isStd(imp) {
		return ""
	}
	for _, a := range allowed {
		if strings.Contains(a, ".") {
			if imp == a {
				return ""
			}
			continue
		}
		if internalPkg(imp, a) {
			return ""
		}
	}
	return "not in the allowed import list"
}

// isGin 回報是否為 Gin 套件。
func isGin(path string) bool {
	return path == "github.com/gin-gonic/gin" || strings.HasPrefix(path, "github.com/gin-gonic/gin/")
}

// mayUseGin 回報 from 是否可以 import Gin：platform/httpx、組裝層、scripts，以及業務模組主套件。
// 業務模組主套件內只有 http*.go 可以 import Gin，由 checkGinFiles 逐檔檢查。
func mayUseGin(from string) bool {
	if internalPkg(from, "app") || internalPkg(from, "testkit") || internalPkg(from, "platform/httpx") ||
		strings.HasPrefix(from, modulePath+"/scripts/") {
		return true
	}
	_, sub, ok := classify(from)
	return ok && sub == ""
}
