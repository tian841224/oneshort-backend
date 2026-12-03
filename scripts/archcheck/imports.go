// 用途：檢查套件之間的 import 規則（docs/framework/03 §1），例如 domain 不能 import 資料庫、
// app 不能依賴 HTTP、模組之間只能透過對方的根套件溝通、只有特定層可以用 Gin。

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

// classify 回傳 internal/<模組>[/<層>[/...]] 套件的（模組, 層）。
// 模組根套件的層是 ""，app/ports 的層是 "ports"（它有自己的規則）。不是業務模組時 ok 為 false。
func classify(path string) (module, layer string, ok bool) {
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
	if parts[1] == "app" && len(parts) > 2 && parts[2] == "ports" {
		return parts[0], "ports", true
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
		return "only httpapi, platform/httpx and the composition root may use Gin"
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

	mod, layer, ok := classify(from)
	if !ok {
		return ""
	}
	impMod, impLayer, impIsModule := classify(imp)
	own := impIsModule && impMod == mod
	other := impIsModule && impMod != mod

	// 除了 module 層以外的共同規則：其他模組只能透過它的根套件使用。
	if other && impLayer != "" && layer != "module" {
		return "other modules may only be imported through their root package (" + impMod + ")"
	}
	if other && impLayer != "" && layer == "module" {
		return "module may import other modules' root packages only"
	}

	switch layer {
	case "": // 模組根套件（對外公開的介面）
		if own {
			return "the module root package must not import its own sub-packages (import cycle)"
		}
		if other {
			return "the module root package must not import other modules"
		}
		return allowOnly(imp, "github.com/google/uuid", "kernel", "platform/db", "platform/principal", "platform/apperr")
	case "domain":
		if own && impLayer != "domain" {
			return "domain may import only its own domain sub-packages"
		}
		if other {
			return "domain must not import other modules"
		}
		if own {
			return ""
		}
		return allowOnly(imp, "github.com/google/uuid", "kernel", "platform/apperr")
	case "ports":
		if own && impLayer != "domain" && impLayer != "ports" {
			return "app/ports may import only its own domain"
		}
		if other {
			return "app/ports must not import other modules"
		}
		if own {
			return ""
		}
		return allowOnly(imp, "github.com/google/uuid", "kernel", "platform/db")
	case "store":
		if own && impLayer != "domain" && impLayer != "store" && impLayer != "ports" {
			return "store may import only its own domain, app/ports and sqlcgen"
		}
		if other {
			return "store must not import other modules"
		}
		if internalPkg(imp, "events") || internalPkg(imp, "app") || internalPkg(imp, "platform/httpx") {
			return "store must not import event payloads, HTTP code or the composition root"
		}
		return ""
	case "app":
		if own && impLayer != "domain" && impLayer != "ports" && impLayer != "app" {
			return "app may import only its own domain and app/ports (never its store)"
		}
		if imp == "net/http" || internalPkg(imp, "platform/httpx") {
			return "app must not depend on HTTP (net/http, platform/httpx, Gin)"
		}
		return ""
	case "httpapi":
		if own && impLayer != "app" && impLayer != "httpapi" {
			return "httpapi may import only its own app (no domain, no store)"
		}
		if other {
			return "httpapi must not import other modules"
		}
		if internalPkg(imp, "platform/db") {
			return "httpapi must not access the database"
		}
		return ""
	case "jobs":
		if own && impLayer != "app" {
			return "jobs may import only its own app"
		}
		if other {
			return "jobs must not import other modules"
		}
		return ""
	case "module":
		return ""
	default:
		// 其他子套件（例如 adapters）在另有規定前比照 app 的規則。
		if other {
			return "other modules may only be imported through their root package"
		}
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

// mayUseGin 回報 from 是否可以使用 Gin（httpapi、platform/httpx、組裝層、scripts）。
func mayUseGin(from string) bool {
	if internalPkg(from, "app") || internalPkg(from, "testkit") || internalPkg(from, "platform/httpx") ||
		strings.HasPrefix(from, modulePath+"/scripts/") {
		return true
	}
	_, layer, ok := classify(from)
	return ok && layer == "httpapi"
}
