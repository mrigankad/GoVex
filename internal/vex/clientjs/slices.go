package clientjs

import (
	"go/ast"
	"go/token"
	"go/types"
)

// In Go, two slices can share the same memory, so writing through one can change the
// other. JavaScript arrays that append builds here never share. The two only agree when
// nothing else can see the memory being written, and this file checks exactly that:
//
//   - x = append(x, ...) and x[i] = v count as writing to x's type. Once a component does
//     that, no other variable may hold a slice of the same type that it did not create.
//   - append to one variable and storing the result in another is refused.
//   - Replacing a slice while a loop goes over it is refused, unless the loop ends there.
func (t *translator) analyse(fn *ast.FuncDecl) {
	t.written = map[string]bool{}
	t.assigns = map[types.Object]*ast.FuncLit{}
	t.exits = map[*ast.AssignStmt]bool{}
	t.owner = map[types.Object]*ast.FuncLit{}
	t.shared = map[types.Object]bool{}
	t.writers = map[*ast.FuncLit][]types.Object{}

	var walk func(n ast.Node, in *ast.FuncLit)
	walk = func(n ast.Node, in *ast.FuncLit) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				if x == in {
					return true
				}
				walk(x, x)
				return false
			case *ast.BlockStmt:
				t.markExits(x.List)
			case *ast.CaseClause:
				t.markExits(x.Body)
			case *ast.Ident:
				if d := t.info.Defs[x]; d != nil {
					t.owner[d] = in
				} else if u := t.info.Uses[x]; u != nil {
					if o, ok := t.owner[u]; ok && o != in {
						t.shared[u] = true
					}
				}
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					t.noteWrite(l, in)
					if i < len(x.Rhs) {
						if lit, ok := x.Rhs[i].(*ast.FuncLit); ok {
							if id, ok := l.(*ast.Ident); ok {
								t.assigns[t.object(id)] = lit
							}
						}
						if t.selfAppend(l, x.Rhs[i]) {
							t.written[typeKey(t.typeOf(l))] = true
						}
					}
				}
			case *ast.IncDecStmt:
				t.noteWrite(x.X, in)
			case *ast.UnaryExpr:
				if _, ok := x.X.(*ast.CompositeLit); !ok && x.Op == token.AND {
					t.noteWrite(x.X, in)
				}
			}
			return true
		})
	}
	walk(fn.Body, nil)
}

func (t *translator) noteWrite(lhs ast.Expr, in *ast.FuncLit) {
	ast.Inspect(lhs, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && t.info.Defs[id] == nil && t.info.Uses[id] != nil && isStyle(t.info.Uses[id].Type()) {
			t.styleWrites = true
		}
		return true
	})
	if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
		if in != nil {
			t.writers[in] = append(t.writers[in], t.object(id))
		}
		return
	}
	ast.Inspect(lhs, func(n ast.Node) bool {
		if ix, ok := n.(*ast.IndexExpr); ok && isSlice(t.typeOf(ix.X)) {
			t.written[typeKey(t.typeOf(ix.X))] = true
		}
		return true
	})
}

// markExits finds assignments that are followed by break or return.
func (t *translator) markExits(list []ast.Stmt) {
	for i, s := range list {
		as, ok := s.(*ast.AssignStmt)
		if !ok || i+1 >= len(list) {
			continue
		}
		switch next := list[i+1].(type) {
		case *ast.ReturnStmt:
			t.exits[as] = true
		case *ast.BranchStmt:
			t.exits[as] = next.Tok == token.BREAK
		}
	}
}

// rootIdent returns x for x, x[1:] and x[:i].
func rootIdent(e ast.Expr) *ast.Ident {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x
	case *ast.SliceExpr:
		return rootIdent(x.X)
	}
	return nil
}

