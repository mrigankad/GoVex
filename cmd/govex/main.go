package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/newoxanamerym/GoVex/internal/cli"
	"github.com/newoxanamerym/GoVex/internal/lsp"
	"github.com/newoxanamerym/GoVex/internal/modfile"
	"github.com/newoxanamerym/GoVex/internal/parser"
	"github.com/newoxanamerym/GoVex/internal/vex"
)

// Version is set at build time via -ldflags "-X main.Version=...".
var Version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 1
	}

	switch args[0] {
	case "init":
		if err := runInit(args[1:]); err != nil {
			cli.PrintBuildError("Init Error", err)
			return 1
		}

	case "dev":
		dir := "."
		port := 3000
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--port", "-p":
				if i+1 < len(args) {
					if p, err := strconv.Atoi(args[i+1]); err == nil {
						port = p
					}
					i++
				}
			default:
				if dir == "." {
					dir = args[i]
				}
			}
		}
		if err := cli.RunDev(cli.DevOptions{ProjectDir: dir, Port: port}); err != nil {
			fmt.Fprintf(os.Stderr, "govex dev error: %v\n", err)
			return 1
		}

	case "check":
		if err := runCheck(args[1:]); err != nil {
			cli.PrintBuildError("Check Error", err)
			return 1
		}
	case "doctor":
		if err := runDoctor(args[1:]); err != nil {
			cli.PrintBuildError("Doctor Error", err)
			return 1
		}
	case "build":
		dir, outBin, port, clientJS, err := parseBuildArgs(args[1:])
		if err != nil {
			cli.PrintBuildError("Build Error", err)
			return 1
		}
		if err := runBuild(dir, outBin, port, clientJS); err != nil {
			cli.PrintBuildError("Build Error", err)
			return 1
		}

	case "export":
		if err := runExport(args[1:]); err != nil {
			cli.PrintBuildError("Export Error", err)
			return 1
		}

	case "lsp":
		if err := lsp.NewServer(os.Stdin, os.Stdout).Serve(); err != nil {
			fmt.Fprintf(os.Stderr, "govex lsp error: %v\n", err)
			return 1
		}

	case "parse":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: govex parse <file.gox> [--json]")
			return 1
		}
		filePath := args[1]
		asJSON := len(args) > 2 && args[2] == "--json"
		if err := runParse(filePath, asJSON); err != nil {
			fmt.Fprintf(os.Stderr, "govex parse error: %v\n", err)
			return 1
		}
	case "compile":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: govex compile <file.gox> [--out <dir>] [--stdout]")
			return 1
		}
		filePath := args[1]
		outDir := ".gox/gen"
		toStdout := false
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--stdout":
				toStdout = true
			case "--out":
				if i+1 == len(args) || args[i+1] == "--stdout" || args[i+1] == "--out" {
					fmt.Fprintln(os.Stderr, "govex compile: --out requires a directory")
					return 1
				}
				i++
				outDir = args[i]
			}
		}
		if err := runCompile(filePath, outDir, toStdout); err != nil {
			fmt.Fprintf(os.Stderr, "vex compile error: %v\n", err)
			return 1
		}
	case "version", "-v", "--version":
		fmt.Printf("govex %s\n", Version)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		printUsage()
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Println(`GoVex — Fullstack Go-First UI Framework (Compiler: Vex, Files: .gox)

Usage:
  govex init [dir] [--template app|minimal|flow] [--force] Scaffold a new GoVex starter project
  govex dev [dir] [--port 3000]                    Start dev server with live reload & zero-downtime proxy
  govex check [dir]                                Check project sources without building a binary
  govex doctor [dir]                               Diagnose local environment and project setup
  govex build [dir] [-o <binary>] [--port 3000] [--client-js] Compile .gox files with Vex and build a single native binary
  govex export [dir] [--out dist] [--base /subpath] [--force] Export the app's pages as a static site (GitHub Pages, Netlify, ...)
  govex lsp                                        Start the GoVex Language Server (LSP over stdio)
  govex parse <file.gox> [--json]                  Parse a .gox file and inspect its AST & resolved imports
  govex compile <file.gox> [--out <dir>] [--stdout] Compile a .gox file to Go using Vex
  govex version                                    Print the GoVex CLI version`)
}

