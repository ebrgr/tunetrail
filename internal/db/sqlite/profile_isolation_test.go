// TestProfileIsolation is the static audit of ISSUE-211. SQLite has no row-level
// security: the isolation between profiles depends on every production query
// filtering by profile_id, and nothing in the database stops a new query from
// forgetting the filter (doc-046 section 4.4). This test reads the consolidated
// schema to learn which tables carry a profile_id column, then scans the SQL
// text written in the production Go sources of internal/db/sqlite, internal and
// engine, and fails when a statement touches one of those tables without naming
// profile_id, unless the statement is registered in profileIsolationExceptions
// with a justification.
//
// Heuristics (documented in backlog/evidencias/issue-211/DESENHO.md):
//   - A statement is filtered when its text contains the profile_id token
//     (WHERE, JOIN ... ON, or a parameter).
//   - The listens references of a statement that flows into the scoped readers
//     (queryContext / queryRowContext in scoped_reads.go) are filtered by the
//     statement-local CTE those methods prepend.
//   - A positional INSERT INTO <table> VALUES(...) whose value count matches
//     the column count binds profile_id as the first value when profile_id is
//     the first column of the table.
//
// This is a development-time visibility test: it does not replace row-level
// security, which SQLite does not provide. It runs inside go test ./... (make
// check), needs no database, no network and no Python.
package sqlite

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// profileAuditRoot is the repository root, relative to this package directory.
const profileAuditRoot = "../../.."

// schemaFile is the consolidated schema the test derives the profile tables from.
const schemaFile = "db/migrations_sqlite/003_consolidated_schema.sql"

// scannedDirs holds the production trees the contract of ISSUE-211 covers.
// internal/db/sqlite is already inside internal; it is listed explicitly to
// keep the contract visible.
var scannedDirs = []string{"internal/db/sqlite", "internal", "engine"}

// ignoredFiles are skipped like the analyzer of backlog/evidencias/db-auditoria
// does: bootstrap and schema layout hold DDL and seed text, not runtime queries.
var ignoredFiles = map[string]bool{
	"internal/db/sqlite/ingest_schema.go":                true,
	"internal/db/sqlite/bootstrap.go":                    true,
	"internal/db/sqlite/profile_isolation_exceptions.go": true,
}

// statementPattern matches the SQL statements this repository writes, the same
// filter the analyzer audit_db_usage.py applies to every literal.
var statementPattern = regexp.MustCompile(`(?is)\b(SELECT|INSERT|UPDATE|DELETE|REPLACE)\b.*\b(FROM|INTO|SET|JOIN)\b`)

// statementKeyword locates statements inside a multi-statement text.
var statementKeyword = regexp.MustCompile(`(?i)\b(SELECT|INSERT|UPDATE|DELETE|REPLACE)\b`)

