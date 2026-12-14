// Command archcheck 檢查編譯器與 golangci-lint 無法表達的架構規則。
//
// 用途：防止程式碼放錯位置或違反專案慣例，例如模組 import 別的模組的 sqlcgen、domain 子套件 import 資料庫套件、
// 模組直接讀別的模組的資料表、非 http*.go 檔案使用 Gin、錯誤碼命名、宣告位置或重碼不合規、migration 命名不合規。
// `make lint` 與 CI 都會執行。在 repo 根目錄執行：
//
//	go run ./scripts/archcheck
//
// 有違規時以結束碼 1 結束並列出所有違規。每項檢查各自放在一個檔案，並附有測試。
package main

import (
	"fmt"
	"os"
	"sort"
)

// main 依序執行所有檢查，彙整違規並輸出。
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
	ginV, err := checkGinFiles(root)
	if err != nil {
		fail(err)
	}
	violations = append(violations, ginV...)
	memberV, err := checkPartyMemberInserts(root)
	if err != nil {
		fail(err)
	}
	violations = append(violations, memberV...)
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
	_, _ = fmt.Fprintf(os.Stderr, "archcheck: 發現 %d 項違規\n", len(violations))
	os.Exit(1)
}

// fail 輸出無法完成檢查的錯誤（例如讀不到檔案），以結束碼 2 結束。
func fail(err error) {
	_, _ = fmt.Fprintln(os.Stderr, "archcheck:", err)
	os.Exit(2)
}