func runInit(args []string) error {
	dir := "."
	hasDir := false
	tmpl := ""
	force := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--force" || arg == "-f":
			force = true
		case arg == "--template" || arg == "-t":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return fmt.Errorf("usage: govex init [dir] [--template app|minimal|flow] [--force]")
			}
			i++
			tmpl = args[i]
		case strings.HasPrefix(arg, "--template="):
			tmpl = strings.TrimPrefix(arg, "--template=")
			if strings.TrimSpace(tmpl) == "" {
				return fmt.Errorf("usage: govex init [dir] [--template app|minimal|flow] [--force]")
			}
		case strings.HasPrefix(arg, "-t="):
			tmpl = strings.TrimPrefix(arg, "-t=")
			if strings.TrimSpace(tmpl) == "" {
				return fmt.Errorf("usage: govex init [dir] [--template app|minimal|flow] [--force]")
			}
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %q\nusage: govex init [dir] [--template app|minimal|flow] [--force]", arg)
		default:
			if hasDir {
				return fmt.Errorf("unexpected extra argument %q\nusage: govex init [dir] [--template app|minimal|flow] [--force]", arg)
			}
			dir = arg
			hasDir = true
		}
	}

	res, err := cli.InitProject(cli.InitOptions{
		Dir:      dir,
		Template: tmpl,
		Force:    force,
	})
	if err != nil {
		return err
	}

	fmt.Printf("  %s %s %s\n",
		cli.BoldGreen("✓ Initialized"),
		cli.Bold(res.Dir),
		cli.Dim(fmt.Sprintf("(template: %s, module: %s)", res.Template, res.Module)))
	for _, rel := range res.Files {
		fmt.Printf("    %s %s\n", cli.Green("+"), rel)
	}
	fmt.Println()
	if dir != "." {
		fmt.Printf("  Next steps:\n    cd %s\n    govex dev\n", dir)
	} else {
		fmt.Println("  Next steps:\n    govex dev")
	}
	fmt.Println("    govex check\n    govex build")
	return nil
}

func runCheck(args []string) error {
	dir := "."
	if len(args) > 1 || (len(args) == 1 && strings.HasPrefix(args[0], "-")) {
		return fmt.Errorf("usage: govex check [dir]")
	}
	if len(args) == 1 {
		dir = args[0]
	}
	b, err := cli.NewBuilder(dir)
	if err != nil {
		return err
	}
	checked, err := b.Check()
	if err == nil {
		fmt.Printf("Checked %d .gox file(s)\n", checked)
	}
	return err
}

func runDoctor(args []string) error {
	dir := "."
	if len(args) > 1 || (len(args) == 1 && strings.HasPrefix(args[0], "-")) {
		return fmt.Errorf("usage: govex doctor [dir]")
	}
	if len(args) == 1 {
		dir = args[0]
	}
	code := cli.Doctor(dir)
	if code != 0 {
		return fmt.Errorf("doctor checks failed with exit code %d", code)
	}
	return nil
}

const exportUsage = "usage: govex export [dir] [--out dist] [--base /subpath] [--force]"

func runExport(args []string) error {
	opts, err := parseExportArgs(args)
	if err != nil {
		return err
	}
	_, err = cli.Export(opts)
	return err
}

func parseExportArgs(args []string) (cli.ExportOptions, error) {
	opts := cli.ExportOptions{ProjectDir: ".", OutDir: "dist"}
	hasDir := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--out" || arg == "-o" || arg == "--base":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return opts, fmt.Errorf("%s requires a value\n%s", arg, exportUsage)
			}
			i++
			if arg == "--base" {
				opts.BasePath = args[i]
			} else {
				opts.OutDir = args[i]
			}
		case strings.HasPrefix(arg, "--out="):
			opts.OutDir = strings.TrimPrefix(arg, "--out=")
		case strings.HasPrefix(arg, "-o="):
			opts.OutDir = strings.TrimPrefix(arg, "-o=")
		case strings.HasPrefix(arg, "--base="):
			opts.BasePath = strings.TrimPrefix(arg, "--base=")
		case arg == "--force":
			opts.Force = true
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("unknown flag %q\n%s", arg, exportUsage)
		default:
			if hasDir {
				return opts, fmt.Errorf("unexpected extra argument %q\n%s", arg, exportUsage)
			}
			opts.ProjectDir = arg
			hasDir = true
		}
	}
	if strings.TrimSpace(opts.OutDir) == "" {
		return opts, fmt.Errorf("--out requires a directory\n%s", exportUsage)
	}
	return opts, nil
}

func parseBuildArgs(args []string) (dir, outBin string, port int, clientJS bool, err error) {
	dir = "."
	port = 3000
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-o" || arg == "--out":
			if i+1 >= len(args) {
				return "", "", 0, false, fmt.Errorf("%s requires an output binary path", arg)
			}
			i++
			outBin = args[i]
		case arg == "-p" || arg == "--port":
			if i+1 >= len(args) {
				return "", "", 0, false, fmt.Errorf("%s requires a port number (1-65535)", arg)
			}
			i++
			p, convErr := strconv.Atoi(args[i])
			if convErr != nil || p < 1 || p > 65535 {
				return "", "", 0, false, fmt.Errorf("invalid port %q: must be between 1 and 65535", args[i])
			}
			port = p
		case strings.HasPrefix(arg, "--port="):
			raw := strings.TrimPrefix(arg, "--port=")
			p, convErr := strconv.Atoi(raw)
			if convErr != nil || p < 1 || p > 65535 {
				return "", "", 0, false, fmt.Errorf("invalid port %q: must be between 1 and 65535", raw)
			}
			port = p
		case strings.HasPrefix(arg, "-p="):
			raw := strings.TrimPrefix(arg, "-p=")
			p, convErr := strconv.Atoi(raw)
			if convErr != nil || p < 1 || p > 65535 {
				return "", "", 0, false, fmt.Errorf("invalid port %q: must be between 1 and 65535", raw)
			}
			port = p
		case arg == "--client-js":
			clientJS = true
		case strings.HasPrefix(arg, "-"):
			return "", "", 0, false, fmt.Errorf("unknown build flag %q", arg)
		default:
			if dir == "." {
				dir = arg
			}
		}
	}
	return dir, outBin, port, clientJS, nil
}