// tablePattern finds the tables a statement touches. It also matches the
// pseudo-tables the keywords introduce (for example UPDATE of ON CONFLICT DO
// UPDATE SET); those names are simply not in the schema and are ignored.
var tablePattern = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+["` + "`" + `]?(?:main\.)?([a-zA-Z_][a-zA-Z0-9_]*)`)

// profileIDPattern is the filter itself.
var profileIDPattern = regexp.MustCompile(`\bprofile_id\b`)

// mainListensPattern detects references that bypass the scoped listens CTE.
var mainListensPattern = regexp.MustCompile(`(?i)\bmain\.listens\b`)

// positionalInsertPattern matches INSERT INTO t VALUES(...) without a column
// list, including the ON CONFLICT tail.
var positionalInsertPattern = regexp.MustCompile(`(?is)^\s*INSERT\s+(?:OR\s+\w+\s+)?INTO\s+["` + "`" + `]?([a-zA-Z_][a-zA-Z0-9_]*)["` + "`" + `]?\s+VALUES\s*\((.*)\)\s*(?:ON\s+CONFLICT.*)?$`)

// constraintKeywords start table-constraint segments of a CREATE TABLE body;
// schemaColumns skips them so the column list keeps real columns only.
var constraintKeywords = map[string]bool{
	"PRIMARY": true, "UNIQUE": true, "FOREIGN": true, "CHECK": true, "CONSTRAINT": true,
}

// profileTable is a table of the consolidated schema that owns a profile_id column.
type profileTable struct {
	name    string
	columns []string
}

// loadProfileTables parses the consolidated schema and returns every table
// whose CREATE TABLE body declares a profile_id column, keeping the column
// order. The set is derived from the SQL, never duplicated by hand.
func loadProfileTables(t *testing.T) map[string]profileTable {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(profileAuditRoot, schemaFile))
	if err != nil {
		t.Fatalf("read consolidated schema: %v", err)
	}
	// Include authorized additive profile tables without editing the frozen consolidated schema.
	feedbackSchema, err := os.ReadFile(filepath.Join(profileAuditRoot, "db/migrations_sqlite/006_recording_feedback.sql"))
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, feedbackSchema...)
	tables := map[string]profileTable{}
	create := regexp.MustCompile(`(?i)\bCREATE\s+TABLE\b`)
	for i := 0; i < len(raw); {
		loc := create.FindIndex(raw[i:])
		if loc == nil {
			break
		}
		start := i + loc[0]
		rest := raw[start:]
		name, bodyStart := readTableName(rest)
		if name == "" {
			i = start + 1
			continue
		}
		body, ok := readBalanced(rest[bodyStart-1:])
		if !ok {
			i = start + 1
			continue
		}
		columns := schemaColumns(body)
		hasProfileID := slices.Contains(columns, "profile_id")
		if hasProfileID {
			tables[name] = profileTable{name: name, columns: columns}
		}
		// Skip the opening paren, the body and the closing paren.
		i = start + bodyStart + len(body) + 1
	}
	if len(tables) < 20 {
		// The frozen schema (decision-017) has 22 such tables; the threshold
		// only catches a broken parser, not future authorized changes.
		t.Fatalf("profile tables parsed from the schema: %d (expected at least 20, parser regression?)", len(tables))
	}
	t.Logf("profile tables derived from %s: %d", schemaFile, len(tables))
	return tables
}

// readTableName reads the optional IF NOT EXISTS prefix and the table name that
// follow CREATE TABLE; it returns the name and the offset of the opening paren.
// rest starts at the CREATE keyword itself.
func readTableName(rest []byte) (string, int) {
	ident := regexp.MustCompile(`(?s)^\s*CREATE\s+(?:TEMP(?:ORARY)?\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:["` + "`" + `]([^"` + "`" + `]+)["` + "`" + `]|([a-zA-Z_][a-zA-Z0-9_]*))`)
	m := ident.FindSubmatchIndex(rest)
	if m == nil {
		return "", 0
	}
	name := ""
	if m[2] >= 0 {
		name = string(rest[m[2]:m[3]])
	} else if m[4] >= 0 {
		name = string(rest[m[4]:m[5]])
	}
	open := regexp.MustCompile(`(?s)^[\s\S]*?\(`).FindIndex(rest)
	if open == nil {
		return "", 0
	}
	return name, open[1]
}

// readBalanced returns the text inside the first balanced parenthesis pair,
// honoring single quotes, double quotes and backticks.
func readBalanced(s []byte) (string, bool) {
	depth := 0
	var quote byte
	for i := range s {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return string(s[1:i]), true
			}
		}
	}
	return "", false
}

// schemaColumns extracts the leading identifier of every top-level segment of
// a CREATE TABLE body that starts a column, skipping table constraints.
func schemaColumns(body string) []string {
	var columns []string
	for _, part := range splitTopLevel(body, ',') {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		ident := regexp.MustCompile(`^(?:["` + "`" + `]?)([a-zA-Z_][a-zA-Z0-9_]*)(?:["` + "`" + `]?)`).FindStringSubmatch(part)
		if ident == nil || constraintKeywords[strings.ToUpper(ident[1])] {
			continue
		}
		columns = append(columns, ident[1])
	}
	return columns
}

// splitTopLevel splits text on sep only when sep sits outside parentheses and
// quoted strings.
func splitTopLevel(s string, sep rune) []string {
	var parts []string
	depth := 0
	var quote rune
	cur := strings.Builder{}
	for _, r := range s {
		if quote != 0 {
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\'', '"', '`':
			quote = r
			cur.WriteRune(r)
		case '(':
			depth++
			cur.WriteRune(r)
		case ')':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		default:
			if r == sep && depth == 0 {
				parts = append(parts, cur.String())
				cur.Reset()
				continue
			}
			cur.WriteRune(r)
		}
	}
	parts = append(parts, cur.String())
	return parts
}

