package main

import (
	"bytes"
	"encoding/base64"
	"flag"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"golang.design/x/clipboard"
)

// target represents a file system location to process.
type target struct {
	absPath     string
	displayBase string
	modulePath  string
	isDir       bool
}

// main is the entry point of the application.
// It parses command-line flags, processes directories or git repositories,
// and generates godoc-style markdown documentation for all Go packages found.
func main() {
	outputFilePtr := flag.String("o", "", "Output directory for generated markdown files")
	stdoutPtr := flag.Bool("s", false, "Output to stdout instead of clipboard")
	gitRepoPtr := flag.String("g", "", "Git repository URL to clone and process (shallow clone)")
	termCopyPtr := flag.Bool("t", false, "Use terminal-aware clipboard (OSC 52, kitty), ideal for SSH")
	excludePtr := flag.String("x", "", "Comma-separated list of package path patterns to exclude (e.g., 'internal/,cmd/test')")

	flag.Usage = func() {
		progName := filepath.Base(os.Args[0])
		fmt.Fprintf(os.Stderr, "Usage: %s [options] <path1> [path2 ...]\n", progName)
		fmt.Fprintf(os.Stderr, "Generates godoc-style markdown documentation for Go packages.\n")
		fmt.Fprintf(os.Stderr, "\nArguments:\n")
		fmt.Fprintf(os.Stderr, "  <path1> [path2 ...]  Paths to Go packages (directories containing .go files)\n")
		fmt.Fprintf(os.Stderr, "\nOptions:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nExamples:\n")
		fmt.Fprintf(os.Stderr, "  %s ./...\n", progName)
		fmt.Fprintf(os.Stderr, "  %s -g https://github.com/user/repo\n", progName)
		fmt.Fprintf(os.Stderr, "  %s -o ./docs internal/ cmd/\n", progName)
		fmt.Fprintf(os.Stderr, "  %s -x internal/,test/ ./...\n", progName)
	}

	flag.Parse()

	if *stdoutPtr && *outputFilePtr != "" {
		fmt.Fprintf(os.Stderr, "Error: -s (stdout) and -o (output dir) options are mutually exclusive.\n\n")
		flag.Usage()
		os.Exit(1)
	}

	var excludePatterns []string
	if *excludePtr != "" {
		patterns := strings.Split(*excludePtr, ",")
		for _, p := range patterns {
			trimmed := strings.TrimSpace(p)
			if trimmed != "" {
				excludePatterns = append(excludePatterns, trimmed)
			}
		}
	}

	argPaths := flag.Args()

	if len(argPaths) == 0 && *gitRepoPtr == "" {
		flag.Usage()
		os.Exit(1)
	}

	var targetsToProcess []target

	if *gitRepoPtr != "" {
		if _, err := exec.LookPath("git"); err != nil {
			log.Fatal("Error: 'git' command not found in PATH. Required for -g flag.")
		}

		tempDir, err := os.MkdirTemp("", "godocrepo-git-*")
		if err != nil {
			log.Fatalf("Error creating temporary directory: %v", err)
		}
		defer func() {
			fmt.Fprintf(os.Stderr, "Cleaning up temp directory: %s\n", tempDir)
			os.RemoveAll(tempDir)
		}()

		repoURL := *gitRepoPtr
		fmt.Fprintf(os.Stderr, "Cloning %s into temporary directory...\n", repoURL)

		cmd := exec.Command("git", "clone", "--depth", "1", repoURL, tempDir)
		cmd.Stderr = os.Stderr
		cmd.Stdout = os.Stderr
		if err := cmd.Run(); err != nil {
			log.Fatalf("Error cloning repository: %v", err)
		}

		modulePath := extractModulePath(repoURL)
		goModPath := filepath.Join(tempDir, "go.mod")
		if data, err := os.ReadFile(goModPath); err == nil {
			modulePath = parseGoModModule(string(data))
		}

		repoName := getRepoName(repoURL)
		targetsToProcess = append(targetsToProcess, target{
			absPath:     tempDir,
			displayBase: repoName,
			modulePath:  modulePath,
			isDir:       true,
		})
	}

	for _, argPath := range argPaths {
		if strings.HasSuffix(argPath, "...") {
			basePath := strings.TrimSuffix(argPath, "...")
			basePath = strings.TrimSuffix(basePath, string(filepath.Separator))
			if basePath == "" {
				basePath = "."
			}

			absBase, err := filepath.Abs(basePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error getting absolute path for %s: %v\n", basePath, err)
				continue
			}

			info, err := os.Stat(absBase)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error stating path %s: %v\n", basePath, err)
				continue
			}

			if !info.IsDir() {
				fmt.Fprintf(os.Stderr, "Path %s is not a directory\n", basePath)
				continue
			}

			var displayBase string
			if filepath.IsAbs(basePath) {
				displayBase = filepath.Clean(basePath)
			} else {
				displayBase = basePath
			}

			modulePath := findModulePath(absBase)
			targetsToProcess = append(targetsToProcess, target{
				absPath:     absBase,
				displayBase: displayBase,
				modulePath:  modulePath,
				isDir:       true,
			})
			continue
		}

		absPath, err := filepath.Abs(argPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting absolute path for %s: %v\n", argPath, err)
			continue
		}

		info, err := os.Stat(absPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error stating path %s: %v\n", argPath, err)
			continue
		}

		var displayBase string
		if filepath.IsAbs(argPath) {
			displayBase = filepath.Clean(argPath)
		} else {
			displayBase = argPath
		}

		var modulePath string
		if info.IsDir() {
			modulePath = findModulePath(absPath)
		}

		targetsToProcess = append(targetsToProcess, target{
			absPath:     absPath,
			displayBase: displayBase,
			modulePath:  modulePath,
			isDir:       info.IsDir(),
		})
	}

	var outputDir string
	if *outputFilePtr != "" {
		outputDir = *outputFilePtr
		if err := os.MkdirAll(outputDir, 0755); err != nil {
			log.Fatalf("Error creating output directory: %v", err)
		}
	}

	var packages []packageDoc

	for _, t := range targetsToProcess {
		found := findGoPackages(t.absPath, t.displayBase, t.modulePath, excludePatterns)
		packages = append(packages, found...)
	}

	if len(packages) == 0 {
		fmt.Fprintln(os.Stderr, "No Go packages found.")
		os.Exit(0)
	}

	var outputBuilder strings.Builder
	for _, pkg := range packages {
		markdown := generateMarkdown(pkg)
		if markdown == "" {
			continue
		}

		if *stdoutPtr {
			fmt.Print(markdown)
			fmt.Println("---")
		} else if outputDir != "" {
			filename := pkg.Name + ".md"
			if pkg.ImportPath != "" && pkg.ImportPath != "." {
				filename = strings.ReplaceAll(pkg.ImportPath, "/", "_") + ".md"
			} else if pkg.Name == "main" {
				filename = "main.md"
			}

			outPath := filepath.Join(outputDir, filename)
			if err := os.WriteFile(outPath, []byte(markdown), 0644); err != nil {
				fmt.Fprintf(os.Stderr, "Error writing %s: %v\n", outPath, err)
			} else {
				fmt.Fprintf(os.Stderr, "Generated: %s\n", outPath)
			}
		} else {
			if outputBuilder.Len() > 0 {
				outputBuilder.WriteString("\n---\n")
			}
			outputBuilder.WriteString(markdown)
		}
	}

	if !*stdoutPtr && outputDir == "" {
		finalOutput := outputBuilder.String()
		if strings.TrimSpace(finalOutput) == "" {
			fmt.Fprintln(os.Stderr, "No content to copy.")
			os.Exit(0)
		}
		copyToClipboard(finalOutput, *termCopyPtr)
	}
}

