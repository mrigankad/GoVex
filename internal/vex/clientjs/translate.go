package clientjs

// The translator turns the Go that Vex generates for a component into JavaScript that
// returns the same HTML, so the component can run in the browser.
//
// It works on whole components and fails closed: anything whose JavaScript could
// behave differently from the Go is refused with a reason, and the component stays on
// the server. Checks that depend on values, such as a number JavaScript cannot hold
// exactly, happen in runtime.js, which throws instead of returning a wrong answer.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/printer"
	"go/token"
	"go/types"
	"slices"
	"strings"

	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

// Component is the outcome for one component constructor.
type Component struct {
	Name string // Constructor name, such as NewCounter
	JS   string // JavaScript function of the same name, empty when Reasons is not

	// Styles are Go expressions, such as theme.Card, that the JavaScript reads from
	// its styles argument by index. Their value does not depend on component state.
	Styles []string

	// Reasons say why the component has to stay on the server, in source order.
	Reasons []string
}

const maxSafeInt = 1<<53 - 1

type translator struct {
	info *types.Info
	pkg  *types.Package

	out     bytes.Buffer
	literal strings.Builder // HTML waiting to be written as one string
	names   map[types.Object]string
	taken   map[string]bool
	labels  []string // Target of an unlabelled break: "" is the innermost loop
	temps   int

	styles  []string
	local   map[types.Object]string // Go text of local styles that never change
	del     ast.Expr                // The slices.Delete call whose result replaces its argument
	reasons []string

	styleWrites bool // Some local style is changed after it was made

	written map[string]bool                 // Slice types written in place anywhere in the component
	assigns map[types.Object]*ast.FuncLit   // Local closures by variable
	ranged  []types.Object                  // Slice variables of the enclosing range loops
	exits   map[*ast.AssignStmt]bool        // Assignments directly followed by break or return
	owner   map[types.Object]*ast.FuncLit   // Innermost function that declares a variable
	shared  map[types.Object]bool           // Variables also used by a function nested in their owner
	writers map[*ast.FuncLit][]types.Object // Variables a closure assigns, directly or through calls
}

// Translate translates every component constructor in files.
func Translate(files []*ast.File, pkg *types.Package, info *types.Info) []Component {
	var out []Component
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || !isConstructor(fn) {
				continue
			}
			t := &translator{info: info, pkg: pkg, names: map[types.Object]string{}, taken: map[string]bool{}, local: map[types.Object]string{}}
			out = append(out, t.component(fn))
		}
	}
	return out
}

func isConstructor(fn *ast.FuncDecl) bool {
	if fn.Recv != nil || fn.Body == nil || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return false
	}
	star, ok := fn.Type.Results.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := star.X.(*ast.Ident)
	return ok && strings.HasSuffix(id.Name, "Component") && strings.HasPrefix(strings.ToLower(fn.Name.Name), "new")
}

func (t *translator) component(fn *ast.FuncDecl) Component {
	t.analyse(fn)
	params := []string{"$rt", "$styles", "ctx"}
	for i, f := range fn.Type.Params.List {
		if i == 0 {
			continue // ctx
		}
		for _, n := range f.Names {
			t.usable(n)
			params = append(params, t.declare(n))
		}
	}
	for _, s := range fn.Body.List {
		if i, ok := s.(*ast.IfStmt); ok && i.Init == nil && types.ExprString(i.Cond) == "ctx == nil" {
			continue
		}
		t.stmt(s, nil)
	}
	t.flush()

	c := Component{Name: fn.Name.Name, Styles: t.styles, Reasons: t.reasons}
	if len(c.Reasons) == 0 {
		c.JS = fmt.Sprintf("function %s(%s) {\nconst $comp = {};\n%s}\n", c.Name, strings.Join(params, ", "), t.out.String())
	}
	return c
}

// refuse records why the component cannot run in the browser.
func (t *translator) refuse(format string, args ...any) string {
	reason := fmt.Sprintf(format, args...)
	if !slices.Contains(t.reasons, reason) {
		t.reasons = append(t.reasons, reason)
	}
	return "undefined"
}

func (t *translator) emit(format string, args ...any) {
	t.flush()
	fmt.Fprintf(&t.out, format, args...)
}

// html adds fixed HTML to the output. Neighbouring pieces become one string.
func (t *translator) html(s string) { t.literal.WriteString(s) }

func (t *translator) flush() {
	if t.literal.Len() > 0 {
		fmt.Fprintf(&t.out, "w.s += %s;\n", quote(t.literal.String()))
		t.literal.Reset()
	}
}

func quote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}

// ---- Names ----

// reserved words are legal Go identifiers that JavaScript does not accept as variables,
// plus the parameters every translated component has.
var reserved = map[string]bool{
	"arguments": true, "await": true, "catch": true, "class": true, "debugger": true, "delete": true, "do": true,
	"enum": true, "eval": true, "export": true, "extends": true, "finally": true, "function": true, "implements": true,
	"in": true, "instanceof": true, "let": true, "new": true, "null": true, "private": true, "protected": true,
	"public": true, "static": true, "super": true, "this": true, "throw": true, "try": true, "typeof": true,
	"undefined": true, "void": true, "while": true, "with": true, "yield": true, "NaN": true, "Infinity": true,
	"true": true, "false": true, "ctx": true, "w": true,
}

// declare gives a Go variable its own JavaScript name. Go allows `x := x`, where the
// new variable is filled from the old one; in JavaScript both names would be the new
// one, so variables never share a name.
func (t *translator) declare(id *ast.Ident) string {
	if id.Name == "_" {
		t.temps++
		return fmt.Sprintf("$%d", t.temps)
	}
	obj := t.info.Defs[id]
	if obj == nil {
		return t.name(id)
	}
	name := id.Name
	for n := 2; t.taken[name] || reserved[name]; n++ {
		name = fmt.Sprintf("%s$%d", id.Name, n)
	}
	t.taken[name] = true
	t.names[obj] = name
	return name
}

func (t *translator) name(id *ast.Ident) string {
	if n, ok := t.names[t.object(id)]; ok {
		return n
	}
	return t.refuse("uses the package variable %s", id.Name)
}

func (t *translator) object(id *ast.Ident) types.Object {
	if o := t.info.Defs[id]; o != nil {
		return o
	}
	return t.info.Uses[id]
}