// normalizeSQL collapses every whitespace run to a single space. The same
// function normalizes exception entries, so both sides compare text only.
func normalizeSQL(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// sqlExpression is one SQL text found in a production file, folded across the
// string concatenations of its expression.
type sqlExpression struct {
	file    string // path relative to the module root
	line    int
	text    string // normalized
	partial bool   // an operand was not a literal, const, local variable or local return
}

// maxVariants bounds the cross product of alternative fragments a single
// expression can resolve to, so pathological switch chains stay cheap.
const maxVariants = 32

// stringResolver folds string expressions to their known texts. It tracks the
// several values a local variable may hold (switch branches), the constants of
// the package and the texts returned by the query-builder functions of the
// same package. Operands that stay unknown resolve to an empty alternative and
// mark the result partial, so statements assembled around runtime fragments
// stay visible instead of being dropped silently.
type stringResolver struct {
	consts     map[string]ast.Expr
	env        map[string][]ast.Expr
	funcReturn map[string][]string
	seen       map[ast.Expr]bool
	partial    *bool
}

func (r *stringResolver) resolveAll(expr ast.Expr) []string {
	if r.seen[expr] {
		return nil
	}
	r.seen[expr] = true
	defer delete(r.seen, expr)
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return nil
		}
		text, err := unquoteString(e.Value)
		if err != nil {
			return nil
		}
		return []string{text}
	case *ast.ParenExpr:
		return r.resolveAll(e.X)
	case *ast.Ident:
		// The outer seen guard already breaks reference cycles, so nested
		// resolutions of the same identifier are safe to attempt here.
		if variants, ok := r.env[e.Name]; ok {
			var out []string
			for _, v := range variants {
				out = appendCapped(out, r.resolveAll(v))
			}
			if len(out) > 0 {
				return out
			}
		}
		if sub, ok := r.consts[e.Name]; ok {
			return r.resolveAll(sub)
		}
		return nil
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil
		}
		left, right := r.resolveAll(e.X), r.resolveAll(e.Y)
		unknown := len(left) == 0 || len(right) == 0
		if len(left) == 0 {
			left = []string{""}
		}
		if len(right) == 0 {
			right = []string{""}
		}
		var out []string
		for _, l := range left {
			for _, rr := range right {
				out = append(out, l+rr)
				if len(out) >= maxVariants {
					return out
				}
			}
		}
		if unknown {
			*r.partial = true
		}
		return out
	case *ast.CallExpr:
		// Query-builder functions of the same package: their returned texts
		// were collected in the first pass.
		if fun, ok := e.Fun.(*ast.Ident); ok {
			if texts, ok := r.funcReturn[fun.Name]; ok {
				return append([]string(nil), texts...)
			}
		}
		return nil
	default:
		return nil
	}
}

// appendCapped appends values while honoring maxVariants.
func appendCapped(dst, src []string) []string {
	for _, s := range src {
		dst = append(dst, s)
		if len(dst) >= maxVariants {
			return dst
		}
	}
	return dst
}

// unquoteString decodes a Go string literal (double quoted or backtick).
func unquoteString(raw string) (string, error) {
	if len(raw) >= 2 && raw[0] == '`' {
		return raw[1 : len(raw)-1], nil
	}
	var out strings.Builder
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			out.WriteByte(raw[i])
			continue
		}
		i++
		switch raw[i] {
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		case '"':
			out.WriteByte('"')
		case '\\':
			out.WriteByte('\\')
		default:
			// Unknown escapes are not used in the scanned strings; keep them raw.
			out.WriteByte('\\')
			out.WriteByte(raw[i])
		}
	}
	return out.String(), nil
}