// copyToClipboard handles the logic of copying text to the system clipboard.
// Implements multiple fallback strategies: terminal-aware clipboard via OSC 52,
// kitty-specific clipboard, and system clipboard tools (wl-copy, xclip, xsel).
func copyToClipboard(content string, useTermAware bool) {
	if strings.TrimSpace(content) == "" {
		fmt.Fprintln(os.Stderr, "No content to copy to clipboard.")
		return
	}

	if useTermAware {
		term := os.Getenv("TERM")
		if strings.Contains(term, "kitty") || strings.Contains(term, "xterm") || os.Getenv("TMUX") != "" {
			fmt.Fprintln(os.Stderr, "Attempting clipboard copy via OSC 52 escape code...")
			encodedContent := base64.StdEncoding.EncodeToString([]byte(content))
			if os.Getenv("TMUX") != "" {
				fmt.Printf("\x1bPtmux;\x1b\x1b]52;c;%s\x07\x1b\\", encodedContent)
			} else {
				fmt.Printf("\x1b]52;c;%s\x07", encodedContent)
			}
			fmt.Fprintln(os.Stderr, "Content sent to terminal for clipboard (OSC 52).")
			return
		}
	}

	if os.Getenv("KITTY_WINDOW_ID") != "" {
		kittyPath, err := exec.LookPath("kitty")
		if err == nil {
			fmt.Fprintln(os.Stderr, "Attempting clipboard copy via `kitty +kitten clipboard`...")
			cmd := exec.Command(kittyPath, "+kitten", "clipboard")
			cmd.Stdin = strings.NewReader(content)
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err == nil {
				fmt.Fprintln(os.Stderr, "Content copied to clipboard via `kitty +kitten clipboard`.")
				return
			}
		}
	}

	tools := []string{"wl-copy", "xclip -selection clipboard", "xsel --clipboard"}
	for _, tool := range tools {
		parts := strings.Fields(tool)
		path, err := exec.LookPath(parts[0])
		if err != nil {
			continue
		}

		fmt.Fprintf(os.Stderr, "Attempting clipboard copy via `%s`...\n", tool)
		cmd := exec.Command(path, parts[1:]...)
		cmd.Stdin = strings.NewReader(content)
		cmd.Stderr = os.Stderr

		if err := cmd.Run(); err == nil {
			fmt.Fprintf(os.Stderr, "Content copied to clipboard via `%s`.\n", tool)
			return
		}
	}

	fmt.Fprintln(os.Stderr, "Falling back to default clipboard library (may not work over SSH)...")
	if err := clipboard.Init(); err != nil {
		log.Fatalf("Failed to initialize clipboard library: %v\nPlease install xclip/xsel or wl-clipboard, or use -t.", err)
	}
	clipboard.Write(clipboard.FmtText, []byte(content))
	fmt.Fprintln(os.Stderr, "Content copied to clipboard!")
}

