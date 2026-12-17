// Package errcodes 從原始碼找出錯誤碼的宣告，供 archcheck 檢查錯誤碼規則、契約匯出器產生錯誤碼列舉，
// 兩者掃描範圍一致。
package errcodes

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// CodesFile 是平台共用錯誤碼常數所在的檔案（斜線分隔、相對 repo 根目錄）。
const CodesFile = "internal/platform/apperr/codes.go"

// ctors 是 apperr 建立錯誤的函式名稱。
var ctors = map[string]bool{
	"Invalid": true, "Unauthenticated": true, "Forbidden": true, "NotFound": true,
	"Conflict": true, "TooLarge": true, "RateLimited": true, "Unavailable": true,
}

var codeConst = regexp.MustCompile(`Code[A-Za-z]+\s*=\s*"([A-Z][A-Z0-9_]*)"`)

// Constructors 從語法樹找出實際呼叫 apperr.<Kind>(...) 的次數，以及第一個參數是字串常值時的錯誤碼。
// 支援 import alias，註解與字串內容裡的範例不算，避免把說明文字當成宣告。
func Constructors(name string, src []byte) (calls int, codes []string, err error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return 0, nil, err
	}
	apperrNames := map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if strings.HasSuffix(p, "/internal/platform/apperr") {
			if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "_" && imp.Name.Name != "." {
				apperrNames[imp.Name.Name] = true
			} else {
				apperrNames["apperr"] = true
			}
		}
	}
	if len(apperrNames) == 0 {
		// 保留對未匯入路徑的簡短片段測試相容（例如無 import 的單元測試輸入）
		apperrNames["apperr"] = true
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !ctors[sel.Sel.Name] {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || !apperrNames[pkg.Name] {
			return true
		}
		calls++
		if len(call.Args) > 0 {
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if code, err := strconv.Unquote(lit.Value); err == nil {
					codes = append(codes, code)
				}
			}
		}
		return true
	})
	return calls, codes, nil
}

// ConstCodes 回傳 CodesFile 內以 Code<名稱> 常數宣告的錯誤碼。
func ConstCodes(src []byte) []string {
	var codes []string
	for _, m := range codeConst.FindAllStringSubmatch(string(src), -1) {
		codes = append(codes, m[1])
	}
	return codes
}

// File 是一個要掃描的非測試 Go 檔。
type File struct {
	Rel string // 斜線分隔、相對 repo 根目錄
	Src []byte
}

// Walk 依序把 root/internal 下全部非測試 .go 檔交給 fn。
func Walk(root string, fn func(File) error) error {
	return filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return fn(File{Rel: filepath.ToSlash(rel), Src: b})
	})
}

// All 回傳 root 下全部錯誤碼（apperr 建構函式的字串參數加上 CodesFile 的常數），排序且不重複。
func All(root string) ([]string, error) {
	seen := map[string]bool{}
	err := Walk(root, func(f File) error {
		_, codes, err := Constructors(f.Rel, f.Src)
		if err != nil {
			return err
		}
		if f.Rel == CodesFile {
			codes = append(codes, ConstCodes(f.Src)...)
		}
		for _, c := range codes {
			seen[c] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	slices.Sort(out)
	return out, nil
}