// candidateParent reports whether an expression is the root of a maximal string
// concatenation chain (its parent is not another + expression).
func candidateParent(parent ast.Node) bool {
	b, ok := parent.(*ast.BinaryExpr)
	return !ok || b.Op != token.ADD
}

// sourceFile keeps the parsed form of one production file.
type sourceFile struct {
	dir  string
	file *ast.File
	fset *token.FileSet
}

// parsePackageFiles parses every production file of one package directory.
func parsePackageFiles(t *testing.T, files []string) []sourceFile {
	t.Helper()
	var out []sourceFile
	for _, rel := range files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(profileAuditRoot, rel), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		out = append(out, sourceFile{dir: rel, file: file, fset: fset})
	}
	return out
}

// packageConstants merges the top-level string constants of a package directory.
func packageConstants(parsed []sourceFile) map[string]ast.Expr {
	consts := map[string]ast.Expr{}
	for _, pf := range parsed {
		ast.Inspect(pf.file, func(n ast.Node) bool {
			gen, ok := n.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				return true
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for idx, name := range vs.Names {
					if idx < len(vs.Values) {
						consts[name.Name] = vs.Values[idx]
					}
				}
			}
			return true
		})
	}
	return consts
}

// collectPackage scans one package directory and returns the SQL expressions of
// its files and the statement fragments that flowed into the scoped readers.
func collectPackage(t *testing.T, files []string) ([]sqlExpression, map[string]bool) {
	t.Helper()
	parsed := parsePackageFiles(t, files)
	consts := packageConstants(parsed)

	// Pass 1: what each function returns as a query text.
	funcReturn := map[string][]string{}
	for _, pf := range parsed {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			env := map[string][]ast.Expr{}
			partial := false
			resolver := &stringResolver{consts: consts, env: env, funcReturn: funcReturn, seen: map[ast.Expr]bool{}, partial: &partial}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if assign, ok := n.(*ast.AssignStmt); ok {
					recordAssignments(env, assign)
				}
				if ret, ok := n.(*ast.ReturnStmt); ok {
					for _, res := range ret.Results {
						for _, text := range resolver.resolveAll(res) {
							funcReturn[fd.Name.Name] = append(funcReturn[fd.Name.Name], text)
						}
					}
				}
				return true
			})
		}
	}

	// Pass 2: candidate expressions and scoped-reader flows. The local
	// environment restarts at every top-level function so a variable of one
	// function never leaks into another; closures still see the enclosing
	// function's locals through the same walk.
	var expressions []sqlExpression
	scoped := map[string]bool{}
	for _, pf := range parsed {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			env := map[string][]ast.Expr{}
			partial := false
			resolver := &stringResolver{consts: consts, env: env, funcReturn: funcReturn, seen: map[ast.Expr]bool{}, partial: &partial}
			var stack []ast.Node
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				var parent ast.Node
				if len(stack) > 0 {
					parent = stack[len(stack)-1]
				}
				stack = append(stack, n)
				if assign, ok := n.(*ast.AssignStmt); ok {
					recordAssignments(env, assign)
					return true
				}
				switch e := n.(type) {
				case *ast.CallExpr:
					// The scoped readers prepend the profile CTE; remember the exact
					// fragments that reach them so listens references count as filtered.
					sel, ok := e.Fun.(*ast.SelectorExpr)
					if ok && (sel.Sel.Name == "queryContext" || sel.Sel.Name == "queryRowContext") && len(e.Args) >= 2 {
						for _, text := range resolver.resolveAll(e.Args[1]) {
							for _, frag := range splitStatements(text) {
								scoped[normalizeSQL(frag)] = true
							}
						}
					}
				case *ast.BasicLit:
					if e.Kind == token.STRING && candidateParent(parent) && !isSkippedParent(parent) {
						partial = false
						recordCandidates(&expressions, pf.dir, pf.fset.Position(e.Pos()).Line, resolver.resolveAll(e), partial)
					}
				case *ast.BinaryExpr:
					if e.Op == token.ADD && candidateParent(parent) && !isSkippedParent(parent) {
						partial = false
						recordCandidates(&expressions, pf.dir, pf.fset.Position(e.Pos()).Line, resolver.resolveAll(e), partial)
					}
				case *ast.Ident:
					// A bare identifier passed to a query call or returned by a
					// builder holds a whole statement built earlier in the function.
					if candidateParent(parent) && identUseParent(parent) {
						partial = false
						recordCandidates(&expressions, pf.dir, pf.fset.Position(e.Pos()).Line, resolver.resolveAll(e), partial)
					}
				}
				return true
			})
		}
	}
	return expressions, scoped
}

