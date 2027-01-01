package store

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	mysqlBulkLoadSet = regexp.MustCompile(`(?i)@hk_bulk_load\s*:?=`)
	// The PostgreSQL counterpart is a GUC (design §11.6); reading it with
	// current_setting is the guard, only set_config / SET writes it.
	pgBulkLoadSet  = regexp.MustCompile(`(?i)(set_config\s*\(\s*['"]handoffkeep\.bulk_load|\bset\s+(local\s+|session\s+)?"?handoffkeep\.bulk_load)`)
	goStringConcat = regexp.MustCompile(`["'\x60]\s*\+\s*["'\x60]`)
)

// Join literal fragments before looking for assignments as well as direct SQL.
func setsMySQLBulkLoad(data []byte) bool {
	return mysqlBulkLoadSet.Match(goStringConcat.ReplaceAll(data, nil))
}

func TestMySQLBulkLoadSetterSpellings(t *testing.T) {
	for _, code := range []string{
		`SET @hk_bulk_load=1`,
		`SET @x=0, @hk_bulk_load=1`,
		`SELECT @hk_bulk_load:=1`,
		`"SET @hk_" + "bulk_load=1"`,
	} {
		if !setsMySQLBulkLoad([]byte(code)) {
			t.Errorf("setter was not detected: %s", code)
		}
	}
	if setsMySQLBulkLoad([]byte(`IF COALESCE(@hk_bulk_load,0) <> 1 THEN`)) {
		t.Fatal("guard read was mistaken for a setter")
	}
}

// No production code may set the bypass. Tests are excluded because they
// deliberately exercise both sides of the guard.
func TestMySQLBulkLoadSetterIsNotInProduction(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "static":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".sql", ".sh", ".py":
		default:
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// The reset session is the one MySQL exception. Keep it out of
		// production binaries by rejecting even blank and aliased imports.
		if filepath.Ext(path) == ".go" {
			file, err := parser.ParseFile(token.NewFileSet(), path, data, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				name, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				if name == "github.com/mgh3326/handoffkeep/internal/testdb" {
					t.Errorf("%s imports internal/testdb outside tests", path)
				}
			}
		}
		if path != filepath.Join(root, "internal", "testdb", "mysql_pool.go") && setsMySQLBulkLoad(data) {
			t.Errorf("%s sets @hk_bulk_load outside the copy tool", path)
		}
		if pgBulkLoadSet.Match(goStringConcat.ReplaceAll(data, nil)) {
			t.Errorf("%s sets handoffkeep.bulk_load outside the copy tool", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostgresBulkLoadSetterSpellings(t *testing.T) {
	for _, code := range []string{
		`SELECT set_config('handoffkeep.bulk_load','on',true)`,
		`SET LOCAL handoffkeep.bulk_load = 'on'`,
		`set session handoffkeep.bulk_load to on`,
		`"SELECT set_config('handoffkeep." + "bulk_load','on',true)"`,
	} {
		if !pgBulkLoadSet.Match(goStringConcat.ReplaceAll([]byte(code), nil)) {
			t.Errorf("setter was not detected: %s", code)
		}
	}
	if pgBulkLoadSet.MatchString(`IF current_setting('handoffkeep.bulk_load', true) = 'on' THEN`) {
		t.Fatal("guard read was mistaken for a setter")
	}
}