// getRepoName extracts a readable repository name from a git URL.
func getRepoName(url string) string {
	parts := strings.Split(strings.TrimRight(url, "/"), "/")
	if len(parts) == 0 {
		return "repo"
	}
	name := parts[len(parts)-1]
	name = strings.TrimSuffix(name, ".git")
	if name == "" {
		return "repo"
	}
	return name
}

// extractModulePath extracts the module path from a git URL.
// e.g., "https://github.com/user/repo" -> "github.com/user/repo"
func extractModulePath(url string) string {
	url = strings.TrimRight(url, "/")
	url = strings.TrimSuffix(url, ".git")
	url = strings.TrimPrefix(url, "https://")
	url = strings.TrimPrefix(url, "http://")
	url = strings.TrimPrefix(url, "git@")
	url = strings.Replace(url, ":", "/", 1)
	return url
}

// parseGoModModule extracts the module path from go.mod content.
func parseGoModModule(content string) string {
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

// findModulePath reads go.mod to find the module path for a directory.
func findModulePath(dir string) string {
	goModPath := filepath.Join(dir, "go.mod")
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return ""
	}
	return parseGoModModule(string(data))
}

// isExported returns true if the name starts with an uppercase letter.
func isExported(name string) bool {
	if len(name) == 0 {
		return false
	}
	return unicode.IsUpper(rune(name[0]))
}

// packageDoc represents the documentation for a Go package.
type packageDoc struct {
	Name       string
	ImportPath string
	Doc        string
	Types      []typeDoc
	Funcs      []funcDoc
	Vars       []varDoc
	Consts     []constDoc
}

// typeDoc represents the documentation for a type declaration.
type typeDoc struct {
	Name     string
	Doc      string
	Type     string
	Methods  []funcDoc
	IsStruct bool
}

// funcDoc represents the documentation for a function or method.
type funcDoc struct {
	Name string
	Doc  string
	Sig  string
}

// varDoc represents the documentation for a variable declaration.
type varDoc struct {
	Name string
	Doc  string
	Sig  string
}

// constDoc represents the documentation for a constant declaration.
type constDoc struct {
	Name string
	Doc  string
	Sig  string
}

