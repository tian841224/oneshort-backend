// 用途：檢查 SQL、錯誤碼與 migration 相關的規則：模組查詢只能讀自己 schema（別的模組要透過 *_v view）、
// 錯誤碼格式、宣告位置與模組內不重碼、Gin 檔名、隊伍成員寫入入口、migration 的命名與約束命名。

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// schemas 是各模組擁有的 PostgreSQL schema（加上 platform）。
var schemas = []string{"identity", "catalog", "party", "guild", "guide", "messaging", "moderation", "stats", "platform"}

// schemaRef 找出 SQL 中的「schema.資料表」參照（不區分大小寫、允許選用雙引號識別字）。
var (
	schemaRef       = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_"])"?(` + strings.Join(schemas, "|") + `)"?\."?([a-z_][a-z0-9_]*)"?`)
	sqlBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

// checkSQLSchemas 檢查 db/queries/<模組>/*.sql 只能透過 *_v view 讀其他模組的 schema。
func checkSQLSchemas(root string) ([]string, error) {
	dirs, err := os.ReadDir(filepath.Join(root, "db", "queries"))
	if err != nil {
		return nil, err
	}
	var v []string
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, err := filepath.Glob(filepath.Join(root, "db", "queries", d.Name(), "*.sql"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			v = append(v, sqlSchemaViolations(d.Name(), filepath.Base(f), stripSQLComments(string(b)))...)
		}
	}
	return v, nil
}

// sqlSchemaViolations 回傳一個 SQL 檔中直接讀其他模組資料表的違規。
func sqlSchemaViolations(module, file, sql string) []string {
	var v []string
	for _, m := range schemaRef.FindAllStringSubmatch(sql, -1) {
		schema := strings.ToLower(m[1])
		name := strings.ToLower(m[2])
		if schema != module && !strings.HasSuffix(name, "_v") {
			v = append(v, fmt.Sprintf("db/queries/%s/%s 參照了 %s.%s：讀取其他模組資料只能透過公開的 *_v view", module, file, schema, name))
		}
	}
	return v
}

// stripSQLComments 去掉 SQL 的 /* ... */ 區塊註解與 -- 單行註解，避免註解中的文字被誤判。
func stripSQLComments(s string) string {
	s = sqlBlockComment.ReplaceAllString(s, " ")
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// errorCtors 是 apperr 建立錯誤的函式名稱。
var errorCtors = map[string]bool{
	"Invalid": true, "Unauthenticated": true, "Forbidden": true, "NotFound": true,
	"Conflict": true, "TooLarge": true, "RateLimited": true, "Unavailable": true,
}

// 找出 Go 程式中錯誤碼的正規表示式。
var (
	codeConst = regexp.MustCompile(`Code[A-Za-z]+\s*=\s*"([A-Z][A-Z0-9_]*)"`)
	codeShape = regexp.MustCompile(`^(IDENTITY|CATALOG|PARTY|GUILD|GUIDE|MESSAGING|MODERATION|STATS|ACCESS|REQUEST|IDEMPOTENCY|SYSTEM)_[A-Z0-9_]+$`)
)

// checkErrorCodes 檢查：錯誤碼格式是 <範圍>_<原因>；業務模組的錯誤只能宣告在主套件或 domain 子套件的
// errors.go；同一模組內同一個錯誤碼只能宣告一次。
func checkErrorCodes(root string) ([]string, error) {
	inGo := map[string]string{}
	decls := map[string]map[string][]string{} // 模組 → 錯誤碼 → 宣告所在檔案（每次宣告一筆）
	var v []string
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		calls, codes, err := errorConstructors(rel, b)
		if err != nil {
			return err
		}
		if calls > 0 {
			if msg := errorDeclViolation(rel); msg != "" {
				v = append(v, rel+": "+msg)
			}
		}
		module := errorModule(rel)
		for _, code := range codes {
			inGo[code] = rel
			if module != "" {
				if decls[module] == nil {
					decls[module] = map[string][]string{}
				}
				decls[module][code] = append(decls[module][code], rel)
			}
		}
		if rel == "internal/platform/apperr/codes.go" {
			for _, m := range codeConst.FindAllStringSubmatch(string(b), -1) {
				inGo[m[1]] = rel
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	v = append(v, duplicateCodeViolations(decls)...)
	return append(v, errorCodeViolations(inGo)...), nil
}

// errorConstructors 從語法樹找出實際呼叫 apperr.<Kind>(...) 的次數，以及第一個參數是字串常值時的錯誤碼。
// 支援 import alias，註解與字串內容裡的範例不算，避免把說明文字當成宣告。
func errorConstructors(name string, src []byte) (calls int, codes []string, err error) {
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
		if !ok || !errorCtors[sel.Sel.Name] {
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

// errorModule 回傳 rel（斜線分隔、相對 repo 根目錄）所屬的業務模組；不是業務模組時回傳空字串。
func errorModule(rel string) string {
	parts := strings.Split(rel, "/")
	if len(parts) < 3 || parts[0] != "internal" || infra[parts[1]] {
		return ""
	}
	return parts[1]
}

// errorDeclViolation 回傳在 rel 宣告錯誤違反的規則；允許時回傳空字串。
// platform 可以在任何檔案宣告；業務模組只能在 internal/<模組>/errors.go 或 internal/<模組>/domain/errors.go。
func errorDeclViolation(rel string) string {
	if strings.HasPrefix(rel, "internal/platform/") {
		return ""
	}
	parts := strings.Split(rel, "/")
	if errorModule(rel) != "" && parts[len(parts)-1] == "errors.go" &&
		(len(parts) == 3 || (len(parts) == 4 && parts[2] == "domain")) {
		return ""
	}
	return "業務模組的錯誤只能宣告在主套件的 errors.go 或 domain/errors.go"
}

// duplicateCodeViolations 回報同一模組內宣告超過一次的錯誤碼（含主套件與 domain 各宣告一次）。
func duplicateCodeViolations(decls map[string]map[string][]string) []string {
	var v []string
	for module, codes := range decls {
		for code, files := range codes {
			if len(files) > 1 {
				v = append(v, fmt.Sprintf("錯誤碼 %s 在模組 %s 中重複宣告了 %d 次（%s），請沿用既有宣告",
					code, module, len(files), strings.Join(files, ", ")))
			}
		}
	}
	return v
}

// httpFile 是業務模組主套件中可以 import Gin 的檔名：http.go 或 http_<資源>.go。
var httpFile = regexp.MustCompile(`^http(_[a-z0-9_]+)?\.go$`)

// checkGinFiles 檢查業務模組主套件內只有 http*.go 可以 import Gin（測試檔除外）。
// 子套件由 checkImports 以套件為單位擋下。
func checkGinFiles(root string) ([]string, error) {
	dirs, err := os.ReadDir(filepath.Join(root, "internal"))
	if err != nil {
		return nil, err
	}
	var v []string
	fset := token.NewFileSet()
	for _, d := range dirs {
		if !d.IsDir() || infra[d.Name()] {
			continue
		}
		files, err := filepath.Glob(filepath.Join(root, "internal", d.Name(), "*.go"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
			if err != nil {
				return nil, err
			}
			for _, imp := range parsed.Imports {
				// import 路徑可以用雙引號或反引號，解碼後再比對
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return nil, fmt.Errorf("%s: 解析 import %s 失敗: %w", f, imp.Path.Value, err)
				}
				if isGin(path) && !httpFile.MatchString(filepath.Base(f)) {
					v = append(v, fmt.Sprintf("internal/%s/%s 匯入了 %s：只有 http.go 或 http_<資源>.go 可以使用 Gin", d.Name(), filepath.Base(f), path))
				}
			}
		}
	}
	return v, nil
}

// checkPartyMemberInserts 限制隊伍主套件只在 insertMember 內引用 InsertMember，
// 避免新增席位時略過成員鎖，讀到過早的隊聊起點。
func checkPartyMemberInserts(root string) ([]string, error) {
	dir := filepath.Join(root, "internal", "party")
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var violations []string
	fset := token.NewFileSet()
	for _, entry := range files {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if fn, ok := n.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "insertMember" {
				return false
			}
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "InsertMember" {
				violations = append(violations, fmt.Sprintf("internal/party/%s:%d: 新增隊伍成員須透過 insertMember 取得成員鎖", name, fset.Position(sel.Sel.Pos()).Line))
			}
			return true
		})
	}
	return violations, nil
}

// errorCodeViolations 檢查 Go 中的錯誤碼格式是否為 <SCOPE>_<REASON>，
// 以及業務模組宣告的錯誤碼前綴是否與所屬模組一致。
func errorCodeViolations(inGo map[string]string) []string {
	var v []string
	for code, file := range inGo {
		if !codeShape.MatchString(code) {
			v = append(v, fmt.Sprintf("%s: 錯誤碼 %s 必須符合 <SCOPE>_<REASON> 格式", file, code))
			continue
		}
		if mod := errorModule(file); mod != "" {
			wantPrefix := strings.ToUpper(mod) + "_"
			if !strings.HasPrefix(code, wantPrefix) {
				v = append(v, fmt.Sprintf("%s: 業務模組 %s 宣告的錯誤碼 %s 必須以 %s 開頭", file, mod, code, wantPrefix))
			}
		}
	}
	return v
}

// 檢查 migration 用的正規表示式。
var (
	migrationName  = regexp.MustCompile(`^[0-9]{14}_[a-z0-9_]+\.sql$`)
	namedObject    = regexp.MustCompile(`(?i)\bCONSTRAINT\s+([a-z0-9_]+)`)
	namedIndex     = regexp.MustCompile(`(?i)\bCREATE\s+(UNIQUE\s+)?INDEX\s+(CONCURRENTLY\s+)?(IF\s+NOT\s+EXISTS\s+)?([a-z0-9_]+)`)
	constraintTail = regexp.MustCompile(`_(pk|fk|uq|ck|ex)$`)
	indexTail      = regexp.MustCompile(`_(idx|uq)$`)
	inlineKeyword  = regexp.MustCompile(`(?i)\b(PRIMARY\s+KEY|REFERENCES|UNIQUE|CHECK\s*\(|EXCLUDE)\b`)
)

// checkMigrations 檢查 migration 檔名、goose Up／Down 區段，以及約束與索引的命名後綴。
func checkMigrations(root string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(root, "db", "migrations", "*.sql"))
	if err != nil {
		return nil, err
	}
	var v []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		v = append(v, migrationViolations(filepath.Base(f), string(b))...)
	}
	return v, nil
}

// migrationViolations 回傳一個 migration 檔的所有違規。
func migrationViolations(name, src string) []string {
	var v []string
	at := "db/migrations/" + name
	if !migrationName.MatchString(name) {
		v = append(v, at+": 檔名必須符合 <YYYYMMDDHHMMSS>_<snake_case>.sql 格式")
	}
	if !strings.Contains(src, "-- +goose Up") || !strings.Contains(src, "-- +goose Down") {
		v = append(v, at+": 必須同時包含 -- +goose Up 與 -- +goose Down")
	}
	code := stripSQLComments(src)
	for _, m := range namedObject.FindAllStringSubmatch(code, -1) {
		if !constraintTail.MatchString(m[1]) {
			v = append(v, fmt.Sprintf("%s: 約束 %s 結尾必須為 _pk/_fk/_uq/_ck/_ex", at, m[1]))
		}
	}
	for _, m := range namedIndex.FindAllStringSubmatch(code, -1) {
		if !indexTail.MatchString(m[4]) {
			v = append(v, fmt.Sprintf("%s: 索引 %s 結尾必須為 _idx（或 _uq）", at, m[4]))
		}
	}
	for i, line := range strings.Split(code, "\n") {
		if inlineKeyword.MatchString(line) && !strings.Contains(strings.ToUpper(line), "CONSTRAINT") &&
			!strings.Contains(strings.ToUpper(line), "INDEX") && !strings.Contains(strings.ToUpper(line), "ON CONFLICT") {
			v = append(v, fmt.Sprintf("%s:%d: 每個約束都必須具名（CONSTRAINT <資料表>_<欄位>_<後綴> ...）", at, i+1))
		}
	}
	return v
}
