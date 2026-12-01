package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// schemas are the PostgreSQL schemas owned by modules (plus platform).
var schemas = []string{"identity", "catalog", "party", "guild", "guide", "messaging", "moderation", "stats", "platform"}

var schemaRef = regexp.MustCompile(`\b(` + strings.Join(schemas, "|") + `)\.([a-z_][a-z0-9_]*)`)

// checkSQLSchemas: db/queries/<module>/*.sql may reference other schemas only via *_v views.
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

func sqlSchemaViolations(module, file, sql string) []string {
	var v []string
	for _, m := range schemaRef.FindAllStringSubmatch(sql, -1) {
		if m[1] != module && !strings.HasSuffix(m[2], "_v") {
			v = append(v, fmt.Sprintf("db/queries/%s/%s references %s.%s: other modules' data only via published *_v views", module, file, m[1], m[2]))
		}
	}
	return v
}

func stripSQLComments(s string) string {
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

var (
	ctorCall  = regexp.MustCompile(`apperr\.(Invalid|Unauthenticated|Forbidden|NotFound|Conflict|TooLarge|RateLimited|Unavailable)\(\s*"([A-Z][A-Z0-9_]*)"`)
	ctorAny   = regexp.MustCompile(`apperr\.(Invalid|Unauthenticated|Forbidden|NotFound|Conflict|TooLarge|RateLimited|Unavailable)\(`)
	codeConst = regexp.MustCompile(`Code[A-Za-z]+\s*=\s*"([A-Z][A-Z0-9_]*)"`)
	codeShape = regexp.MustCompile(`^(IDENTITY|CATALOG|PARTY|GUILD|GUIDE|MESSAGING|MODERATION|STATS|OCR|ACCESS|REQUEST|IDEMPOTENCY|SYSTEM)_[A-Z0-9_]+$`)
)

// checkErrorCodes: every code used in Go is in the ErrorCode enum and vice versa; codes
// follow <SCOPE>_<REASON>; module errors are declared only in domain/errors.go.
func checkErrorCodes(root string) ([]string, error) {
	inGo := map[string]string{}
	var v []string
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		sep := string(filepath.Separator)
		isPlatform := strings.HasPrefix(rel, filepath.Join("internal", "platform")+sep)
		isDomainErrors := filepath.Base(path) == "errors.go" && strings.Contains(rel, sep+"domain"+sep)
		if !isPlatform && !isDomainErrors && ctorAny.MatchString(src) {
			v = append(v, rel+": declare errors only in the module's domain/errors.go")
		}
		for _, m := range ctorCall.FindAllStringSubmatch(src, -1) {
			inGo[m[2]] = rel
		}
		if rel == filepath.Join("internal", "platform", "apperr", "codes.go") {
			for _, m := range codeConst.FindAllStringSubmatch(src, -1) {
				inGo[m[1]] = rel
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		return nil, err
	}
	enum := map[string]bool{}
	if s := doc.Components.Schemas["ErrorCode"]; s != nil && s.Value != nil {
		for _, e := range s.Value.Enum {
			if c, ok := e.(string); ok {
				enum[c] = true
			}
		}
	}
	return append(v, errorCodeViolations(inGo, enum)...), nil
}

func errorCodeViolations(inGo map[string]string, enum map[string]bool) []string {
	var v []string
	for code, file := range inGo {
		if !codeShape.MatchString(code) {
			v = append(v, fmt.Sprintf("%s: error code %s must be <SCOPE>_<REASON>", file, code))
		}
		if !enum[code] {
			v = append(v, fmt.Sprintf("%s: error code %s is missing from api/openapi.yaml ErrorCode", file, code))
		}
	}
	for code := range enum {
		if _, ok := inGo[code]; !ok {
			v = append(v, fmt.Sprintf("api/openapi.yaml: ErrorCode %s is not used by any Go code (remove it or declare it)", code))
		}
	}
	return v
}

// checkEnumParity: schemas with the same name in openapi.yaml and events.yaml must have
// identical enum values (the two files cannot $ref each other).
func checkEnumParity(root string) ([]string, error) {
	api, err := openapi3.NewLoader().LoadFromFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		return nil, err
	}
	ev, err := openapi3.NewLoader().LoadFromFile(filepath.Join(root, "api", "events.yaml"))
	if err != nil {
		return nil, err
	}
	var v []string
	for name, s := range ev.Components.Schemas {
		a := api.Components.Schemas[name]
		if a == nil || a.Value == nil || s.Value == nil || (len(a.Value.Enum) == 0 && len(s.Value.Enum) == 0) {
			continue
		}
		if fmt.Sprint(sortedEnum(a.Value.Enum)) != fmt.Sprint(sortedEnum(s.Value.Enum)) {
			v = append(v, fmt.Sprintf("enum %s differs between api/openapi.yaml and api/events.yaml", name))
		}
	}
	return v, nil
}

func sortedEnum(e []any) []string {
	out := make([]string, len(e))
	for i, x := range e {
		out[i] = fmt.Sprint(x)
	}
	sort.Strings(out)
	return out
}

var (
	migrationName  = regexp.MustCompile(`^[0-9]{14}_[a-z0-9_]+\.sql$`)
	namedObject    = regexp.MustCompile(`(?i)\bCONSTRAINT\s+([a-z0-9_]+)`)
	namedIndex     = regexp.MustCompile(`(?i)\bCREATE\s+(UNIQUE\s+)?INDEX\s+(CONCURRENTLY\s+)?(IF\s+NOT\s+EXISTS\s+)?([a-z0-9_]+)`)
	constraintTail = regexp.MustCompile(`_(pk|fk|uq|ck|ex)$`)
	indexTail      = regexp.MustCompile(`_(idx|uq)$`)
	inlineKeyword  = regexp.MustCompile(`(?i)\b(PRIMARY\s+KEY|REFERENCES|UNIQUE|CHECK\s*\(|EXCLUDE)\b`)
)

// checkMigrations: file naming, goose sections, named constraints with standard suffixes.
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

func migrationViolations(name, src string) []string {
	var v []string
	at := "db/migrations/" + name
	if !migrationName.MatchString(name) {
		v = append(v, at+": name must be <YYYYMMDDHHMMSS>_<snake_case>.sql")
	}
	if !strings.Contains(src, "-- +goose Up") || !strings.Contains(src, "-- +goose Down") {
		v = append(v, at+": needs both -- +goose Up and -- +goose Down")
	}
	code := stripSQLComments(src)
	for _, m := range namedObject.FindAllStringSubmatch(code, -1) {
		if !constraintTail.MatchString(m[1]) {
			v = append(v, fmt.Sprintf("%s: constraint %s must end with _pk/_fk/_uq/_ck/_ex", at, m[1]))
		}
	}
	for _, m := range namedIndex.FindAllStringSubmatch(code, -1) {
		if !indexTail.MatchString(m[4]) {
			v = append(v, fmt.Sprintf("%s: index %s must end with _idx (or _uq)", at, m[4]))
		}
	}
	for i, line := range strings.Split(code, "\n") {
		if inlineKeyword.MatchString(line) && !strings.Contains(strings.ToUpper(line), "CONSTRAINT") &&
			!strings.Contains(strings.ToUpper(line), "INDEX") && !strings.Contains(strings.ToUpper(line), "ON CONFLICT") {
			v = append(v, fmt.Sprintf("%s:%d: name every constraint (CONSTRAINT <table>_<cols>_<suffix> ...)", at, i+1))
		}
	}
	return v
}