func (t *translator) temp() string {
	t.temps++
	return fmt.Sprintf("$%d", t.temps)
}

// ---- Types ----

func (t *translator) typeOf(e ast.Expr) types.Type {
	if x := t.info.TypeOf(e); x != nil {
		return x
	}
	return types.Typ[types.Invalid]
}

func basic(x types.Type) *types.Basic {
	b, _ := x.Underlying().(*types.Basic)
	return b
}

func isString(x types.Type) bool { b := basic(x); return b != nil && b.Info()&types.IsString != 0 }
func isInt(x types.Type) bool    { b := basic(x); return b != nil && b.Info()&types.IsInteger != 0 }
func isFloat(x types.Type) bool  { b := basic(x); return b != nil && b.Info()&types.IsFloat != 0 }
func isSlice(x types.Type) bool  { _, ok := x.Underlying().(*types.Slice); return ok }

func typeName(x types.Type) string {
	return types.TypeString(x, func(p *types.Package) string { return p.Name() })
}

// unsupported returns the part of x that has no exact JavaScript counterpart, or nil.
func unsupported(x types.Type) types.Type { return unsupportedIn(x, map[types.Type]bool{}) }

func unsupportedIn(x types.Type, seen map[types.Type]bool) types.Type {
	if seen[x] {
		return nil
	}
	seen[x] = true
	switch u := x.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool, types.Int, types.Int64, types.Float64, types.String, types.UntypedBool, types.UntypedInt,
			types.UntypedFloat, types.UntypedString, types.UntypedNil:
			return nil
		}
	case *types.Slice:
		if i, ok := u.Elem().Underlying().(*types.Interface); ok && i.Empty() {
			return nil // The arguments of an event handler
		}
		return unsupportedIn(u.Elem(), seen)
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			if u.Field(i).Embedded() {
				return x
			}
			if bad := unsupportedIn(u.Field(i).Type(), seen); bad != nil {
				return bad
			}
		}
		return nil
	case *types.Signature:
		return nil
	case *types.Interface:
		if types.Identical(x, types.Universe.Lookup("error").Type()) {
			return nil // Only comparing with nil is translated
		}
	}
	return x
}

func (t *translator) usable(e ast.Expr) bool {
	if bad := unsupported(t.typeOf(e)); bad != nil {
		t.refuse("uses the type %s", typeName(bad))
		return false
	}
	return true
}

// printable reports whether writing a value of type x prints its plain value. A String
// or Error method would change what Go prints.
func printable(x types.Type) bool {
	if basic(x) == nil || unsupported(x) != nil {
		return false
	}
	if n, ok := types.Unalias(x).(*types.Named); ok {
		for i := 0; i < n.NumMethods(); i++ {
			switch n.Method(i).Name() {
			case "String", "Error", "Format", "GoString":
				return false
			}
		}
	}
	return true
}

func isRuntimeType(x types.Type, name string) bool {
	n, ok := types.Unalias(x).(*types.Named)
	return ok && n.Obj().Name() == name && n.Obj().Pkg() != nil && strings.HasSuffix(n.Obj().Pkg().Path(), "pkg/runtime")
}

func isStyle(x types.Type) bool {
	if p, ok := x.(*types.Pointer); ok {
		x = p.Elem()
	}
	n, ok := types.Unalias(x).(*types.Named)
	return ok && n.Obj().Pkg() != nil && strings.HasSuffix(n.Obj().Pkg().Path(), "pkg/styles")
}

// ---- Expressions ----

// value translates e for a place that stores it: an assignment, an argument or a result.
func (t *translator) value(e ast.Expr) string {
	if x := t.typeOf(e); isSlice(x) && !t.fresh(e) && t.written[typeKey(x)] {
		t.refuse("keeps %s in two places and changes a %s in place", types.ExprString(e), typeName(x))
	}
	return t.expr(e)
}

func typeKey(x types.Type) string { return types.TypeString(x.Underlying(), nil) }

// fresh reports whether the slice e has no other owner.
func (t *translator) fresh(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.CompositeLit:
		return true
	case *ast.Ident:
		return t.info.Types[x].IsNil()
	case *ast.CallExpr:
		if t.isBuiltin(x.Fun, "append") {
			return t.fresh(x.Args[0])
		}
		return true // strings.Split, or a local function, whose results are checked where it returns them
	}
	return false
}

func (t *translator) expr(e ast.Expr) string {
	if tv := t.info.Types[e]; tv.Value != nil {
		return t.constant(tv)
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return "(" + t.expr(x.X) + ")"

	case *ast.Ident:
		if t.info.Types[x].IsNil() {
			if isSlice(t.typeOf(x)) {
				return "[]"
			}
			return "null"
		}
		if !t.usable(x) {
			return "undefined"
		}
		return t.name(x)

	case *ast.UnaryExpr:
		switch {
		case x.Op == token.NOT:
			return "!" + t.expr(x.X)
		case x.Op == token.SUB && isInt(t.typeOf(x.X)):
			return "(0 - " + t.expr(x.X) + ")" // Not -x, which turns 0 into -0
		case x.Op == token.SUB && isFloat(t.typeOf(x.X)):
			return "(-" + t.expr(x.X) + ")"
		case x.Op == token.ADD:
			return t.expr(x.X)
		}
		return t.refuse("uses the operator %s", x.Op)

	case *ast.BinaryExpr:
		return t.binary(x)

	case *ast.FuncLit:
		return t.function(x)

	case *ast.IndexExpr:
		if !isSlice(t.typeOf(x.X)) {
			return t.refuse("indexes a %s", typeName(t.typeOf(x.X)))
		}
		if !t.usable(x.X) {
			return "undefined"
		}
		return fmt.Sprintf("$rt.at(%s, %s)", t.expr(x.X), t.expr(x.Index))

	case *ast.SliceExpr:
		if !isSlice(t.typeOf(x.X)) || x.Slice3 {
			return t.refuse("slices a %s", typeName(t.typeOf(x.X)))
		}
		if !t.usable(x.X) {
			return "undefined"
		}
		lo, hi := "0", "undefined"
		if x.Low != nil {
			lo = t.expr(x.Low)
		}
		if x.High != nil {
			hi = t.expr(x.High)
		}
		return fmt.Sprintf("$rt.slice(%s, %s, %s)", t.expr(x.X), lo, hi)

	case *ast.CompositeLit:
		return t.composite(x)

	case *ast.SelectorExpr:
		if s := t.info.Selections[x]; s == nil {
			return t.refuse("reads %s", types.ExprString(x))
		} else if s.Kind() != types.FieldVal || len(s.Index()) != 1 {
			return t.refuse("uses the method %s", types.ExprString(x))
		}
		if !t.usable(x.X) || !t.usable(x) {
			return "undefined"
		}
		return t.expr(x.X) + "." + field(x.Sel.Name)

	case *ast.CallExpr:
		return t.call(x)
	}
	return t.refuse("uses %s", types.ExprString(e))
}