func runBuild(dir, outBin string, port int, clientJS bool) error {
	b, err := cli.NewBuilder(dir)
	if err != nil {
		return err
	}
	if port > 0 {
		b.DefaultPort = port
	}
	if outBin == "" {
		name := filepath.Base(b.ProjectDir)
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		outBin = filepath.Join("dist", name)
	}
	stats, err := b.Build(outBin, false)
	if err != nil {
		return err
	}
	info, _ := os.Stat(stats.OutputPath)
	sizeMB := float64(0)
	if info != nil {
		sizeMB = float64(info.Size()) / (1024 * 1024)
	}
	fmt.Printf("  %s %s %s\n",
		cli.BoldGreen("✓ Built"),
		cli.Bold(stats.OutputPath),
		cli.Dim(fmt.Sprintf("(%.2f MB) — Vex: %d file(s) in %dms, Go: %dms",
			sizeMB, stats.GoxCompiled, stats.VexTime.Milliseconds(), stats.GoBuildTime.Milliseconds())))
	if clientJS {
		path, pkgs, err := b.ClientJS()
		if err != nil {
			return fmt.Errorf("client JavaScript: %w", err)
		}
		cli.PrintClientJS(os.Stdout, path, pkgs)
	}
	return nil
}

func runCompile(filePath, outDir string, toStdout bool) error {
	opts := buildCompileOptions(filePath)
	if toStdout {
		data, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		out, err := vex.CompileSource(string(data), opts)
		if err != nil {
			return err
		}
		fmt.Print(string(out))
		return nil
	}

	target, err := vex.CompileFile(filePath, outDir, opts)
	if err != nil {
		return err
	}
	fmt.Printf("Vex compiled %s -> %s\n", filePath, target)
	return nil
}

func buildCompileOptions(filePath string) vex.Options {
	absFile, err := filepath.Abs(filePath)
	if err != nil {
		absFile = filePath
	}
	opts := vex.DefaultOptions()
	opts.SourceFile = absFile
	opts.SourceDir = filepath.Dir(absFile)

	if mf := findModFile(opts.SourceDir); mf != nil {
		opts.ModFile = mf
		opts.ProjectDir = mf.RootDir
		opts.UserModule = parseRootModuleName(filepath.Join(mf.RootDir, "go.mod"))
		opts.GenModule = "__gox_internal__"
		if opts.UserModule != "" {
			if _, err := os.Stat(filepath.Join(mf.RootDir, "main.go")); err == nil {
				opts.GenModule = opts.UserModule
			}
		}
	}
	return opts
}

func parseRootModuleName(goModPath string) string {
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return ""
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

func runParse(filePath string, asJSON bool) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}

	astFile, err := parser.Parse(string(data))
	if err != nil {
		return err
	}

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(astFile)
	}

	// Try to locate _mod.gox walking up from filePath
	mf := findModFile(filepath.Dir(filePath))

	fmt.Printf("Module: %s\n", astFile.Module)
	if len(astFile.GoxImports) > 0 {
		fmt.Println("GoX Imports:")
		for _, imp := range astFile.GoxImports {
			resolved := ""
			if mf != nil {
				if p, err := mf.Resolve(imp.From); err == nil {
					resolved = " -> " + p
				} else {
					resolved = " -> (unresolved: " + err.Error() + ")"
				}
			}
			fmt.Printf("  from %q use %v%s\n", imp.From, imp.Items, resolved)
		}
	}
	if len(astFile.GoImports) > 0 {
		fmt.Println("Go Imports:")
		for _, imp := range astFile.GoImports {
			fmt.Printf("  %q\n", imp.Path)
		}
	}
	fmt.Printf("Components (%d):\n", len(astFile.Components))
	for _, c := range astFile.Components {
		fmt.Printf("  - %s (exported=%v, params=%d, states=%d, earlyReturns=%d, @js=%d)\n",
			c.Name, c.Exported, len(c.Params), len(c.States), len(c.EarlyReturns), len(c.JSCalls))
		for _, st := range c.States {
			fmt.Printf("      state %s = %s\n", st.Name, st.Init)
		}
		for _, js := range c.JSCalls {
			fmt.Printf("      @js#%d (return=%v, type=%q, clientOnly=%v, vars=%v): %s\n",
				js.ID, js.HasReturn, js.ReturnType, js.InlineClient, js.InjectedVars, js.Code)
		}
	}
	return nil
}

func findModFile(startDir string) *modfile.ModFile {
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return nil
	}
	for {
		if mf, err := modfile.Load(dir); err == nil {
			return mf
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}
