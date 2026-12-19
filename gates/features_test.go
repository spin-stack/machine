// SPDX-License-Identifier: Apache-2.0

package gates_test

import (
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	// The test reads both packages' API through go list, which go test's cache does not see: the
	// imports have a change to either one run it again.
	_ "github.com/spin-stack/machine/machine"
	_ "github.com/spin-stack/machine/qmp"
)

// Every feature of machine and qmp is on docs/features.md, so none is public without a caller
// having a place to find it, and the page names nothing that is gone. What has to be there, as the
// type checker has it:
//
//   - every exported function, type and package variable;
//   - every exported method, but for those in conventions;
//   - every exported field of a struct a caller hands to the packages (handed). The fields of one a
//     caller only reads, such as Usage, are their type's go doc;
//   - every exported constant, but for those of a type a caller only reads, such as Status, which
//     the type's name covers.
//
// The page names one in code font: Type, Type.Member or Type{Field, Field}, after qmp. for qmp's. A
// member names its type too. So a capitalized word in code font is an identifier, and one that
// neither package has fails, as does one in a Go snippet after machine. or qmp.
func TestEveryFeatureIsOnItsPage(t *testing.T) {
	page, err := os.ReadFile(filepath.Join(root, "docs", "features.md"))
	if err != nil {
		t.Fatal(err)
	}
	api, named := publicAPI(t), namedOn(string(page))
	features := 0
	for _, name := range slices.Sorted(maps.Keys(api)) {
		if !api[name] {
			continue
		}
		features++
		if !named[name] {
			t.Errorf("docs/features.md does not name `%s`", name)
		}
	}
	if features < 300 {
		t.Fatalf("machine and qmp have %d features: the check reads almost nothing", features)
	}
	for _, name := range slices.Sorted(maps.Keys(named)) {
		if _, ok := api[name]; !ok {
			t.Errorf("docs/features.md names `%s`, which neither machine nor qmp has", name)
		}
	}
}

// conventions are the methods nobody turns a feature on with: a standard interface's, omitzero's
// IsZero among them, and When, which every Phase and every Pressure has.
var conventions = strings.Fields("Error String IsZero MarshalJSON UnmarshalJSON MarshalText UnmarshalText When")

// publicAPI is every exported name of machine and qmp, qmp's after "qmp.", and whether it is a
// feature, which the page has to name.
func publicAPI(t *testing.T) map[string]bool {
	t.Helper()
	const module = "github.com/spin-stack/machine/"
	list := exec.CommandContext(t.Context(), "go", "list", "-export", "-deps", "-f", "{{.ImportPath}} {{.Export}}", module+"machine", module+"qmp")
	list.Stderr = os.Stderr
	out, err := list.Output()
	if err != nil {
		t.Fatal(err)
	}
	compiled := map[string]string{}
	for line := range strings.Lines(string(out)) {
		path, file, _ := strings.Cut(strings.TrimSpace(line), " ")
		compiled[path] = file
	}
	imports := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) { return os.Open(compiled[path]) })

	// name is each exported type's, with the package's prefix.
	name := map[*types.Named]string{}
	objects := map[string]types.Object{}
	for path, prefix := range map[string]string{module + "machine": "", module + "qmp": "qmp."} {
		pkg, err := imports.Import(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range pkg.Scope().Names() {
			o := pkg.Scope().Lookup(id)
			if !o.Exported() {
				continue
			}
			objects[prefix+id] = o
			if n, ok := types.Unalias(o.Type()).(*types.Named); ok {
				if _, isType := o.(*types.TypeName); isType {
					name[n] = prefix + id
				}
			}
		}
	}

	// handed are the types a caller gives the packages: each parameter's, each Command's arguments'
	// (its first type argument, which qmp.Do sends), and what those hold. A func a caller gives is
	// left out: what it is told, the packages make.
	handed := map[*types.Named]bool{}
	var hand func(types.Type)
	hand = func(t types.Type) {
		switch t := types.Unalias(t).(type) {
		case interface{ Elem() types.Type }:
			hand(t.Elem())
		case *types.Named:
			if handed[t] || name[t] == "" {
				return
			}
			handed[t] = true
			switch u := t.Underlying().(type) {
			case *types.Struct:
				for f := range u.Fields() {
					if f.Exported() {
						hand(f.Type())
					}
				}
			case *types.Interface:
				for n := range name {
					if types.Implements(n, u) {
						hand(n)
					}
				}
			}
		}
	}
	params := func(f *types.Func) {
		for p := range f.Signature().Params().Variables() {
			hand(p.Type())
		}
	}

	api := map[string]bool{}
	for id, o := range objects {
		switch o := o.(type) {
		case *types.Func:
			api[id] = true
			params(o)
		case *types.Var:
			api[id] = true
			if n, ok := o.Type().(*types.Named); ok && n.TypeArgs().Len() > 0 {
				hand(n.TypeArgs().At(0))
			}
		case *types.TypeName:
			api[id] = true
		}
	}
	for n, id := range name {
		for m := range n.Methods() {
			if m.Exported() {
				api[id+"."+m.Name()] = !slices.Contains(conventions, m.Name())
				params(m)
			}
		}
	}
	for n, id := range name {
		if s, ok := n.Underlying().(*types.Struct); ok {
			for f := range s.Fields() {
				if f.Exported() {
					api[id+"."+f.Name()] = handed[n]
				}
			}
		}
	}
	for id, o := range objects {
		if c, ok := o.(*types.Const); ok {
			n, _ := c.Type().(*types.Named)
			api[id] = name[n] == "" || handed[n]
		}
	}
	return api
}

var (
	snippet    = regexp.MustCompile("(?ms)^```go\n.*?^```$")
	selector   = regexp.MustCompile(`\b(?:machine\.|(qmp\.))([A-Z]\w*)`)
	codeSpan   = regexp.MustCompile("`([^`\n]+)`")
	identifier = regexp.MustCompile(`^(?:machine\.|(qmp\.))?([A-Z]\w*)(?:\.([A-Z]\w*)|\{([A-Z]\w*(?:, [A-Z]\w*)*)\})?$`)
)

// namedOn is every identifier page names in code font or in a Go snippet, as publicAPI has them.
func namedOn(page string) map[string]bool {
	named := map[string]bool{}
	for _, s := range snippet.FindAllString(page, -1) {
		for _, m := range selector.FindAllStringSubmatch(s, -1) {
			named[m[1]+m[2]] = true
		}
	}
	for _, s := range codeSpan.FindAllStringSubmatch(snippet.ReplaceAllString(page, ""), -1) {
		m := identifier.FindStringSubmatch(s[1])
		if m == nil {
			continue
		}
		id := m[1] + m[2]
		named[id] = true
		for _, member := range strings.FieldsFunc(m[3]+m[4], func(r rune) bool { return r == ',' || r == ' ' }) {
			named[id+"."+member] = true
		}
	}
	return named
}