// field keeps __proto__, which JavaScript treats specially, an ordinary property.
func field(name string) string {
	if name == "__proto__" {
		return "$proto"
	}
	return name
}

func (t *translator) constant(tv types.TypeAndValue) string {
	if bad := unsupported(tv.Type); bad != nil {
		return t.refuse("uses the type %s", typeName(bad))
	}
	switch {
	case isString(tv.Type):
		return quote(constant.StringVal(tv.Value))
	case isInt(tv.Type):
		n, ok := constant.Int64Val(constant.ToInt(tv.Value))
		if !ok || n > maxSafeInt || n < -maxSafeInt {
			return t.refuse("uses the number %s, which JavaScript cannot hold exactly", tv.Value.ExactString())
		}
		return number(fmt.Sprint(n))
	case isFloat(tv.Type):
		f, _ := constant.Float64Val(tv.Value)
		b, err := json.Marshal(f)
		if err != nil {
			return t.refuse("uses the number %s", tv.Value.ExactString())
		}
		return number(string(b))
	}
	return tv.Value.ExactString() // bool
}

func number(s string) string {
	if strings.HasPrefix(s, "-") {
		return "(" + s + ")"
	}
	return s
}

func (t *translator) binary(x *ast.BinaryExpr) string {
	typ := t.typeOf(x.X)
	if t.info.Types[x.X].IsNil() {
		typ = t.typeOf(x.Y)
	}
	l, r := t.expr(x.X), t.expr(x.Y)
	switch x.Op {
	case token.LAND, token.LOR:
		return fmt.Sprintf("(%s %s %s)", l, x.Op, r)
	case token.EQL, token.NEQ:
		if basic(typ) == nil && !types.Identical(typ, types.Universe.Lookup("error").Type()) {
			return t.refuse("compares two values of type %s", typeName(typ))
		}
		return fmt.Sprintf("(%s %s= %s)", l, x.Op, r)
	case token.LSS, token.GTR, token.LEQ, token.GEQ:
		if isString(typ) {
			return t.refuse("puts text in order with %s", x.Op)
		}
		return fmt.Sprintf("(%s %s %s)", l, x.Op, r)
	}
	return t.arithmetic(x.Op, typ, l, r)
}

func (t *translator) arithmetic(op token.Token, typ types.Type, l, r string) string {
	switch op {
	case token.ADD, token.SUB, token.MUL:
		if isInt(typ) {
			return fmt.Sprintf("$rt.int(%s %s %s)", l, op, r)
		}
		return fmt.Sprintf("(%s %s %s)", l, op, r)
	case token.QUO:
		if isInt(typ) {
			return fmt.Sprintf("$rt.div(%s, %s)", l, r)
		}
		return fmt.Sprintf("(%s / %s)", l, r)
	case token.REM:
		return fmt.Sprintf("$rt.mod(%s, %s)", l, r)
	}
	return t.refuse("uses the operator %s", op)
}

func (t *translator) composite(x *ast.CompositeLit) string {
	if !t.usable(x) {
		return "undefined"
	}
	switch u := t.typeOf(x).Underlying().(type) {
	case *types.Slice:
		var elems []string
		for _, el := range x.Elts {
			if _, ok := el.(*ast.KeyValueExpr); ok {
				return t.refuse("uses a list with numbered positions")
			}
			elems = append(elems, t.value(el))
		}
		return "[" + strings.Join(elems, ", ") + "]"
	case *types.Struct:
		given := map[string]string{}
		for i, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				given[kv.Key.(*ast.Ident).Name] = t.value(kv.Value)
			} else {
				given[u.Field(i).Name()] = t.value(el)
			}
		}
		var fields []string
		for i := 0; i < u.NumFields(); i++ {
			f := u.Field(i)
			v, ok := given[f.Name()]
			if !ok {
				v = t.zero(f.Type())
			}
			fields = append(fields, field(f.Name())+": "+v)
		}
		return "({" + strings.Join(fields, ", ") + "})"
	}
	return t.refuse("uses the type %s", typeName(t.typeOf(x)))
}

func (t *translator) zero(x types.Type) string {
	if bad := unsupported(x); bad != nil {
		return t.refuse("uses the type %s", typeName(bad))
	}
	switch u := x.Underlying().(type) {
	case *types.Basic:
		switch {
		case isString(x):
			return `""`
		case u.Info()&types.IsBoolean != 0:
			return "false"
		}
		return "0"
	case *types.Slice:
		return "[]"
	case *types.Struct:
		var fields []string
		for i := 0; i < u.NumFields(); i++ {
			fields = append(fields, field(u.Field(i).Name())+": "+t.zero(u.Field(i).Type()))
		}
		return "({" + strings.Join(fields, ", ") + "})"
	}
	return "null"
}

// ---- Calls ----

func (t *translator) isBuiltin(fun ast.Expr, name string) bool {
	id, ok := ast.Unparen(fun).(*ast.Ident)
	if !ok || id.Name != name {
		return false
	}
	_, ok = t.info.Uses[id].(*types.Builtin)
	return ok
}

// packageFunc returns "strings.TrimSpace" for a call to a function of an imported
// package, with the import path for anything outside the standard library.
func (t *translator) packageFunc(fun ast.Expr) (pkg, name string) {
	switch x := ast.Unparen(fun).(type) {
	case *ast.IndexExpr: // goxrt.EvalJS[string]
		return t.packageFunc(x.X)
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			if p, ok := t.info.Uses[id].(*types.PkgName); ok {
				return p.Imported().Path(), x.Sel.Name
			}
		}
	}
	return "", ""
}

