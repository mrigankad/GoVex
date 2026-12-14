package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/newoxanamerym/GoVex/internal/vex/clientjs"
)

// ClientJS translates the components of a project that has been built to JavaScript. It
// writes the script to .gox/client.js and returns its path with what became of every
// component. Nothing loads the script yet.
func (b *Builder) ClientJS() (string, []clientjs.Package, error) {
	dir, env := b.ProjectDir, []string(nil)
	if !b.HasCustomMain {
		dir, env = b.WorkDir, append(os.Environ(), "GOWORK=off")
	}
	pkgs, err := clientjs.TranslateDir(dir, b.GenDir, env)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(b.WorkDir, 0o755); err != nil {
		return "", nil, err
	}
	path := filepath.Join(b.WorkDir, "client.js")
	return path, pkgs, os.WriteFile(path, []byte(clientjs.JS(pkgs)), 0o644)
}

// PrintClientJS lists which components can run in the browser and why the others cannot.
func PrintClientJS(w io.Writer, path string, pkgs []clientjs.Package) {
	total, ready, width := 0, 0, 0
	name := func(p clientjs.Package, c clientjs.Component) string {
		return p.Name + "." + c.Name[len("New"):]
	}
	for _, p := range pkgs {
		for _, c := range p.Components {
			total++
			if len(c.Reasons) == 0 {
				ready++
			}
			width = max(width, utf8.RuneCountInString(name(p, c)))
		}
	}
	fmt.Fprintf(w, "\n  %s\n", Bold(fmt.Sprintf("%d of %d components can run in the browser", ready, total)))
	for _, p := range pkgs {
		for _, c := range p.Components {
			if len(c.Reasons) == 0 {
				fmt.Fprintf(w, "  %s %s\n", Green("✓"), name(p, c))
				continue
			}
			label := name(p, c) + strings.Repeat(" ", width-utf8.RuneCountInString(name(p, c)))
			more := ""
			if n := len(c.Reasons) - 1; n > 0 {
				more = Dim(fmt.Sprintf(" (and %d more)", n))
			}
			fmt.Fprintf(w, "  %s %s  %s%s\n", Dim("·"), label, c.Reasons[0], more)
		}
	}
	fmt.Fprintf(w, "  %s\n", Dim(path))
}