// findGoPackages walks a directory tree and returns documentation for all Go packages found.
// It skips hidden directories and directories without .go files.
func findGoPackages(absPath string, displayBase string, modulePath string, excludePatterns []string) []packageDoc {
	var packages []packageDoc

	filepath.WalkDir(absPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}

		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}

			if hasGoFiles(path) {
				pkg := parsePackage(path, displayBase, absPath, modulePath)
				if pkg != nil {
					if isExcluded(pkg.ImportPath, excludePatterns) {
						fmt.Fprintf(os.Stderr, "Skipping excluded package: %s\n", pkg.ImportPath)
					} else {
						packages = append(packages, *pkg)
					}
				}
			}
			return nil
		}
		return nil
	})

	return packages
}

// isExcluded checks if an import path matches any of the exclude patterns.
func isExcluded(importPath string, excludePatterns []string) bool {
	if len(excludePatterns) == 0 {
		return false
	}
	importPath = filepath.ToSlash(importPath)
	for _, pattern := range excludePatterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		pattern = filepath.ToSlash(pattern)
		pattern = strings.TrimSuffix(pattern, "/")

		if strings.HasSuffix(importPath, "/"+pattern) {
			return true
		}
		if strings.HasPrefix(importPath, pattern+"/") {
			return true
		}
		if importPath == pattern {
			return true
		}
	}
	return false
}

// hasGoFiles returns true if a directory contains at least one non-test Go file.
func hasGoFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			return true
		}
	}
	return false
}

// parsePackage parses a Go package directory and extracts its documentation.
// It uses go/doc to extract comments and declarations for types, functions, variables, and constants.
func parsePackage(dir string, displayBase string, rootPath string, modulePath string) *packageDoc {
	fset := token.NewFileSet()

	pkgs, err := parser.ParseDir(fset, dir, func(info os.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go")
	}, parser.ParseComments)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing package in %s: %v\n", dir, err)
		return nil
	}

	if len(pkgs) == 0 {
		return nil
	}

	var astPkg *ast.Package
	for _, p := range pkgs {
		astPkg = p
		break
	}

	pkgDoc := doc.New(astPkg, "", doc.PreserveAST)

	relPath, _ := filepath.Rel(rootPath, dir)
	if relPath == "." {
		relPath = ""
	}

	var importPath string
	if modulePath != "" {
		if relPath != "" {
			importPath = modulePath + "/" + filepath.ToSlash(relPath)
		} else {
			importPath = modulePath
		}
	} else {
		if relPath != "" {
			importPath = filepath.Join(displayBase, relPath)
		} else {
			importPath = displayBase
		}
		importPath = filepath.ToSlash(importPath)
	}

	result := &packageDoc{
		Name:       pkgDoc.Name,
		ImportPath: importPath,
		Doc:        pkgDoc.Doc,
	}

	typeMethods := make(map[string][]funcDoc)

	for _, t := range pkgDoc.Types {
		if !isExported(t.Name) {
			continue
		}
		typeStr := formatTypeDecl(t)
		td := typeDoc{
			Name:     t.Name,
			Doc:      t.Doc,
			Type:     typeStr,
			IsStruct: isStruct(t),
		}

		for _, m := range t.Methods {
			if !isExported(m.Name) {
				continue
			}
			method := funcDoc{
				Name: m.Name,
				Doc:  m.Doc,
				Sig:  formatFuncDecl(m),
			}
			td.Methods = append(td.Methods, method)
			typeMethods[t.Name] = append(typeMethods[t.Name], method)
		}

		for _, m := range t.Funcs {
			if !isExported(m.Name) {
				continue
			}
			method := funcDoc{
				Name: m.Name,
				Doc:  m.Doc,
				Sig:  formatFuncDecl(m),
			}
			td.Methods = append(td.Methods, method)
		}

		result.Types = append(result.Types, td)
	}

	for _, f := range pkgDoc.Funcs {
		if !isExported(f.Name) {
			continue
		}
		if _, ok := typeMethods[f.Name]; !ok {
			fd := funcDoc{
				Name: f.Name,
				Doc:  f.Doc,
				Sig:  formatFuncDecl(f),
			}
			result.Funcs = append(result.Funcs, fd)
		}
	}

	for _, v := range pkgDoc.Vars {
		exported := false
		for _, n := range v.Names {
			if isExported(n) {
				exported = true
				break
			}
		}
		if !exported {
			continue
		}
		vd := varDoc{
			Name: strings.Join(v.Names, ", "),
			Doc:  v.Doc,
			Sig:  formatValueSpec(v),
		}
		result.Vars = append(result.Vars, vd)
	}

	for _, c := range pkgDoc.Consts {
		exported := false
		for _, n := range c.Names {
			if isExported(n) {
				exported = true
				break
			}
		}
		if !exported {
			continue
		}
		cd := constDoc{
			Name: strings.Join(c.Names, ", "),
			Doc:  c.Doc,
			Sig:  formatValueSpec(c),
		}
		result.Consts = append(result.Consts, cd)
	}

	return result
}