func (t *translator) args(list []ast.Expr) string {
	var out []string
	for _, a := range list {
		out = append(out, t.value(a))
	}
	return strings.Join(out, ", ")
}

// library lists the standard library functions runtime.js implements exactly.
var library = map[string]bool{
	"strings.Contains": true, "strings.HasPrefix": true, "strings.HasSuffix": true, "strings.Join": true,
	"strings.Repeat": true, "strings.ReplaceAll": true, "strings.Split": true, "strings.ToLower": true,
	"strings.ToUpper": true, "strings.TrimSpace": true, "strings.TrimPrefix": true, "strings.TrimSuffix": true,
	"strings.Fields": true, "strconv.Itoa": true, "strconv.Atoi": true, "strconv.ParseFloat": true, "strconv.FormatBool": true,
	"math.Abs": true, "math.Ceil": true, "math.Floor": true, "math.IsInf": true, "math.IsNaN": true, "math.Max": true,
	"math.Min": true, "math.Round": true, "math.Sqrt": true, "math.Trunc": true, "slices.Contains": true,
}

func (t *translator) call(x *ast.CallExpr) string {
	if tv := t.info.Types[x.Fun]; tv.IsType() {
		return t.conversion(x)
	}
	if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
		switch t.info.Uses[id].(type) {
		case *types.Builtin:
			return t.builtin(id.Name, x)
		case *types.Var:
			if x.Ellipsis.IsValid() {
				return t.refuse("calls %s with ...", id.Name)
			}
			t.checkLoopCall(id)
			var args []string
			for i, a := range x.Args {
				if t.onlyReads(id, i) {
					args = append(args, t.expr(a))
				} else {
					args = append(args, t.value(a))
				}
			}
			return t.name(id) + "(" + strings.Join(args, ", ") + ")"
		}
		return t.refuse("calls %s", id.Name)
	}

	path, name := t.packageFunc(x.Fun)
	switch {
	case strings.HasSuffix(path, "pkg/runtime"):
		switch name {
		case "Ternary":
			return fmt.Sprintf("$rt.ternary(%s)", t.args(x.Args))
		case "EvalJS":
			return t.refuse("waits for a value from @js")
		}
	case path == "fmt":
		return t.format(name, x)
	case path == "strconv" && name == "ParseInt":
		if t.isConst(x.Args[1], 10) && t.isConst(x.Args[2], 64) {
			return "$rt.strconv.Atoi(" + t.args(x.Args[:1]) + ")"
		}
	case path == "strconv" && name == "ParseFloat" && !t.isConst(x.Args[1], 64):
		return t.refuse("calls strconv.ParseFloat for 32 bits")
	case path == "slices" && name == "Delete":
		if t.del != x {
			return t.refuse("calls slices.Delete but keeps the result somewhere else")
		}
		return fmt.Sprintf("$rt.slices.Delete(%s, %s, %s)", t.expr(x.Args[0]), t.expr(x.Args[1]), t.expr(x.Args[2]))
	case path == "slices" && name == "Contains" && basic(t.typeOf(x.Args[1])) == nil:
		return t.refuse("compares two values of type %s", typeName(t.typeOf(x.Args[1])))
	}
	if library[path+"."+name] {
		var args []string
		for _, a := range x.Args {
			args = append(args, t.expr(a)) // None of them keeps a list it is given
		}
		return fmt.Sprintf("$rt.%s.%s(%s)", path, name, strings.Join(args, ", "))
	}

	if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
		if p, isPtr := t.typeOf(sel.X).(*types.Pointer); isPtr && isRuntimeType(p.Elem(), "Context") {
			switch sel.Sel.Name {
			case "NextEventID", "RegisterHandler", "RegisterBinder", "BindKey":
				return fmt.Sprintf("ctx.%s(%s)", sel.Sel.Name, t.args(x.Args))
			case "RenderChild":
				return t.refuse("has a child component")
			case "ExecJS":
				return t.refuse("runs @js from a Go handler")
			}
		}
		if _, ok := sel.X.(*ast.CallExpr); ok {
			return t.expr(sel.X) // In time.Now().Year(), the reason is time.Now
		}
	}
	return t.refuse("calls %s", types.ExprString(x.Fun))
}

func (t *translator) isConst(e ast.Expr, want int64) bool {
	v := t.info.Types[e].Value
	if v == nil {
		return false
	}
	n, ok := constant.Int64Val(constant.ToInt(v))
	return ok && n == want
}

func (t *translator) conversion(x *ast.CallExpr) string {
	to, from := t.typeOf(x), t.typeOf(x.Args[0])
	if !t.usable(x) || !t.usable(x.Args[0]) {
		return "undefined"
	}
	arg := t.expr(x.Args[0])
	switch {
	case isInt(to) && isFloat(from):
		return "$rt.trunc(" + arg + ")"
	case isInt(to) && isInt(from), isFloat(to) && (isInt(from) || isFloat(from)), isString(to) && isString(from):
		return arg
	}
	return t.refuse("converts %s to %s", typeName(from), typeName(to))
}

