package clientjs_test

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/newoxanamerym/GoVex/internal/vex/clientjs"
	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

// Every character goes through the helpers that change or trim text, and many random
// numbers through the ones that print them.
func TestCharactersAndNumbersMatchGo(t *testing.T) {
	node := findNode(t)
	type floats struct {
		N     float64
		Text  string
		Fixed []string
	}
	var in struct {
		Lower, Upper, Space []string
		Floats              []floats
	}
	for r := rune(0); r <= 0x10ffff; r++ {
		if r >= 0xd800 && r < 0xe000 {
			continue
		}
		s := string(r)
		if l := strings.ToLower(s); l != s {
			in.Lower = append(in.Lower, s, l)
		}
		if u := strings.ToUpper(s); u != s {
			in.Upper = append(in.Upper, s, u)
		}
		if strings.TrimSpace(s) == "" {
			in.Space = append(in.Space, s)
		}
	}
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 50000; i++ {
		var n float64
		switch i % 4 {
		case 0:
			n = math.Float64frombits(rnd.Uint64())
		case 1:
			n = float64(rnd.Intn(4000)-2000) / 8 // Many exact halves
		case 2:
			n = rnd.NormFloat64() * 1000
		case 3:
			n = math.Pow(10, float64(rnd.Intn(30)-8)) * float64(rnd.Intn(9)+1)
		}
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) >= 1e21 {
			continue
		}
		f := floats{N: n, Text: fmt.Sprint(n)}
		for p := 0; p < 10; p++ {
			f.Fixed = append(f.Fixed, fmt.Sprintf("%.*f", p, n))
		}
		in.Floats = append(in.Floats, f)
	}
	runJS(t, node, in, `
let refused = 0; // Letters this Node knows and Go does not, about 150 in Unicode 17
const pairs = (list) => new Map(Array.from({ length: (list || []).length / 2 }, (_, i) => [list[2 * i], list[2 * i + 1]]));
const lower = pairs(go.Lower), upper = pairs(go.Upper), space = new Set(go.Space);
for (let r = 0; r <= 0x10ffff; r++) {
  if (r >= 0xd800 && r < 0xe000) continue;
  const c = String.fromCodePoint(r);
  try {
    same("ToLower", c, $rt.strings.ToLower(c), lower.get(c) ?? c);
    same("ToUpper", c, $rt.strings.ToUpper(c), upper.get(c) ?? c);
  } catch (e) {
    if (!(e instanceof RangeError) || ++refused > 400) throw e;
  }
  same("TrimSpace", c, $rt.strings.TrimSpace(c), space.has(c) ? "" : c);
}
for (const f of go.Floats) {
  same("Sprint", f.N, $rt.float(f.N), f.Text);
  f.Fixed.forEach((want, p) => same("%." + p + "f", f.N, $rt.fixed(f.N, p), want));
}
`)
}

