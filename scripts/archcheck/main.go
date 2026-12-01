// Command archcheck enforces the architecture rules that the compiler and golangci-lint
// cannot express (docs/framework/08 §5). Run from the repository root:
//
//	go run ./scripts/archcheck
//
// It exits 1 and lists every violation. Each check lives in its own file with tests.
package main

import (
	"fmt"
	"os"
	"sort"
)

func main() {
	root, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	pkgs, err := listPackages(root)
	if err != nil {
		fail(err)
	}

	var violations []string
	violations = append(violations, checkImports(pkgs)...)
	sqlV, err := checkSQLSchemas(root)
	if err != nil {
		fail(err)
	}
	violations = append(violations, sqlV...)
	codeV, err := checkErrorCodes(root)
	if err != nil {
		fail(err)
	}
	violations = append(violations, codeV...)
	enumV, err := checkEnumParity(root)
	if err != nil {
		fail(err)
	}
	violations = append(violations, enumV...)
	migV, err := checkMigrations(root)
	if err != nil {
		fail(err)
	}
	violations = append(violations, migV...)

	if len(violations) == 0 {
		_, _ = fmt.Fprintln(os.Stdout, "archcheck: ok")
		return
	}
	sort.Strings(violations)
	for _, v := range violations {
		_, _ = fmt.Fprintln(os.Stderr, "archcheck:", v)
	}
	_, _ = fmt.Fprintf(os.Stderr, "archcheck: %d violation(s); rules: docs/framework/03 §1, 04 §1-3, 05 §5, 08 §5\n", len(violations))
	os.Exit(1)
}

func fail(err error) {
	_, _ = fmt.Fprintln(os.Stderr, "archcheck:", err)
	os.Exit(2)
}