// recordAssignments stores the string expressions a statement assigns to local
// variables, accumulating every alternative value.
func recordAssignments(env map[string][]ast.Expr, assign *ast.AssignStmt) {
	switch {
	case len(assign.Lhs) == len(assign.Rhs):
		for i, lhs := range assign.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && (assign.Tok == token.DEFINE || assign.Tok == token.ASSIGN) {
				env[id.Name] = append(env[id.Name], assign.Rhs[i])
			}
		}
	case len(assign.Rhs) == 1:
		// Multi-result call such as query, args := builder(...).
		for _, lhs := range assign.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && (assign.Tok == token.DEFINE || assign.Tok == token.ASSIGN) {
				env[id.Name] = append(env[id.Name], assign.Rhs[0])
			}
		}
	}
}

// isSkippedParent filters constant and variable declarations: those texts are
// fragments or whole constants re-analyzed at their use sites.
func isSkippedParent(parent ast.Node) bool {
	switch parent.(type) {
	case *ast.ValueSpec, *ast.AssignStmt:
		return true
	}
	return false
}

// identUseParent reports whether a bare identifier sits where a query text is
// consumed: a call argument or a return expression.
func identUseParent(parent ast.Node) bool {
	switch parent.(type) {
	case *ast.CallExpr, *ast.ReturnStmt:
		return true
	}
	return false
}

// recordCandidates appends every resolved alternative that looks like SQL.
func recordCandidates(dst *[]sqlExpression, dir string, line int, texts []string, partial bool) {
	for _, text := range texts {
		if text != "" && statementPattern.MatchString(text) {
			*dst = append(*dst, sqlExpression{
				file:    dir,
				line:    line,
				text:    normalizeSQL(text),
				partial: partial,
			})
		}
	}
}

// splitStatements breaks a multi-statement text on top-level semicolons.
func splitStatements(text string) []string {
	var out []string
	for _, part := range splitTopLevel(text, ';') {
		if strings.TrimSpace(part) != "" {
			out = append(out, part)
		}
	}
	return out
}

// violation is one statement that touches a profile table without naming profile_id.
type violation struct {
	file    string
	line    int
	table   string
	stmt    string
	partial bool
}

// isPositionalProfileInsert reports whether the statement is an INSERT without
// a column list into a table whose first column is profile_id, binding exactly
// one value per column: the first value is the profile_id parameter.
func isPositionalProfileInsert(stmt, table string, tables map[string]profileTable) bool {
	m := positionalInsertPattern.FindStringSubmatch(stmt)
	if m == nil || m[1] != table {
		return false
	}
	t, ok := tables[table]
	if !ok || len(t.columns) == 0 || t.columns[0] != "profile_id" {
		return false
	}
	values := splitTopLevel(strings.TrimSpace(m[2]), ',')
	count := 0
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			count++
		}
	}
	return count == len(t.columns)
}

