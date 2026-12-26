package deploy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

// An adoption judges files with CheckFiles while the old app still runs. A rule of
// files.set that is not inside CheckFiles would be found after it stopped, so every place
// where filesSet or its input can refuse is listed here. A new one fails this test: put the
// rule into CheckFiles, or list it with why an adoption cannot meet it.
func TestEveryRuleOfFilesSetIsOneAnAdoptionRuns(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "files.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The calls that can refuse, in filesSet: CheckFiles is the shared rules; the others are
	// about a service that exists already (who, a static site, a database, the version).
	want := map[string][]string{
		"filesSet": {"CheckFiles", "Conflict", "Conflict", "InvalidInput", "bindGate", "databaseEngine", "databaseFiles", "errFilesUnreadable",
			"filesGate", "loadFileState", "loadFileState", "loadMounts", "openFileVersion", "openFileVersion", "refuseStatic", "resolveKeptFiles", "accessGate", "applied"},
		// Validate: the shape of the request, then ValidateFileSet, which CheckFiles runs.
		"Validate": {"Errorf", "Errorf", "Errorf", "New", "ValidateFileSet", "parseFileMode", "splitRef"},
	}
	ignore := []string{"WriteTx", "len", "insertFileVersion", "pruneFileVersions", "point", "filesFail", "Scan", "QueryRowContext", "ExecContext",
		"stamp", "int", "Equal", "Is", "Now", "configFiles", "make", "Errorf", "shownPath", "New", "Err",
		"savedText"} // the words of the answer (a preview has its own); it refuses nothing
	seen := 0
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "filesSet" && !(fn.Name.Name == "Validate" && fn.Recv != nil && receiver(fn) == "FilesSetIn") {
			continue
		}
		seen++
		var got []string
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch x := call.Fun.(type) {
			case *ast.Ident:
				name = x.Name
			case *ast.SelectorExpr:
				name = x.Sel.Name
			}
			if name != "" && (!slices.Contains(ignore, name) || fn.Name.Name == "Validate" && (name == "Errorf" || name == "New")) {
				got = append(got, name)
			}
			return true
		})
		slices.Sort(got)
		w := slices.Clone(want[fn.Name.Name])
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("%s calls %q, listed %q: read this test's comment", fn.Name.Name, got, w)
		}
	}
	if seen != 2 {
		t.Fatalf("%d of the two functions found", seen)
	}
}

func receiver(fn *ast.FuncDecl) string {
	id, _ := fn.Recv.List[0].Type.(*ast.Ident)
	if id == nil {
		return ""
	}
	return id.Name
}
