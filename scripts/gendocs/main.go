// SPDX-License-Identifier: GPL-3.0-only

// Command gendocs renders the bridge's GoDoc API reference as Markdown and HTML.
// It reads source declarations only: no appliance configuration, environment
// credentials, or running services are required.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/doc"
	"go/format"
	"go/parser"
	"go/token"
	"html"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// symbol contains the public signature and its GoDoc comment, not its body.
type symbol struct {
	name, signature, doc string
}

type reference struct {
	pkg     *doc.Package
	dir     string
	symbols []symbol
}

func (r reference) stem() string {
	return strings.ReplaceAll(filepath.ToSlash(r.dir), "/", "-")
}

// load parses a single package and rejects missing exported documentation.
func load(root, dir, module string) (reference, error) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return reference{}, err
	}
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(filepath.Join(root, dir), name)
		if err != nil {
			return reference{}, err
		}
		if !match {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(root, dir, name), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return reference{}, err
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return reference{}, nil
	}
	pkg, err := doc.NewFromFiles(fset, files, module+"/"+filepath.ToSlash(dir))
	if err != nil {
		return reference{}, err
	}
	if strings.TrimSpace(pkg.Doc) == "" {
		return reference{}, fmt.Errorf("%s: missing package documentation", dir)
	}
	r := reference{pkg: pkg, dir: dir}
	add := func(name, comment string, node ast.Node) error {
		if strings.TrimSpace(comment) == "" {
			return fmt.Errorf("%s: missing GoDoc for %s", dir, name)
		}
		var b bytes.Buffer
		if err := format.Node(&b, fset, node); err != nil {
			return err
		}
		r.symbols = append(r.symbols, symbol{name, b.String(), comment})
		return nil
	}
	values := func(list []*doc.Value) error {
		for _, x := range list {
			decl := *x.Decl
			decl.Doc = nil
			if err := add(strings.Join(x.Names, ", "), x.Doc, &decl); err != nil {
				return err
			}
		}
		return nil
	}
	funcs := func(list []*doc.Func, prefix string) error {
		for _, x := range list {
			decl := *x.Decl
			decl.Doc, decl.Body = nil, nil
			if err := add(prefix+x.Name, x.Doc, &decl); err != nil {
				return err
			}
		}
		return nil
	}
	if err := values(pkg.Consts); err != nil {
		return reference{}, err
	}
	if err := values(pkg.Vars); err != nil {
		return reference{}, err
	}
	if err := funcs(pkg.Funcs, ""); err != nil {
		return reference{}, err
	}
	for _, t := range pkg.Types {
		decl := *t.Decl
		decl.Doc = nil
		if err := add(t.Name, t.Doc, &decl); err != nil {
			return reference{}, err
		}
		if err := values(t.Consts); err != nil {
			return reference{}, err
		}
		if err := values(t.Vars); err != nil {
			return reference{}, err
		}
		if err := funcs(t.Funcs, ""); err != nil {
			return reference{}, err
		}
		if err := funcs(t.Methods, t.Name+"."); err != nil {
			return reference{}, err
		}
	}
	sort.Slice(r.symbols, func(i, j int) bool { return r.symbols[i].name < r.symbols[j].name })
	return r, nil
}