func TestProfileIsolation(t *testing.T) {
	tables := loadProfileTables(t)

	files := productionGoFiles(t)
	if len(files) == 0 {
		t.Fatal("no production Go files found to scan")
	}
	// Process one package directory at a time so constants, builders and
	// scoped-reader flows resolve inside their package.
	byPackage := map[string][]string{}
	for _, rel := range files {
		pkg := filepath.Dir(rel)
		byPackage[pkg] = append(byPackage[pkg], rel)
	}
	var expressions []sqlExpression
	scoped := map[string]map[string]bool{}
	for pkg, pkgFiles := range byPackage {
		exprs, sc := collectPackage(t, pkgFiles)
		expressions = append(expressions, exprs...)
		scoped[pkg] = sc
	}

	violations := map[string]violation{}
	var analyzed int
	for _, expr := range expressions {
		fileScoped := scoped[filepath.Dir(expr.file)]
		for _, frag := range splitStatements(expr.text) {
			norm := normalizeSQL(frag)
			if !statementKeyword.MatchString(norm) {
				continue
			}
			touched := tablePattern.FindAllStringSubmatch(norm, -1)
			if len(touched) == 0 {
				continue
			}
			analyzed++
			mainQualified := mainListensPattern.MatchString(norm)
			for _, m := range touched {
				table := m[1]
				if _, isProfile := tables[table]; !isProfile {
					continue
				}
				if profileIDPattern.MatchString(norm) {
					continue
				}
				if table == "listens" && fileScoped[norm] && !mainQualified {
					// scopedRead wraps the query in a CTE that filters listens by profile.
					continue
				}
				if isPositionalProfileInsert(norm, table, tables) {
					continue
				}
				key := expr.file + "\x00" + table + "\x00" + norm
				if _, dup := violations[key]; !dup {
					violations[key] = violation{
						file:    expr.file,
						line:    expr.line,
						table:   table,
						stmt:    norm,
						partial: expr.partial,
					}
				}
			}
		}
	}
	t.Logf("scanned %d production files, analyzed %d SQL statements, %d unfiltered candidates",
		len(files), analyzed, len(violations))

	// Exceptions must match current statements exactly; stale entries and empty
	// justifications fail the test so the list cannot rot.
	byKey := map[string]profileIsolationException{}
	for _, exc := range profileIsolationExceptions {
		key := exc.file + "\x00" + exc.table + "\x00" + normalizeSQL(exc.stmt)
		if strings.TrimSpace(exc.reason) == "" {
			t.Errorf("profile isolation exception for %s (%s) has an empty justification", exc.table, exc.file)
			continue
		}
		if _, dup := byKey[key]; dup {
			t.Errorf("duplicate profile isolation exception: %s %s %q", exc.file, exc.table, normalizeSQL(exc.stmt))
			continue
		}
		byKey[key] = exc
	}

	var failures []string
	for key, v := range violations {
		if _, ok := byKey[key]; !ok {
			partial := ""
			if v.partial {
				partial = " (statement assembled around runtime fragments; review the surrounding concatenations)"
			}
			failures = append(failures, fmt.Sprintf(
				"%s:%d: statement on %s does not filter by profile_id%s:\n    %s\n"+
					"register it in profileIsolationExceptions with a justification, or add the profile_id filter",
				v.file, v.line, v.table, partial, v.stmt))
		}
	}
	for key, exc := range byKey {
		if _, ok := violations[key]; !ok {
			failures = append(failures, fmt.Sprintf(
				"stale exception in profileIsolationExceptions for %s (%s): no current statement matches %q",
				exc.file, exc.table, normalizeSQL(exc.stmt)))
		}
	}
	sort.Strings(failures)
	if len(failures) > 0 {
		t.Fatalf("profile isolation audit failed with %d problem(s):\n%s", len(failures), strings.Join(failures, "\n\n"))
	}
}

// productionGoFiles lists the non-test Go files under the scanned directories.
func productionGoFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	seen := map[string]bool{}
	for _, dir := range scannedDirs {
		root := filepath.Join(profileAuditRoot, dir)
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(profileAuditRoot, path)
			if err != nil {
				return err
			}
			if ignoredFiles[filepath.ToSlash(rel)] || seen[rel] {
				return nil
			}
			seen[rel] = true
			out = append(out, rel)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	sort.Strings(out)
	return out
}
