package tui

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/tuikit/layout"
)

// TestClosePanelAtCancelsTopQueriesReads: closing a Top Queries panel cancels
// its ranking read and its EXPLAIN, which would otherwise run on, on Object
// Explorer's connections, for a panel no longer hosted.
func TestClosePanelAtCancelsTopQueriesReads(t *testing.T) {
	a := newTestApp()
	p := NewTopQueriesPanel(a, nil, "appdb", false)
	i := a.panels.AddPanel(p)
	readCtx, _ := p.read.Begin(context.Background())
	planCtx, _ := p.plan.Begin(context.Background())

	a.closePanelAt(i)

	if read, plan := readCtx.Err() != nil, planCtx.Err() != nil; !read || !plan {
		t.Errorf("closePanelAt cancelled read=%v plan=%v, want both", read, plan)
	}
	if a.panelHosted(p) {
		t.Error("the Top Queries panel is still hosted after closePanelAt")
	}
}

// disposingPanel is a panel type closePanelAt has never heard of: it is
// disposed only if closePanelAt goes through layout.Disposable.
type disposingPanel struct {
	fakeQueryPanel
	closed bool
}

func (p *disposingPanel) Close() { p.closed = true }

func TestClosePanelAtDisposesAnyDisposablePanel(t *testing.T) {
	a := newTestApp()
	p := &disposingPanel{}
	a.closePanelAt(a.panels.AddPanel(p))
	if !p.closed {
		t.Error("closePanelAt did not call Close on a layout.Disposable panel")
	}
}

// panelsWithClose is every panel type in the package that releases something
// on close. The scan below must find exactly these, so it cannot pass by
// finding nothing, and a new entry is a deliberate edit.
var panelsWithClose = []string{
	"ActivityMonitor",
	"LogViewer",
	"QueryPanel",
	"ReplicationDashboard",
	"TopQueriesPanel",
	"TopologyDashboard",
}

// TestEveryPanelCloseIsDisposable holds closePanelAt's single interface check
// to its promise that no panel type can be missed. It scans the package for
// panel types — a type with both Draw and Title methods — and requires:
//
//   - a Close method, where one exists, to be exactly func(), so the type
//     satisfies layout.Disposable. A Close() error would compile, and would
//     silently never be called;
//   - a panel type holding a context.CancelFunc or a latest field — an
//     in-flight read — to declare Close at all. DetailBrowser holds its reads
//     in detailRuns, unseen here: its tab cannot be closed (Closable).
func TestEveryPanelCloseIsDisposable(t *testing.T) {
	methods := map[string]map[string]*ast.FuncType{} // receiver type -> method -> signature
	readFields := map[string]bool{}                  // types with a field that cancels a read

	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				recv := receiverTypeName(d)
				if recv == "" {
					continue
				}
				if methods[recv] == nil {
					methods[recv] = map[string]*ast.FuncType{}
				}
				methods[recv][d.Name.Name] = d.Type
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					for _, field := range st.Fields.List {
						if isIdent(field.Type, "latest") || calleeName(field.Type) == "context.CancelFunc" {
							readFields[ts.Name.Name] = true
						}
					}
				}
			}
		}
	}

	var withClose []string
	for typ, ms := range methods {
		if ms["Draw"] == nil || ms["Title"] == nil {
			continue
		}
		c := ms["Close"]
		if c == nil {
			if readFields[typ] {
				t.Errorf("panel %s holds an in-flight read but has no Close(); closePanelAt cannot cancel it", typ)
			}
			continue
		}
		withClose = append(withClose, typ)
		if c.Params.NumFields() != 0 || c.Results.NumFields() != 0 {
			t.Errorf("panel %s's Close is not func(), so it does not satisfy layout.Disposable and closePanelAt never calls it", typ)
		}
	}
	slices.Sort(withClose)
	if !slices.Equal(withClose, panelsWithClose) {
		t.Errorf("panel types with Close = %v, want %v", withClose, panelsWithClose)
	}
}

// Compile-time: each of panelsWithClose is disposed by closePanelAt.
var (
	_ layout.Disposable = (*ActivityMonitor)(nil)
	_ layout.Disposable = (*LogViewer)(nil)
	_ layout.Disposable = (*QueryPanel)(nil)
	_ layout.Disposable = (*ReplicationDashboard)(nil)
	_ layout.Disposable = (*TopQueriesPanel)(nil)
)