func (t *translator) builtin(name string, x *ast.CallExpr) string {
	switch name {
	case "len":
		if isString(t.typeOf(x.Args[0])) {
			return "$rt.bytes(" + t.expr(x.Args[0]) + ")" // Go counts bytes
		}
		if isSlice(t.typeOf(x.Args[0])) {
			return t.expr(x.Args[0]) + ".length"
		}
	case "append":
		if !t.usable(x) {
			return "undefined"
		}
		parts := []string{"..." + t.expr(x.Args[0])}
		for i, a := range x.Args[1:] {
			if x.Ellipsis.IsValid() && i == len(x.Args)-2 {
				if isString(t.typeOf(a)) {
					return t.refuse("appends text as bytes")
				}
				parts = append(parts, "..."+t.expr(a)) // Copies the elements
			} else {
				parts = append(parts, t.value(a))
			}
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case "min", "max":
		if isString(t.typeOf(x)) {
			return t.refuse("puts text in order with %s", name)
		}
		return fmt.Sprintf("Math.%s(%s)", name, t.args(x.Args))
	}
	return t.refuse("calls %s", name)
}

// format translates fmt.Sprint with one argument and fmt.Sprintf with a fixed format.
func (t *translator) format(name string, x *ast.CallExpr) string {
	if name == "Sprint" && len(x.Args) == 1 && printable(t.typeOf(x.Args[0])) {
		return t.text(x.Args[0])
	}
	if name != "Sprintf" || x.Ellipsis.IsValid() || t.info.Types[x.Args[0]].Value == nil {
		return t.refuse("calls fmt.%s", name)
	}
	format := constant.StringVal(t.info.Types[x.Args[0]].Value)
	args := x.Args[1:]
	parts := []string{`""`}
	for format != "" {
		i := strings.IndexByte(format, '%')
		if i < 0 {
			parts = append(parts, quote(format))
			break
		}
		if i > 0 {
			parts = append(parts, quote(format[:i]))
		}
		format = format[i+1:]
		if strings.HasPrefix(format, "%") {
			parts, format = append(parts, `"%"`), format[1:]
			continue
		}
		var pad, prec int
		spec := format
		if n, _ := fmt.Sscanf(format, "0%1d", &pad); n == 1 {
			format = format[2:]
		}
		hasPrec := false
		if n, _ := fmt.Sscanf(format, ".%1d", &prec); n == 1 {
			hasPrec, format = true, format[2:]
		}
		if format == "" || len(args) == 0 || !printable(t.typeOf(args[0])) {
			return t.refuse("calls fmt.Sprintf with %%%s", spec)
		}
		arg, verb := args[0], format[0]
		args, format = args[1:], format[1:]
		typ := t.typeOf(arg)
		switch {
		case verb == 'v' && pad == 0 && !hasPrec, verb == 's' && isString(typ) && pad == 0 && !hasPrec:
			parts = append(parts, t.text(arg))
		case verb == 'd' && isInt(typ) && !hasPrec:
			parts = append(parts, fmt.Sprintf("$rt.pad(%s, %d)", t.expr(arg), pad))
		case verb == 'f' && isFloat(typ) && pad == 0 && hasPrec:
			parts = append(parts, fmt.Sprintf("$rt.fixed(%s, %d)", t.expr(arg), prec))
		default:
			return t.refuse("calls fmt.Sprintf with %%%s", spec)
		}
	}
	if len(args) > 0 {
		return t.refuse("calls fmt.Sprintf with more values than the format has")
	}
	return "(" + strings.Join(parts, " + ") + ")"
}

// text is what Go prints for a basic value.
func (t *translator) text(e ast.Expr) string {
	switch typ := t.typeOf(e); {
	case isString(typ):
		return t.expr(e)
	case isFloat(typ):
		return "$rt.float(" + t.expr(e) + ")"
	}
	return "String(" + t.expr(e) + ")"
}

// ---- Functions and statements ----

func (t *translator) function(x *ast.FuncLit) string {
	if x.Type.Results != nil && x.Type.Results.NumFields() > 1 {
		return t.refuse("has a function that returns several values")
	}
	if x.Type.Results != nil && len(x.Type.Results.List) == 1 && len(x.Type.Results.List[0].Names) > 0 {
		return t.refuse("has a function with a named result")
	}
	var params []string
	for _, f := range x.Type.Params.List {
		if _, ok := f.Type.(*ast.Ellipsis); ok {
			return t.refuse("has a function that takes ...")
		}
		if len(f.Names) == 0 {
			params = append(params, t.temp())
		}
		for _, n := range f.Names {
			params = append(params, t.declare(n))
		}
	}
	return "(" + strings.Join(params, ", ") + ") => {\n" + t.nested(func() {
		labels, ranged := t.labels, t.ranged
		t.labels, t.ranged = nil, nil
		t.block(x.Body.List, x)
		t.labels, t.ranged = labels, ranged
	}) + "}"
}

// nested returns what fn emits instead of adding it to the output.
func (t *translator) nested(fn func()) string {
	outer, literal := t.out, t.literal.String()
	t.out = bytes.Buffer{}
	t.literal.Reset()
	fn()
	t.flush()
	inner := t.out.String()
	t.out = outer
	t.literal.WriteString(literal)
	return inner
}

func (t *translator) block(list []ast.Stmt, fn *ast.FuncLit) {
	for _, s := range list {
		t.stmt(s, fn)
	}
}

// vexWrite returns CALL from the `if err := CALL; err != nil { return err }` that Vex
// writes around everything that can fail while rendering.
func vexWrite(s *ast.IfStmt) *ast.CallExpr {
	as, ok := s.Init.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 || s.Else != nil || len(s.Body.List) != 1 || types.ExprString(s.Cond) != "err != nil" {
		return nil
	}
	ret, ok := s.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 || types.ExprString(ret.Results[0]) != "err" {
		return nil
	}
	call, _ := as.Rhs[0].(*ast.CallExpr)
	return call
}

func (t *translator) stmt(s ast.Stmt, fn *ast.FuncLit) {
	switch x := s.(type) {
	case *ast.EmptyStmt:
	case *ast.BlockStmt:
		t.emit("{\n")
		t.block(x.List, fn)
		t.emit("}\n")
	case *ast.ExprStmt:
		call := t.expr(x.X)
		t.emit("%s;\n", call)
	case *ast.IncDecStmt:
		op := token.ADD
		if x.Tok == token.DEC {
			op = token.SUB
		}
		t.assign(x.X, t.arithmetic(op, t.typeOf(x.X), t.expr(x.X), "1"))
	case *ast.ReturnStmt:
		t.returns(x, fn)
	case *ast.DeclStmt:
		t.declaration(x)
	case *ast.AssignStmt:
		t.assignment(x)
	case *ast.IfStmt:
		t.conditional(x, fn)
	case *ast.SwitchStmt:
		t.switches(x, fn)
	case *ast.ForStmt:
		t.loop(x, fn)
	case *ast.RangeStmt:
		t.ranges(x, fn)
	case *ast.BranchStmt:
		switch {
		case x.Label != nil || (x.Tok != token.BREAK && x.Tok != token.CONTINUE):
			t.refuse("uses %s with a label", x.Tok)
		case x.Tok == token.BREAK && len(t.labels) > 0 && t.labels[len(t.labels)-1] != "":
			t.emit("break %s;\n", t.labels[len(t.labels)-1])
		default:
			t.emit("%s;\n", x.Tok)
		}
	case *ast.GoStmt:
		t.refuse("starts a goroutine")
	case *ast.DeferStmt:
		t.refuse("uses defer")
	default:
		t.refuse("uses a statement that has no JavaScript version")
	}
}

func (t *translator) returns(x *ast.ReturnStmt, fn *ast.FuncLit) {
	if len(x.Results) == 0 {
		t.emit("return;\n")
		return
	}
	if len(x.Results) > 1 {
		t.refuse("has a function that returns several values")
		return
	}
	res := x.Results[0]
	if id, ok := res.(*ast.Ident); ok {
		if p, isPtr := t.typeOf(id).(*types.Pointer); isPtr && strings.HasSuffix(typeName(p.Elem()), "Component") {
			t.emit("return $comp;\n")
			return
		}
		// A slice that only this function knows has one owner again once it is returned.
		if obj := t.object(id); fn != nil && t.owner[obj] == fn && !t.shared[obj] && isSlice(t.typeOf(id)) {
			v := t.expr(id)
			t.emit("return %s;\n", v)
			return
		}
	}
	v := t.value(res)
	t.emit("return %s;\n", v)
}

func (t *translator) declaration(x *ast.DeclStmt) {
	g := x.Decl.(*ast.GenDecl)
	for _, sp := range g.Specs {
		v, ok := sp.(*ast.ValueSpec)
		if g.Tok == token.CONST && ok {
			continue // Constants are written out where they are used
		}
		if !ok {
			continue // A type: its values are translated where they are used
		}
		if len(v.Values) > 0 && len(v.Values) != len(v.Names) {
			t.refuse("declares several variables from one call")
			return
		}
		for i, n := range v.Names {
			val := ""
			if i < len(v.Values) {
				val = t.value(v.Values[i])
			} else {
				val = t.zero(t.typeOf(n))
			}
			name := t.declare(n)
			t.emit("let %s = %s;\n", name, val)
		}
	}
}

func isBlank(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "_"
}

func (t *translator) assignment(x *ast.AssignStmt) {
	if len(x.Lhs) == 1 && isBlank(x.Lhs[0]) {
		if _, plain := x.Rhs[0].(*ast.Ident); plain {
			return // Vex writes `_ = x` so that Go accepts an unused variable
		}
	}
	// comp := &CounterComponent{Ctx: ctx} and comp.render = func(w io.Writer) error {...}
	if len(x.Lhs) == 1 {
		if id, ok := x.Lhs[0].(*ast.Ident); ok && id.Name == "comp" && x.Tok == token.DEFINE {
			if _, ok := x.Rhs[0].(*ast.UnaryExpr); ok {
				return
			}
		}
		if lit, ok := x.Rhs[0].(*ast.FuncLit); ok && types.ExprString(x.Lhs[0]) == "comp.render" {
			body := t.nested(func() { t.block(lit.Body.List, lit) })
			t.emit("$comp.render = (w) => {\n%s};\n", body)
			return
		}
	}

	if id, ok := x.Lhs[0].(*ast.Ident); ok && len(x.Lhs) == 1 && x.Tok == token.DEFINE && isStyle(t.typeOf(id)) {
		if t.styleWrites || !t.fixed(x.Rhs[0]) {
			t.refuse("has a style that depends on state")
		}
		t.local[t.info.Defs[id]] = t.source(x.Rhs[0])
		return
	}

	if len(x.Lhs) > 1 && len(x.Rhs) == 1 {
		t.pair(x)
		return
	}
	if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
		op := map[token.Token]token.Token{token.ADD_ASSIGN: token.ADD, token.SUB_ASSIGN: token.SUB, token.MUL_ASSIGN: token.MUL,
			token.QUO_ASSIGN: token.QUO, token.REM_ASSIGN: token.REM}[x.Tok]
		if op == token.ILLEGAL {
			t.refuse("uses the operator %s", x.Tok)
			return
		}
		t.assign(x.Lhs[0], t.arithmetic(op, t.typeOf(x.Lhs[0]), t.expr(x.Lhs[0]), t.expr(x.Rhs[0])))
		return
	}

	vals := make([]string, len(x.Rhs))
	for i, r := range x.Rhs {
		if t.selfAppend(x.Lhs[i], r) {
			t.checkLoopAssign(x, x.Lhs[i])
			t.del = ast.Unparen(r)
			vals[i] = t.expr(r)
			continue
		}
		if c, ok := ast.Unparen(r).(*ast.CallExpr); ok && t.isBuiltin(c.Fun, "append") && !t.fresh(c.Args[0]) {
			t.refuse("appends to %s but keeps the result somewhere else", types.ExprString(c.Args[0]))
		}
		t.checkLoopAssign(x, x.Lhs[i])
		vals[i] = t.value(r)
	}
	if len(vals) > 1 { // a, b = b, a
		for i := range vals {
			tmp := t.temp()
			t.emit("const %s = %s;\n", tmp, vals[i])
			vals[i] = tmp
		}
	}
	for i, l := range x.Lhs {
		if id, ok := l.(*ast.Ident); ok && x.Tok == token.DEFINE && t.info.Defs[id] != nil {
			t.usable(id)
			name := t.declare(id)
			t.emit("let %s = %s;\n", name, vals[i])
			continue
		}
		t.assign(l, vals[i])
	}
}