// Every pair of texts goes through the helpers that take text, and every pair of whole
// numbers through the arithmetic. Where Go panics, or the result is past 2^53, the
// JavaScript has to throw.
func TestHelpersMatchGo(t *testing.T) {
	node := findNode(t)
	texts := []string{"", " ", "a", "A", "ab", "a,b,,c", ",", "0", "7", "-3", "+5", "007", " 7", "-0", "3.9", ".5", "5.", ".", "1e3", "1e400", "-1e-7", "9007199254740991",
		"9007199254740992", "Grüße", "ΑΣ", "İ", "ß", "😀", "e\u0301", "\u0085x\u0085", "\ufeffx", "\u00a0x\u2003", "a b  c\td", "<b>&\"'</b>",
		"javascript:alert(1)", "JaVa\tScript:x", "https://a.b/c?d=e&f", "data:image/png;base64,x", "data:text/html,x", "/a:b", "#x:y", "mailto:a@b.c", "TEL:1", "vbscript:x",
		"/a.png 1x, /b.png 2x", "a.png\t1x ,, javascript:x 2x,b.png  3x "}
	const refused = "refused" // What the script writes for a RangeError
	type check struct {
		Name string
		Args []any
		Want any
	}
	var checks []check
	add := func(name string, want any, args ...any) { checks = append(checks, check{name, args, want}) }
	isNil := func(err error) bool { return err == nil }

	for _, s := range texts {
		add("strings.Fields", append([]string{}, strings.Fields(s)...), s)
		add("strings.ToLower", strings.ToLower(s), s)
		add("strings.ToUpper", strings.ToUpper(s), s)
		add("strings.TrimSpace", strings.TrimSpace(s), s)
		add("strings.Repeat", strings.Repeat(s, 3), s, 3)
		add("strings.Repeat", refused, s, -1)
		add("bytes", len(s), s)
		if n, err := strconv.Atoi(s); n > 1<<53-1 {
			add("strconv.Atoi", refused, s)
		} else {
			add("strconv.Atoi", []any{n, isNil(err)}, s)
		}
		if n, err := strconv.ParseFloat(s, 64); !math.IsInf(n, 0) {
			add("strconv.ParseFloat", []any{n, isNil(err)}, s)
		}
		for _, name := range []string{"href", "src", "xlink:href", "action", "formaction", "poster", "data", "cite", "srcset", "SRCSET", "title", "value"} {
			var b strings.Builder
			if err := goxrt.WriteAttr(&b, name, s); err != nil {
				t.Fatal(err)
			}
			add("attr", b.String(), name, s)
		}
		var b strings.Builder
		if err := goxrt.WriteEscaped(&b, s); err != nil {
			t.Fatal(err)
		}
		add("escape", b.String(), s)
		for _, u := range texts {
			add("strings.Contains", strings.Contains(s, u), s, u)
			add("strings.HasPrefix", strings.HasPrefix(s, u), s, u)
			add("strings.HasSuffix", strings.HasSuffix(s, u), s, u)
			add("strings.ReplaceAll", strings.ReplaceAll(s, u, "é"), s, u, "é")
			add("strings.Split", append([]string{}, strings.Split(s, u)...), s, u)
			add("strings.TrimPrefix", strings.TrimPrefix(s, u), s, u)
			add("strings.TrimSuffix", strings.TrimSuffix(s, u), s, u)
			b.Reset()
			if err := goxrt.WriteClassAndStyle(&b, nil, s, u); err != nil {
				t.Fatal(err)
			}
			add("classAndStyle", b.String(), s, u)
		}
	}
	for _, name := range []string{"disabled", "checked", "open", "hidden", "aria-pressed", "draggable", "title"} {
		for _, on := range []bool{true, false} {
			var b strings.Builder
			if err := goxrt.WriteAttr(&b, name, on); err != nil {
				t.Fatal(err)
			}
			add("attr", b.String(), name, on)
		}
	}

	decimals := []float64{0, 0.5, -0.5, 1.5, 2.5, -2.5, 0.49999999999999994, 1e-9, 123.456, -7, 4503599627370497.5, 1e300}
	for _, n := range decimals {
		for name, fn := range map[string]func(float64) float64{"Abs": math.Abs, "Ceil": math.Ceil, "Floor": math.Floor, "Round": math.Round, "Trunc": math.Trunc} {
			add("math."+name, fn(n), n)
		}
		if n >= 0 {
			add("math.Sqrt", math.Sqrt(n), n)
		}
		if math.Abs(n) < 1<<53 {
			add("trunc", int(n), n)
		} else {
			add("trunc", refused, n)
		}
		for _, m := range decimals {
			add("math.Max", math.Max(n, m), n, m)
			add("math.Min", math.Min(n, m), n, m)
		}
	}

	whole := []int{0, 1, -1, 2, 3, -7, 10, 12345, 94906267, 1<<53 - 1, -(1<<53 - 1)}
	for _, a := range whole {
		add("pad", fmt.Sprintf("%05d", a), a, 5)
		for _, b := range whole {
			result := func(n *big.Int) any {
				if n.CmpAbs(big.NewInt(1<<53-1)) > 0 {
					return refused
				}
				return n.Int64()
			}
			x, y := big.NewInt(int64(a)), big.NewInt(int64(b))
			add("+", result(new(big.Int).Add(x, y)), a, b)
			add("-", result(new(big.Int).Sub(x, y)), a, b)
			add("*", result(new(big.Int).Mul(x, y)), a, b)
			if b == 0 {
				add("div", refused, a, b)
				add("mod", refused, a, b)
			} else {
				add("div", a/b, a, b)
				add("mod", a%b, a, b)
			}
		}
	}

	runJS(t, node, checks, `
const call = {
  "+": (a, b) => $rt.int(a + b),
  "-": (a, b) => $rt.int(a - b),
  "*": (a, b) => $rt.int(a * b),
  attr: (name, value) => { const w = { s: "" }; $rt.attr(w, name, value); return w.s; },
  classAndStyle: (cls, style) => { const w = { s: "" }; $rt.classAndStyle(w, null, cls, $rt.css(style)); return w.s; },
  "strconv.Atoi": (s) => { const [n, err] = $rt.strconv.Atoi(s); return [n, err === null]; },
  "strconv.ParseFloat": (s) => { const [n, err] = $rt.strconv.ParseFloat(s); return [n, err === null]; },
};
const show = (v) => JSON.stringify(v, (_, x) => (Object.is(x, -0) ? "-0" : x)); // JSON writes -0 as 0
for (const { Name, Args, Want } of go) {
  const fn = call[Name] ?? Name.split(".").reduce((o, key) => o[key], $rt);
  let got;
  try {
    got = fn(...Args);
  } catch (e) {
    if (!(e instanceof RangeError)) throw e;
    got = "refused";
  }
  same(Name, Args, show(got), show(Want));
}
`)
}

// runJS runs script in Node after runtime.js, with in as the variable go, and fails if
// any call of same(what, input, got, want) got something else.
func runJS(t *testing.T, node string, in any, script string) {
	t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "in.json"), string(data))
	write(t, filepath.Join(dir, "check.js"), clientjs.Runtime+`
const go = JSON.parse(require("fs").readFileSync(process.argv[2], "utf8"));
const bad = [];
const same = (what, input, got, want) => { if (got !== want) bad.push(what + " " + JSON.stringify(input) + ": got " + JSON.stringify(got) + ", want " + JSON.stringify(want)); };
`+script+`
console.log(bad.length + " differences\n" + bad.slice(0, 40).join("\n"));
process.exitCode = bad.length ? 1 : 0;
`)
	if out, err := exec.Command(node, filepath.Join(dir, "check.js"), filepath.Join(dir, "in.json")).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func findNode(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("this test needs Node in CI")
		}
		t.Skip("Node is not installed")
	}
	return node
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
