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

const modulePath = "github.com/tian841224/oneshort-server"

// pkg is the subset of `go list -json` we need. Imports excludes test-only imports.
type pkg struct {
	ImportPath string
	Imports    []string
}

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

// infra are internal top-level directories that are not business modules.
var infra = map[string]bool{"app": true, "apigen": true, "eventgen": true, "platform": true, "kernel": true, "testkit": true}

// classify returns (module, layer) for internal/<module>[/<layer>[/...]] packages.
// layer is "" for the module root package; internal/<module>/app/ports is its own layer
// "ports". ok is false for non-module packages.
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
	if len(parts) >= 3 && parts[1] == "app" && parts[2] == "ports" {
		return parts[0], "ports", true
	}
	return parts[0], parts[1], true
}

func isStd(path string) bool {
	first := strings.SplitN(path, "/", 2)[0]
	return !strings.Contains(first, ".")
}

func internalPkg(path, name string) bool {
	p := modulePath + "/internal/" + name
	return path == p || strings.HasPrefix(path, p+"/")
}

// checkImports applies the dependency table of docs/framework/03 §1 to direct imports.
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

func importViolation(from, imp string) string {
	if internalPkg(imp, "testkit") && !internalPkg(from, "testkit") {
		return "testkit is for *_test.go files only"
	}
	if strings.HasPrefix(from, modulePath+"/scripts/") || strings.HasPrefix(from, modulePath+"/cmd/") ||
		internalPkg(from, "app") || internalPkg(from, "testkit") || internalPkg(from, "apigen") || internalPkg(from, "eventgen") {
		return ""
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
		if internalPkg(imp, "app") || internalPkg(imp, "apigen") || internalPkg(imp, "eventgen") {
			return "platform must not import the composition root or generated API code"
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

	// Rules shared by every layer except module: other modules only through their root.
	if other && impLayer != "" && layer != "module" {
		return "other modules may only be imported through their root package (" + impMod + ")"
	}
	if other && impLayer != "" && layer == "module" {
		return "module may import other modules' root packages only"
	}

	switch layer {
	case "": // root contract package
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
		if own && impLayer != "domain" {
			return "app/ports may import only its own domain"
		}
		if other {
			return "app/ports must not import other modules"
		}
		if own {
			return ""
		}
		return allowOnly(imp, "github.com/google/uuid", "kernel", "platform/db", "platform/apperr")
	case "store":
		if own && impLayer != "domain" && impLayer != "store" && impLayer != "ports" {
			return "store may import only its own domain, sqlcgen and app/ports"
		}
		if other {
			return "store must not import other modules"
		}
		if internalPkg(imp, "apigen") || internalPkg(imp, "eventgen") || internalPkg(imp, "app") {
			return "store must not import generated API code or the composition root"
		}
		return ""
	case "app":
		if own && impLayer != "domain" && impLayer != "ports" && impLayer != "app" {
			return "app may import only its own domain and app/ports (store is injected by module)"
		}
		if internalPkg(imp, "apigen") || imp == "net/http" {
			return "app must not depend on HTTP (apigen, net/http)"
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
		// Extra sub-packages (e.g. adapters) follow the app rules until documented otherwise.
		if other {
			return "other modules may only be imported through their root package"
		}
		return ""
	}
}

// allowOnly permits the standard library plus the listed paths (internal names are
// relative to internal/).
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