// selfAppend reports whether the statement is x = append(x, ...), x = append(x[:i], ...)
// x = slices.Delete(x, ...) or x = x[i:], where the old slice is gone afterwards.
func (t *translator) selfAppend(lhs, rhs ast.Expr) bool {
	id, ok := lhs.(*ast.Ident)
	if !ok || !isSlice(t.typeOf(lhs)) {
		return false
	}
	base := ast.Unparen(rhs)
	if c, ok := base.(*ast.CallExpr); ok {
		if path, name := t.packageFunc(c.Fun); !t.isBuiltin(c.Fun, "append") && (path != "slices" || name != "Delete") {
			return false
		}
		base = c.Args[0]
	} else if _, ok := base.(*ast.SliceExpr); !ok {
		return false
	}
	root := rootIdent(base)
	return root != nil && t.object(root) != nil && t.object(root) == t.object(id)
}

// checkLoopAssign refuses to replace a slice that an enclosing loop is going over: Go
// would keep reading the old memory, which append may have changed.
func (t *translator) checkLoopAssign(x *ast.AssignStmt, lhs ast.Expr) {
	id, ok := lhs.(*ast.Ident)
	if !ok || !isSlice(t.typeOf(lhs)) {
		return
	}
	for i, r := range t.ranged {
		if r == nil || r != t.object(id) {
			continue
		}
		// break leaves the innermost loop only, so it has to be the one over this slice.
		if !t.exits[x] || i != len(t.ranged)-1 || len(t.labels) == 0 || t.labels[len(t.labels)-1] != "" {
			t.refuse("changes %s while looping over it", id.Name)
		}
	}
}

// checkLoopCall does the same for a local function called inside the loop.
func (t *translator) checkLoopCall(id *ast.Ident) {
	if len(t.ranged) == 0 {
		return
	}
	seen := map[*ast.FuncLit]bool{}
	var visit func(obj types.Object)
	visit = func(obj types.Object) {
		lit := t.assigns[obj]
		if lit == nil || seen[lit] {
			return
		}
		seen[lit] = true
		for _, w := range t.writers[lit] {
			for _, r := range t.ranged {
				if r != nil && r == w {
					t.refuse("calls %s, which changes %s, while looping over it", id.Name, r.Name())
				}
			}
		}
		ast.Inspect(lit.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if f, ok := c.Fun.(*ast.Ident); ok {
					visit(t.object(f))
				}
			}
			return true
		})
	}
	visit(t.object(id))
}

// onlyReads reports whether the local function fn only looks at the list it gets as
// argument i, and changes no list of that type itself. The list then keeps one owner.
func (t *translator) onlyReads(fn *ast.Ident, i int) bool {
	lit := t.assigns[t.object(fn)]
	if lit == nil {
		return false
	}
	var param types.Object
	for _, f := range lit.Type.Params.List {
		for _, n := range f.Names {
			if i == 0 {
				param = t.info.Defs[n]
			}
			i--
		}
	}
	if param == nil || !isSlice(param.Type()) || t.shared[param] {
		return false
	}
	reads, uses := 0, 0
	calls := false
	count := func(e ast.Expr) {
		if id, ok := e.(*ast.Ident); ok && t.info.Uses[id] == param {
			reads++
		}
	}
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if t.info.Uses[x] == param {
				uses++
			}
		case *ast.IndexExpr:
			count(x.X)
		case *ast.RangeStmt:
			count(x.X)
		case *ast.CallExpr:
			if t.isBuiltin(x.Fun, "len") {
				count(x.Args[0])
			} else if id, ok := x.Fun.(*ast.Ident); ok && t.assigns[t.object(id)] != nil {
				calls = true
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if typ := t.typeOf(l); typeKey(typ) == typeKey(param.Type()) || hasIndex(l) {
					calls = true
				}
			}
		case *ast.IncDecStmt:
			calls = calls || hasIndex(x.X)
		}
		return true
	})
	return reads == uses && !calls
}

func hasIndex(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if _, ok := n.(*ast.IndexExpr); ok {
			found = true
		}
		return true
	})
	return found
}