// formatTypeDecl returns the string representation of a type declaration without comments.
// For structs with no exported fields, returns "type Name struct {}".
// For structs, preserves field comments.
func formatTypeDecl(t *doc.Type) string {
	if len(t.Decl.Specs) == 0 {
		return ""
	}
	decl := t.Decl
	spec, ok := decl.Specs[0].(*ast.TypeSpec)
	if !ok {
		return ""
	}

	if structType, isStruct := spec.Type.(*ast.StructType); isStruct {
		if !hasExportedFields(structType) {
			return fmt.Sprintf("type %s struct {}", spec.Name.Name)
		}
		return formatStructType(spec.Name.Name, structType)
	}

	noComments := &ast.GenDecl{
		Tok:    decl.Tok,
		Lparen: decl.Lparen,
		Specs:  decl.Specs,
		Rparen: decl.Rparen,
	}
	var buf bytes.Buffer
	fset := token.NewFileSet()
	printer.Fprint(&buf, fset, noComments)
	return strings.TrimSpace(buf.String())
}

// formatStructType formats a struct type with field comments preserved.
func formatStructType(name string, s *ast.StructType) string {
	var buf bytes.Buffer
	buf.WriteString(fmt.Sprintf("type %s struct {\n", name))

	if s.Fields != nil {
		for _, f := range s.Fields.List {
			if len(f.Names) == 0 {
				continue
			}
			exported := false
			for _, n := range f.Names {
				if isExported(n.Name) {
					exported = true
					break
				}
			}
			if !exported {
				continue
			}

			if f.Doc != nil && len(f.Doc.List) > 0 {
				for _, c := range f.Doc.List {
					line := c.Text
					line = strings.TrimPrefix(line, "//")
					line = strings.TrimPrefix(line, "/*")
					line = strings.TrimSuffix(line, "*/")
					line = strings.TrimSpace(line)
					if line != "" {
						fmt.Fprintf(&buf, "\t%s\n", line)
					}
				}
			}

			if f.Comment != nil && len(f.Comment.List) > 0 {
				for _, c := range f.Comment.List {
					line := c.Text
					line = strings.TrimPrefix(line, "//")
					line = strings.TrimPrefix(line, "/*")
					line = strings.TrimSuffix(line, "*/")
					line = strings.TrimSpace(line)
					if line != "" {
						fmt.Fprintf(&buf, "\t%s\n", line)
					}
				}
			}

			fmt.Fprintf(&buf, "\t%s\t", f.Names[0].Name)
			var typeBuf bytes.Buffer
			printer.Fprint(&typeBuf, token.NewFileSet(), f.Type)
			buf.WriteString(strings.TrimSpace(typeBuf.String()))

			if f.Tag != nil {
				fmt.Fprintf(&buf, "\t%s", f.Tag.Value)
			}
			buf.WriteString("\n")
		}
	}

	buf.WriteString("}")
	return buf.String()
}

// hasExportedFields returns true if the struct has at least one exported field.
func hasExportedFields(s *ast.StructType) bool {
	if s.Fields == nil || len(s.Fields.List) == 0 {
		return false
	}
	for _, f := range s.Fields.List {
		for _, n := range f.Names {
			if isExported(n.Name) {
				return true
			}
		}
	}
	return false
}

// isStruct returns true if the type declaration is a struct.
func isStruct(t *doc.Type) bool {
	if len(t.Decl.Specs) > 0 {
		if spec, ok := t.Decl.Specs[0].(*ast.TypeSpec); ok {
			_, isStruct := spec.Type.(*ast.StructType)
			return isStruct
		}
	}
	return false
}

