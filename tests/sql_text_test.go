package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// sqlKeyword marks a string literal that carries a statement. A statement built
// by concatenation or formatting is where an identifier could be injected, so
// each file that does it is listed with the reason its pieces are constants.
var sqlKeyword = regexp.MustCompile(`(?i)\b(SELECT|INSERT|UPDATE|DELETE|CREATE|ALTER|DROP|PRAGMA|VACUUM)\b`)

var reviewedSQLBuilders = map[string]string{
	"internal/store/analytics/analytics.go":    "schema DDL and column adds over the package's own table and column names",
	"internal/store/analytics/query.go":        "clause joins over constant column lists; values stay bound",
	"internal/store/analytics/usage.go":        "sum expressions and one rollup table chosen from two constants",
	"internal/store/analytics/rollup.go":       "upsert over constant sum columns",
	"internal/store/analytics/importer.go":     "rollup rebuild over constant table and column names",
	"internal/store/analytics/retention.go":    "PRAGMA with a computed page count",
	"internal/store/repository/schema.go":      "DDL generated from the table catalog",
	"internal/store/repository/timestamps.go":  "column and table names from the timestamp catalog",
	"internal/store/repository/sqlite_conn.go": "PRAGMA with one constant name",
	"internal/store/repository/migrate.go":     "plan statements over catalog names",
	"internal/store/repository/api_keys.go":    "column list and a column name chosen from two literals",
	"internal/store/repository/combos.go":      "a constant column list beside bound values",
	"internal/store/repository/connections.go": "a constant column list and literal WHERE fragments",
	"internal/store/repository/nodes.go":       "a constant column list beside bound values",
	"internal/store/repository/users.go":       "a constant column list and literal WHERE fragments",
	"internal/store/importer/importer.go":      "legacy column list chosen from the source catalog by existence",
}

func TestStatementTextIsBuiltOnlyWhereReviewed(t *testing.T) {
	for _, root := range []string{"../internal", "../pkg", "../cmd"} {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel := filepath.ToSlash(strings.TrimPrefix(path, "../"))
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			ast.Inspect(f, func(n ast.Node) bool {
				if found {
					return false
				}
				switch x := n.(type) {
				case *ast.BinaryExpr:
					if x.Op == token.ADD && (keywordLit(x.X) || keywordLit(x.Y)) {
						found = true
					}
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if ok && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 && keywordLit(x.Args[0]) {
						found = true
					}
				}
				return true
			})
			if found {
				if _, ok := reviewedSQLBuilders[rel]; !ok {
					t.Errorf("%s builds a statement from pieces; quote identifiers or add it to the reviewed list", rel)
				}
			}
			return nil
		})
	}
}

func keywordLit(n ast.Expr) bool {
	lit, ok := n.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && sqlKeyword.MatchString(lit.Value)
}