// pair translates `n, err := strconv.Atoi(s)` and `s, ok := args[0].(string)`.
func (t *translator) pair(x *ast.AssignStmt) {
	var val string
	switch r := x.Rhs[0].(type) {
	case *ast.CallExpr:
		path, name := t.packageFunc(r.Fun)
		if path != "strconv" || (name != "Atoi" && name != "ParseFloat" && name != "ParseInt") {
			t.refuse("calls %s", types.ExprString(r.Fun))
			return
		}
		val = t.expr(r)
	case *ast.TypeAssertExpr:
		ix, ok := r.X.(*ast.IndexExpr)
		b := basic(t.typeOf(r.Type))
		if !ok || b == nil || (b.Kind() != types.String && b.Kind() != types.Bool) {
			t.refuse("checks for the type %s", types.ExprString(r.Type))
			return
		}
		val = fmt.Sprintf("$rt.assert(%s, %q)", t.expr(ix), map[bool]string{true: "string", false: "boolean"}[b.Kind() == types.String])
	default:
		t.refuse("uses %s", types.ExprString(x.Rhs[0]))
		return
	}
	tmp := t.temp()
	t.emit("const %s = %s;\n", tmp, val)
	for i, l := range x.Lhs {
		if isBlank(l) {
			continue
		}
		v := fmt.Sprintf("%s[%d]", tmp, i)
		if id, ok := l.(*ast.Ident); ok && t.info.Defs[id] != nil {
			name := t.declare(id)
			t.emit("let %s = %s;\n", name, v)
			continue
		}
		t.assign(l, v)
	}
}