// formatFuncDecl returns the signature of a function declaration without the body.
func formatFuncDecl(f *doc.Func) string {
	if f.Decl == nil {
		return ""
	}
	var buf bytes.Buffer
	fset := token.NewFileSet()
	decl := f.Decl
	sigOnly := &ast.FuncDecl{
		Recv: decl.Recv,
		Name: decl.Name,
		Type: decl.Type,
	}
	printer.Fprint(&buf, fset, sigOnly)
	return strings.TrimSpace(buf.String())
}

// formatValueSpec returns the string representation of a value (var/const) declaration without comments.
func formatValueSpec(v *doc.Value) string {
	if len(v.Decl.Specs) == 0 {
		return ""
	}
	decl := v.Decl
	noComments := &ast.GenDecl{
		Tok:    decl.Tok,
		Lparen: decl.Lparen,
		Specs:  decl.Specs,
		Rparen: decl.Rparen,
	}
	var buf bytes.Buffer
	fset := token.NewFileSet()
	printer.Fprint(&buf, fset, noComments)
	return strings.TrimSpace(buf.String())
}

// generateMarkdown generates a markdown representation of a package's documentation.
// Returns empty string if the package has no exported content.
func generateMarkdown(pkg packageDoc) string {
	if pkg.Doc == "" && len(pkg.Consts) == 0 && len(pkg.Vars) == 0 && len(pkg.Types) == 0 && len(pkg.Funcs) == 0 {
		return ""
	}

	var buf bytes.Buffer

	if pkg.ImportPath != "" {
		fmt.Fprintf(&buf, "# Package %s in %s\n\n", pkg.Name, pkg.ImportPath)
	} else {
		fmt.Fprintf(&buf, "# Package %s\n\n", pkg.Name)
	}

	if pkg.Doc != "" {
		fmt.Fprintf(&buf, "%s\n", cleanDoc(pkg.Doc))
	}

	if len(pkg.Consts) > 0 {
		for _, c := range pkg.Consts {
			if c.Doc != "" {
				fmt.Fprintf(&buf, "%s\n", cleanDoc(c.Doc))
			}
			fmt.Fprintf(&buf, "%s\n\n", c.Sig)
		}
	}

	if len(pkg.Vars) > 0 {
		for _, v := range pkg.Vars {
			if v.Doc != "" {
				fmt.Fprintf(&buf, "%s\n", cleanDoc(v.Doc))
			}
			fmt.Fprintf(&buf, "%s\n\n", v.Sig)
		}
	}

	if len(pkg.Types) > 0 {
		for _, t := range pkg.Types {
			if t.Doc != "" {
				fmt.Fprintf(&buf, "%s\n", cleanDoc(t.Doc))
			}
			fmt.Fprintf(&buf, "%s\n", t.Type)

			if len(t.Methods) > 0 {
				for _, m := range t.Methods {
					if m.Doc != "" {
						fmt.Fprintf(&buf, "%s\n", cleanDoc(m.Doc))
					}
					fmt.Fprintf(&buf, "%s\n", m.Sig)
				}
			}
			fmt.Fprintln(&buf)
		}
	}

	if len(pkg.Funcs) > 0 {
		for _, f := range pkg.Funcs {
			if f.Doc != "" {
				fmt.Fprintf(&buf, "%s\n", cleanDoc(f.Doc))
			}
			fmt.Fprintf(&buf, "%s\n\n", f.Sig)
		}
	}

	return buf.String()
}

// cleanDoc normalizes a doc comment by joining multiline sentences into single lines.
// It replaces multiple whitespace characters (including newlines) with single spaces.
func cleanDoc(doc string) string {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return ""
	}

	var result strings.Builder
	inSpace := true

	for _, r := range doc {
		if r == '\n' || r == '\r' || r == '\t' {
			if !inSpace {
				result.WriteByte(' ')
				inSpace = true
			}
		} else if r == ' ' {
			if !inSpace {
				result.WriteByte(' ')
				inSpace = true
			}
		} else {
			result.WriteRune(r)
			inSpace = false
		}
	}

	return strings.TrimSpace(result.String())
}