// render writes GitHub-flavored Markdown and static HTML from the same
// GoDoc model. HTML signatures and headings are escaped before rendering.
func render(r reference) (string, string) {
	var md, page strings.Builder
	fmt.Fprintf(&md, "# %s\n\nImport path: %s\n\n[All packages](README.md)\n\n", r.dir, r.pkg.ImportPath)
	md.Write(r.pkg.Markdown(r.pkg.Doc))
	fmt.Fprintf(&page, "<p><a href=\"index.html\">All packages</a></p><h1>%s</h1><p><code>%s</code></p>", html.EscapeString(r.dir), html.EscapeString(r.pkg.ImportPath))
	page.Write(r.pkg.HTML(r.pkg.Doc))
	if len(r.symbols) != 0 {
		md.WriteString("\n## Index\n\n")
		page.WriteString("<h2>Index</h2><ul>")
		for _, s := range r.symbols {
			fmt.Fprintf(&md, "- [%s](#%s)\n", s.name, s.name)
			fmt.Fprintf(&page, "<li><a href=\"#%s\">%s</a></li>", html.EscapeString(s.name), html.EscapeString(s.name))
		}
		page.WriteString("</ul>")
	}
	fence := strings.Repeat(string(rune(96)), 3)
	for _, s := range r.symbols {
		fmt.Fprintf(&md, "\n<a name=\"%s\"></a>\n\n## %s\n\n%sgo\n%s\n%s\n\n", s.name, s.name, fence, s.signature, fence)
		md.Write(r.pkg.Markdown(s.doc))
		fmt.Fprintf(&page, "<section><h2 id=\"%s\">%s</h2><pre><code>%s</code></pre>", html.EscapeString(s.name), html.EscapeString(s.name), html.EscapeString(s.signature))
		page.Write(r.pkg.HTML(s.doc))
		page.WriteString("</section>")
	}
	return md.String(), htmlPage(r.dir, page.String())
}

func htmlPage(title, body string) string {
	return "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>" +
		html.EscapeString(title) +
		" | MQTTFryer API</title><style>body{font:16px/1.6 system-ui,sans-serif;max-width:980px;margin:2rem auto;padding:0 1rem;color:#24292f;background:#fff}a{color:#0969da}pre{overflow:auto;background:#f6f8fa;padding:1rem;border-radius:6px}code{font:0.9em monospace}section{border-top:1px solid #d0d7de;margin-top:2rem}h1,h2{line-height:1.3}@media(prefers-color-scheme:dark){body{color:#e6edf3;background:#0d1117}a{color:#58a6ff}pre{background:#161b22}section{border-color:#30363d}}</style></head><body>" +
		body + "</body></html>\n"
}

func generate(root, out string) error {
	moduleFile, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return err
	}
	fields := strings.Fields(string(moduleFile))
	if len(fields) < 2 || fields[0] != "module" {
		return fmt.Errorf("go.mod is missing its module directive")
	}
	module := fields[1]
	var dirs []string
	for _, base := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, base), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				dirs = append(dirs, rel)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	sort.Strings(dirs)
	if err := os.MkdirAll(out, 0755); err != nil {
		return err
	}
	write := func(name, body string) error {
		return os.WriteFile(filepath.Join(out, name), []byte(body), 0644)
	}
	var md, page strings.Builder
	md.WriteString("# MQTTFryer API reference\n\nGenerated automatically from GoDoc comments in the application source. Internal packages are not a public compatibility contract.\n\n")
	page.WriteString("<h1>MQTTFryer API reference</h1><p>Generated automatically from GoDoc comments in the application source. Internal packages are not a public compatibility contract.</p><ul>")
	count := 0
	for _, dir := range dirs {
		r, err := load(root, dir, module)
		if err != nil {
			return err
		}
		if r.pkg == nil {
			continue
		}
		m, h := render(r)
		if err := write(r.stem()+".md", m); err != nil {
			return err
		}
		if err := write(r.stem()+".html", h); err != nil {
			return err
		}
		fmt.Fprintf(&md, "- [%s](%s.md) — %s\n", filepath.ToSlash(dir), r.stem(), r.pkg.Synopsis(r.pkg.Doc))
		fmt.Fprintf(&page, "<li><a href=\"%s.html\">%s</a> — %s</li>", r.stem(), html.EscapeString(filepath.ToSlash(dir)), html.EscapeString(r.pkg.Synopsis(r.pkg.Doc)))
		count++
	}
	if count == 0 {
		return fmt.Errorf("no application packages found")
	}
	page.WriteString("</ul>")
	if err := write("README.md", md.String()); err != nil {
		return err
	}
	return write("index.html", htmlPage("MQTTFryer API reference", page.String()))
}

func main() {
	root := flag.String("root", ".", "repository root")
	out := flag.String("out", "docs/generated", "output directory")
	flag.Parse()
	if err := generate(*root, *out); err != nil {
		log.Fatal(err)
	}
}