// assign stores the JavaScript expression val in lhs. Structs are never changed in
// place: writing a field makes a new object, so every other copy keeps its value, as
// it would in Go.
func (t *translator) assign(lhs ast.Expr, val string) {
	switch x := ast.Unparen(lhs).(type) {
	case *ast.Ident:
		if x.Name == "_" {
			t.emit("%s;\n", val)
			return
		}
		name := t.name(x)
		t.emit("%s = %s;\n", name, val)
		return
	case *ast.IndexExpr:
		if _, ok := x.X.(*ast.Ident); ok && isSlice(t.typeOf(x.X)) && !hasCall(x.Index) {
			list, i := t.expr(x.X), t.expr(x.Index)
			t.emit("$rt.put(%s, %s, %s);\n", list, i, val)
			return
		}
	case *ast.SelectorExpr:
		if s := t.info.Selections[x]; s != nil && s.Kind() == types.FieldVal && len(s.Index()) == 1 && t.usable(x.X) {
			t.assign(x.X, fmt.Sprintf("({...%s, %s: %s})", t.expr(x.X), field(x.Sel.Name), val))
			return
		}
	}
	t.refuse("writes to %s", types.ExprString(lhs))
}

func hasCall(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if _, ok := n.(*ast.CallExpr); ok {
			found = true
		}
		return !found
	})
	return found
}

func (t *translator) conditional(x *ast.IfStmt, fn *ast.FuncLit) {
	if call := vexWrite(x); call != nil {
		t.write(call)
		return
	}
	if x.Init != nil {
		t.emit("{\n")
		t.stmt(x.Init, fn)
		defer t.emit("}\n")
	}
	cond := t.expr(x.Cond)
	t.emit("if (%s) {\n", cond)
	t.block(x.Body.List, fn)
	t.emit("}\n")
	if x.Else != nil {
		t.emit("else {\n")
		t.stmt(x.Else, fn)
		t.emit("}\n")
	}
}

func (t *translator) switches(x *ast.SwitchStmt, fn *ast.FuncLit) {
	t.emit("{\n")
	defer t.emit("}\n")
	if x.Init != nil {
		t.stmt(x.Init, fn)
	}
	tag := ""
	if x.Tag != nil {
		if basic(t.typeOf(x.Tag)) == nil {
			t.refuse("compares two values of type %s", typeName(t.typeOf(x.Tag)))
			return
		}
		tag = t.temp()
		v := t.expr(x.Tag)
		t.emit("const %s = %s;\n", tag, v)
	}
	label := t.temp()
	t.labels = append(t.labels, label)
	t.emit("%s: {\n", label)
	var def *ast.CaseClause
	for _, s := range x.Body.List {
		c := s.(*ast.CaseClause)
		for _, b := range c.Body {
			if br, ok := b.(*ast.BranchStmt); ok && br.Tok == token.FALLTHROUGH {
				t.refuse("uses fallthrough")
			}
		}
		if c.List == nil {
			def = c
			continue
		}
		var conds []string
		for _, e := range c.List {
			v := t.expr(e)
			if tag != "" {
				v = tag + " === " + v
			}
			conds = append(conds, v)
		}
		t.emit("if (%s) {\n", strings.Join(conds, " || "))
		t.block(c.Body, fn)
		t.emit("break %s;\n}\n", label)
	}
	if def != nil {
		t.block(def.Body, fn)
	}
	t.emit("}\n")
	t.labels = t.labels[:len(t.labels)-1]
}

func (t *translator) loop(x *ast.ForStmt, fn *ast.FuncLit) {
	// Go gives every turn its own copy of the loop variable, and so does `let` in a
	// JavaScript for statement. Only the simple counting form is translated.
	var init, post string
	if x.Init != nil {
		as, ok := x.Init.(*ast.AssignStmt)
		if !ok || as.Tok != token.DEFINE || len(as.Lhs) != 1 || len(as.Rhs) != 1 || !isInt(t.typeOf(as.Lhs[0])) {
			t.refuse("uses a for loop that does more than count")
			return
		}
		v := t.value(as.Rhs[0])
		init = "let " + t.declare(as.Lhs[0].(*ast.Ident)) + " = " + v
	}
	cond := ""
	if x.Cond != nil {
		cond = t.expr(x.Cond)
	}
	if x.Post != nil {
		post = strings.TrimSuffix(strings.TrimSpace(t.nested(func() { t.stmt(x.Post, fn) })), ";")
		if strings.ContainsAny(post, ";\n") {
			t.refuse("uses a for loop that does more than count")
			return
		}
	}
	t.labels = append(t.labels, "")
	t.emit("for (%s; %s; %s) {\n$rt.tick();\n", init, cond, post)
	t.block(x.Body.List, fn)
	t.emit("}\n")
	t.labels = t.labels[:len(t.labels)-1]
}

func (t *translator) ranges(x *ast.RangeStmt, fn *ast.FuncLit) {
	typ := t.typeOf(x.X)
	if x.Tok == token.ASSIGN || (!isSlice(typ) && !isInt(typ)) {
		t.refuse("loops over a %s", typeName(typ))
		return
	}
	if !t.usable(x.X) {
		return
	}
	over, n, i := t.temp(), t.temp(), t.temp()
	src := t.expr(x.X)
	t.emit("{\nconst %s = %s;\n", over, src)
	if isInt(typ) {
		t.emit("const %s = %s;\n", n, over)
	} else {
		t.emit("const %s = %s.length;\n", n, over)
	}
	t.emit("for (let %s = 0; %s < %s; %s++) {\n$rt.tick();\n", i, i, n, i)
	if x.Key != nil && !isBlank(x.Key) {
		t.emit("let %s = %s;\n", t.declare(x.Key.(*ast.Ident)), i)
	}
	if x.Value != nil && !isBlank(x.Value) {
		if el := t.typeOf(x.Value); isSlice(el) && t.written[typeKey(el)] {
			t.refuse("keeps %s in two places and changes a %s in place", types.ExprString(x.Value), typeName(el))
		}
		t.emit("let %s = %s[%s];\n", t.declare(x.Value.(*ast.Ident)), over, i)
	}
	var ranged types.Object
	if id := rootIdent(x.X); id != nil {
		ranged = t.object(id)
	}
	t.labels, t.ranged = append(t.labels, ""), append(t.ranged, ranged)
	t.block(x.Body.List, fn)
	t.labels, t.ranged = t.labels[:len(t.labels)-1], t.ranged[:len(t.ranged)-1]
	t.emit("}\n}\n")
}

// ---- Writing HTML ----

func (t *translator) constString(e ast.Expr) (string, bool) {
	if v := t.info.Types[e].Value; v != nil && v.Kind() == constant.String {
		return constant.StringVal(v), true
	}
	return "", false
}

func (t *translator) write(x *ast.CallExpr) {
	path, name := t.packageFunc(x.Fun)
	if path == "io" && name == "WriteString" {
		if s, ok := t.constString(x.Args[1]); ok {
			t.html(s)
			return
		}
		v := t.expr(x.Args[1])
		t.emit("w.s += %s;\n", v)
		return
	}
	if !strings.HasSuffix(path, "pkg/runtime") {
		t.expr(x) // Records why it cannot be translated
		return
	}
	switch name {
	case "WriteEscaped":
		v := x.Args[1]
		typ := t.typeOf(v)
		if isRuntimeType(typ, "HTML") {
			js := t.expr(v)
			t.emit("w.s += %s;\n", js)
			return
		}
		if t.info.Types[v].IsNil() {
			return
		}
		if !printable(typ) {
			t.expr(v)
			t.refuse("prints a %s", typeName(typ))
			return
		}
		js := t.text(v)
		t.emit("w.s += $rt.escape(%s);\n", js)

	case "WriteAttr":
		attr, _ := t.constString(x.Args[1])
		v := x.Args[2]
		if s, ok := t.constString(v); ok {
			var b strings.Builder
			if err := goxrt.WriteAttr(&b, attr, s); err == nil {
				t.html(b.String())
				return
			}
		}
		typ := t.typeOf(v)
		if !printable(typ) {
			t.expr(v)
			t.refuse("prints a %s", typeName(typ))
			return
		}
		js := t.expr(v)
		if b := basic(typ); b.Info()&types.IsBoolean == 0 {
			js = t.text(v)
		}
		t.emit("$rt.attr(w, %s, %s);\n", quote(attr), js)

	case "WriteClassAndStyle":
		class, hasClass := t.constString(x.Args[2])
		style := t.style(x.Args[3])
		if hasClass && style == "null" {
			var b strings.Builder
			_ = goxrt.WriteClassAndStyle(&b, nil, class, nil)
			t.html(b.String())
			return
		}
		js := quote(class)
		if !hasClass {
			switch typ := t.typeOf(x.Args[2]); {
			case t.info.Types[x.Args[2]].IsNil():
				js = `""`
			case !printable(typ):
				t.refuse("prints a %s", typeName(typ))
			default:
				js = t.text(x.Args[2])
			}
		}
		t.emit("$rt.classAndStyle(w, ctx, %s, %s);\n", js, style)

	default:
		t.refuse("calls %s", types.ExprString(x.Fun))
	}
}

// style returns the JavaScript for a style attribute: a style the server has already
// compiled, a choice between two of them, or plain CSS text.
func (t *translator) style(e ast.Expr) string {
	if t.info.Types[e].IsNil() {
		return "null"
	}
	if x := t.typeOf(e); printable(x) {
		return "$rt.css(" + t.text(e) + ")"
	}
	if c, ok := e.(*ast.CallExpr); ok {
		if _, name := t.packageFunc(c.Fun); name == "Ternary" && len(c.Args) == 3 {
			return fmt.Sprintf("(%s ? %s : %s)", t.expr(c.Args[0]), t.style(c.Args[1]), t.style(c.Args[2]))
		}
	}
	if !isStyle(t.typeOf(e)) || !t.fixed(e) {
		return t.refuse("has a style that depends on state")
	}
	src := t.source(e)
	for i, s := range t.styles {
		if s == src {
			return fmt.Sprintf("$styles[%d]", i)
		}
	}
	t.styles = append(t.styles, src)
	return fmt.Sprintf("$styles[%d]", len(t.styles)-1)
}

// fixed reports whether e has the same value for every visitor and every render: it
// names package values and styles with fixed values only, and calls nothing but pkg/styles.
func (t *translator) fixed(e ast.Expr) bool {
	ok := true
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if path, _ := t.packageFunc(x.Fun); strings.HasSuffix(path, "pkg/styles") {
				break
			}
			if sel, isSel := x.Fun.(*ast.SelectorExpr); !isSel || !isStyle(t.typeOf(sel.X)) {
				ok = false
			}
		case *ast.FuncLit:
			ok = false
		case *ast.Ident:
			if _, known := t.local[t.object(x)]; known {
				break
			}
			if v, isVar := t.info.Uses[x].(*types.Var); isVar && !v.IsField() && v.Parent() != nil && v.Parent() != t.pkg.Scope() && v.Pkg() == t.pkg {
				ok = false
			}
		}
		return ok
	})
	return ok
}

// source returns the Go text of a fixed expression. Local styles are written out in
// place of their names, so that the text makes sense outside the component.
func (t *translator) source(e ast.Expr) string {
	names := map[*ast.Ident]string{}
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if src, ok := t.local[t.object(id)]; ok {
				names[id], id.Name = id.Name, "("+src+")"
			}
		}
		return true
	})
	var b strings.Builder // types.ExprString would shorten a literal
	err := printer.Fprint(&b, token.NewFileSet(), e)
	for id, name := range names {
		id.Name = name
	}
	if err != nil {
		return t.refuse("has a style that cannot be printed: %v", err)
	}
	return b.String()
}
