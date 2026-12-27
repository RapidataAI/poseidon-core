package moduletree

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// sqlEdge marks a boundaries.todo line for SQL that names a core table or another module's schema.
const sqlEdge = " -> sql:"

// coreTables are the tables core migrations create.
func coreTables(t *testing.T, root string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "gateway", "internal", "db", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	create := regexp.MustCompile(`(?i)\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?(?:"?public"?\.)?"?(\w+)"?`)
	var out []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range create.FindAllStringSubmatch(string(raw), -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("found no core table in gateway/internal/db/migrations")
	}
	return out
}

// extractStringExpr returns the unquoted string value of a string literal or + concatenation of literals.
func extractStringExpr(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind != token.STRING {
			return "", false
		}
		if s, err := strconv.Unquote(v.Value); err == nil {
			return s, true
		}
		return v.Value, true
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return "", false
		}
		l, lok := extractStringExpr(v.X)
		r, rok := extractStringExpr(v.Y)
		if lok && rok {
			return l + r, true
		}
		return "", false
	}
	return "", false
}

// ExtractGoStringLiterals returns unquoted string literals and constant string concatenations in f,
// excluding import paths and struct tags which are not SQL queries.
func ExtractGoStringLiterals(f *ast.File) []string {
	var texts []string
	fieldTags := map[*ast.BasicLit]bool{}
	walk := func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if _, ok := n.(*ast.ImportSpec); ok {
			return false
		}
		if fld, ok := n.(*ast.Field); ok && fld.Tag != nil {
			fieldTags[fld.Tag] = true
		}
		if be, ok := n.(*ast.BinaryExpr); ok && be.Op == token.ADD {
			if s, ok := extractStringExpr(be); ok {
				texts = append(texts, s)
				return false
			}
		}
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if fieldTags[lit] {
				return false
			}
			if s, err := strconv.Unquote(lit.Value); err == nil {
				texts = append(texts, s)
			} else {
				texts = append(texts, lit.Value)
			}
			return false
		}
		return true
	}
	ast.Inspect(f, walk)
	return texts
}

var sqlCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/|--[^\n]*`)

func stripSQLComments(sql string) string {
	return sqlCommentRe.ReplaceAllString(sql, " ")
}

// moduleSQL is every SQL text in a module directory: .sql files and the unquoted string literals of
// its non-test Go files, generated sqlc code included.
func moduleSQL(t *testing.T, dir string) []string {
	t.Helper()
	var texts []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules"):
			return filepath.SkipDir
		case strings.HasSuffix(p, ".sql"):
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			texts = append(texts, stripSQLComments(string(raw)))
		case strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go"):
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			texts = append(texts, ExtractGoStringLiterals(f)...)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return texts
}

var sqlVerbRe = regexp.MustCompile(
	`(?i)\b(?:select|insert|update|delete|from|join|truncate|alter|create|drop|copy|lock|with|references)\b`,
)

var (
	sqlListItemRe  = `(?:only\s+)?"?\w+"?(?:\."?\w+"?)?(?:\s+(?:as\s+)?"?\w+"?)?\s*,\s*`
	sqlItemIdentRe = regexp.MustCompile(`(?i)^\s*(?:only\s+)?(?:(?:"?(\w+)"?)\.)?"?(\w+)"?`)
	sqlClauseHead  = `from|join|using|into|update|table|truncate(?:\s+table)?|copy|lock(?:\s+table)?|` +
		`create\s+(?:unique\s+)?index\b[^;()]*?\bon|create\s+(?:or\s+replace\s+)?trigger\b[^;()]*?\bon`
	sqlClauseTail     = `\s+(?:if\s+(?:not\s+)?exists\s+)?((?:` + sqlListItemRe + `)*(?:only\s+)?"?\w+"?(?:\."?\w+"?)?)`
	sqlCoreClauseRe   = regexp.MustCompile(`(?i)\b(?:` + sqlClauseHead + `)` + sqlClauseTail)
	sqlSchemaClauseRe = regexp.MustCompile(`(?i)\b(references|` + sqlClauseHead + `)` + sqlClauseTail)
)

func findCoreTableRefs(text string, coreSet map[string]bool, qualified *regexp.Regexp) []string {
	if !sqlVerbRe.MatchString(text) {
		return nil
	}
	var out []string
	for _, cm := range sqlCoreClauseRe.FindAllStringSubmatch(text, -1) {
		for item := range strings.SplitSeq(cm[1], ",") {
			m := sqlItemIdentRe.FindStringSubmatch(item)
			if m == nil {
				continue
			}
			schema, tbl := strings.ToLower(m[1]), strings.ToLower(m[2])
			if (schema == "" || schema == "public") && coreSet[tbl] {
				out = append(out, tbl)
			}
		}
	}
	for _, m := range qualified.FindAllStringSubmatch(text, -1) {
		if m[1] == "" {
			out = append(out, strings.ToLower(m[2]))
		}
	}
	return out
}

func findOtherSchemaRefs(text, ownSchema string, allSchemas map[string]string) [][2]string {
	if len(allSchemas) == 0 || !sqlVerbRe.MatchString(text) {
		return nil
	}
	var out [][2]string
	for _, cm := range sqlSchemaClauseRe.FindAllStringSubmatch(text, -1) {
		for item := range strings.SplitSeq(cm[2], ",") {
			m := sqlItemIdentRe.FindStringSubmatch(item)
			if m == nil || m[1] == "" {
				continue
			}
			s := strings.ToLower(m[1])
			tbl := strings.ToLower(m[2])
			if _, ok := allSchemas[s]; !ok || s == ownSchema {
				continue
			}
			out = append(out, [2]string{s, tbl})
		}
	}
	return out
}

// A module reaching a core table or another module's schema by SQL bypasses its imports, so each
// core-table edge is a listed, shrinking debt; a foreign key into core (REFERENCES) is allowed.
func modulesNameCoreTablesOnlyAsListed(t *testing.T, tr Tree) {
	todo := tr.readTodo(t)
	coreList := coreTables(t, tr.coreRoot(t))
	coreSet := make(map[string]bool, len(coreList))
	for _, tbl := range coreList {
		coreSet[strings.ToLower(tbl)] = true
	}
	tables := strings.Join(coreList, "|")
	qualified := regexp.MustCompile(`(?i)(\breferences\s+)?(?:"public"|\bpublic)\."?(` + tables + `)"?(?:[^\w"]|$)`)
	allSchemas := map[string]string{}
	dirSchema := map[string]string{}
	for _, m := range tr.deployment() {
		man := m.Manifest()
		if man.Migrations != nil {
			allSchemas[man.Schema()] = man.ID
			dirSchema[man.ID] = man.Schema()
		}
	}
	seen := map[string]bool{}
	for _, dir := range tr.moduleDirs(t) {
		pkg := tr.Dir + "/" + dir
		ownSchema := dirSchema[dir]
		if ownSchema == "" {
			ownSchema = strings.ReplaceAll(dir, "-", "_")
		}
		for _, text := range moduleSQL(t, tr.abs(pkg)) {
			for _, table := range findCoreTableRefs(text, coreSet, qualified) {
				edge := pkg + sqlEdge + "public." + strings.ToLower(table)
				if !seen[edge] && !todo[edge] {
					t.Errorf("%s: a module reaches core's %s only through a moduleapi seam (or lists the edge in boundaries.todo)",
						edge, table)
				}
				seen[edge] = true
			}
			for _, pair := range findOtherSchemaRefs(text, ownSchema, allSchemas) {
				s, tbl := pair[0], pair[1]
				edge := pkg + sqlEdge + s + "." + tbl
				if !seen[edge] && !todo[edge] {
					t.Errorf("%s: SQL references another module's schema %q (%s); "+
						"reach it through Services() (or list %s in boundaries.todo)",
						pkg, s, allSchemas[s], edge)
				}
				seen[edge] = true
			}
		}
	}
	for edge := range todo {
		if strings.Contains(edge, sqlEdge) && !seen[edge] {
			t.Errorf("%s/boundaries.todo lists %q, which no longer exists: delete the line", tr.Dir, edge)
		}
	}
}

func (tr Tree) moduleMigrations(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(tr.abs(tr.Dir), "*", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(tr.Root, f)
		out[filepath.ToSlash(rel)] = stripSQLComments(string(raw))
	}
	return out
}

// CheckSingleTransactionMigrations fails on any .up.sql in dir that issues transaction-control or
// non-transactional DDL statements, which would break dirty-migration re-run recovery.
func CheckSingleTransactionMigrations(t *testing.T, root, dir string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, f)
		checkSingleTxSQL(t, filepath.ToSlash(rel), stripSQLComments(string(raw)))
	}
}

var (
	onCommitClause = regexp.MustCompile(`(?i)\bon\s+commit\s+(?:drop|delete\s+rows|preserve\s+rows)\b`)
	outsideTxSQL   = regexp.MustCompile(
		`(?i)\b(concurrently|vacuum|begin\s+(?:transaction|work|isolation\s+level|` +
			`read\s+(?:only|write)|deferrable|not\s+deferrable)|start\s+transaction|` +
			`commit|rollback|abort|end\s+(?:transaction|work)|alter\s+system|` +
			`create\s+(?:database|tablespace)|drop\s+database)\b|(?i)(?:^|;)\s*(?:begin|end)\s*(?:;|$)`,
	)
	doBlockPrefix = regexp.MustCompile(`(?i)\bdo(?:\s+language\s+\w+)?\s*$`)
	doTxControlRe = regexp.MustCompile(`(?i)\b(commit|rollback|abort|start\s+transaction|vacuum|concurrently)\b`)
)

func isDollarTagChar(c byte, first bool) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (!first && c >= '0' && c <= '9')
}

// stripDollarQuoted removes PostgreSQL $tag$...$tag$ bodies (such as PL/pgSQL functions) so their
// internal BEGIN/END keywords are not mistaken for top-level transaction controls; executable DO
// block bodies are returned separately so transaction control inside DO is still rejected.
func stripDollarQuoted(sql string) (stripped string, doBodies []string) {
	var b strings.Builder
	b.Grow(len(sql))
	for i := 0; i < len(sql); {
		if sql[i] == '$' {
			j := i + 1
			for j < len(sql) && isDollarTagChar(sql[j], j == i+1) {
				j++
			}
			if j < len(sql) && sql[j] == '$' {
				tag := sql[i : j+1]
				if end := strings.Index(sql[j+1:], tag); end >= 0 {
					body := sql[j+1 : j+1+end]
					if doBlockPrefix.MatchString(b.String()) {
						doBodies = append(doBodies, body)
					}
					b.WriteByte(' ')
					i = j + 1 + end + len(tag)
					continue
				}
			}
		}
		b.WriteByte(sql[i])
		i++
	}
	return b.String(), doBodies
}

var singleQuotedSQL = regexp.MustCompile(`'(?:''|[^'])*'`)

func checkSingleTxSQL(t *testing.T, file, sql string) {
	t.Helper()
	stripped, doBodies := stripDollarQuoted(sql)
	cleaned := onCommitClause.ReplaceAllString(stripped, "")
	if m := outsideTxSQL.FindString(cleaned); m != "" {
		t.Errorf("%s: %q cannot run inside the file's one transaction; split it into its own release step",
			file, strings.TrimSpace(m))
	}
	for _, body := range doBodies {
		noStrings := singleQuotedSQL.ReplaceAllString(stripSQLComments(body), "''")
		if m := doTxControlRe.FindString(onCommitClause.ReplaceAllString(noStrings, "")); m != "" {
			t.Errorf("%s: DO block contains %q, which cannot run inside the file's one transaction", file, strings.TrimSpace(m))
		}
	}
}

// The host re-runs a file a failed run left dirty, which is safe only for a file that
// ran in one transaction and so left nothing behind.
func moduleMigrationsRunInOneTransaction(t *testing.T, tr Tree) {
	for file, sql := range tr.moduleMigrations(t) {
		checkSingleTxSQL(t, file, sql)
	}
}

func migrationStreamsHaveUniqueVersionsAndLatest(t *testing.T, tr Tree) {
	dirs, err := filepath.Glob(filepath.Join(tr.abs(tr.Dir), "*", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		CheckMigrationStream(t, tr.Root, dir)
	}
}

// CheckMigrationStream fails on two files sharing a version, a version with no .up.sql and a LATEST that
// does not name the newest.
// Two PRs that add the same version both rewrite their stream's LATEST, so git flags the
// second as conflicting; golang-migrate would otherwise refuse the stream at boot.
func CheckMigrationStream(t *testing.T, root, dir string) {
	t.Helper()
	checkMigrationStream(t, root, dir)
}

func checkMigrationStream(t testing.TB, root, dir string) {
	t.Helper()
	file := regexp.MustCompile(`^(\d+)_(.+)\.(up|down)\.sql$`)
	rel, _ := filepath.Rel(root, dir)
	sqls, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	byVersion := map[uint64]string{}
	hasUp := map[uint64]bool{}
	var newest string
	var newestVersion uint64
	for _, f := range sqls {
		m := file.FindStringSubmatch(filepath.Base(f))
		if m == nil {
			t.Errorf("%s: %s is not <version>_<name>.up.sql or .down.sql", rel, filepath.Base(f))
			continue
		}
		v, err := strconv.ParseUint(m[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(f), ".up.sql"), ".down.sql")
		if other, ok := byVersion[v]; ok && other != name {
			t.Errorf("%s: %s and %s share version %d; renumber the one main did not have yet past main's LATEST",
				rel, other, name, v)
		}
		byVersion[v] = name
		hasUp[v] = hasUp[v] || m[3] == "up"
		if v >= newestVersion {
			newest, newestVersion = name, v
		}
	}
	for v, name := range byVersion {
		if !hasUp[v] {
			t.Errorf("%s: %s has no .up.sql; golang-migrate applies a version only through its up migration", rel, name)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "LATEST"))
	if latest := strings.TrimSpace(string(raw)); err != nil || latest != newest {
		t.Errorf("%s/LATEST is %q, want %q: a new migration rewrites it to its own name", rel, latest, newest)
	}
}

var adoption = regexp.MustCompile(`ALTER TABLE public\.(\w+) SET SCHEMA`)

// migrationUps calls each with every .up.sql of the modules that have migrations.
func migrationUps(t *testing.T, mods []moduleapi.Module, each func(man moduleapi.Manifest, name, sql string)) {
	t.Helper()
	for _, m := range mods {
		man := m.Manifest()
		if man.Migrations == nil {
			continue
		}
		ups, err := fs.Glob(man.Migrations, "*.up.sql")
		if err != nil {
			t.Fatal(err)
		}
		for _, up := range ups {
			raw, err := fs.ReadFile(man.Migrations, up)
			if err != nil {
				t.Fatal(err)
			}
			each(man, up, string(raw))
		}
	}
}

// retiredTables are the tables a module's later migration dropped from its own schema, after adopting them.
func retiredTables(t *testing.T, mods []moduleapi.Module) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	drop := regexp.MustCompile(`(?i)DROP TABLE IF EXISTS (\w+)\.(\w+);`)
	migrationUps(t, mods, func(man moduleapi.Manifest, _, sql string) {
		for _, d := range drop.FindAllStringSubmatch(sql, -1) {
			if d[1] == man.Schema() {
				out[d[2]] = true
			}
		}
	})
	return out
}

// CheckDatabase boots the tree's Deployment on POSEIDON_TEST_DATABASE_URL and checks the tree's own
// modules: adopted tables sit in one module schema, nothing points into a module schema from
// outside it, and each adoption refuses a stray copy by name.
func CheckDatabase(t *testing.T, tr Tree) {
	booted := tr.deployment()
	pool := moduletest.Database(t, booted...)
	t.Run("ModuleSchemasOnABootedDatabase", func(t *testing.T) { moduleSchemasOnABootedDatabase(t, pool, booted) })
	t.Run("EveryAdoptionRefusesAStrayTable", func(t *testing.T) { everyAdoptionRefusesAStrayTable(t, tr, pool, booted) })
}

func moduleSchemasOnABootedDatabase(t *testing.T, pool *pgxpool.Pool, booted []moduleapi.Module) {
	ctx := context.Background()
	var schemas []string
	for _, m := range booted {
		if man := m.Manifest(); man.Migrations != nil {
			schemas = append(schemas, man.Schema())
		}
	}
	adoptedHere := map[string]bool{}
	migrationUps(t, booted, func(_ moduleapi.Manifest, _, sql string) {
		for _, a := range adoption.FindAllStringSubmatch(sql, -1) {
			adoptedHere[a[1]] = true
		}
	})
	retired := retiredTables(t, booted)
	for table := range adoptedHere {
		var home []string
		rows, err := pool.Query(ctx, `SELECT schemaname::text FROM pg_tables WHERE tablename = $1`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			home = append(home, s)
		}
		if rows.Close(); rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		if len(home) == 0 && retired[table] {
			continue
		}
		if len(home) != 1 || !slices.Contains(schemas, home[0]) {
			t.Errorf("table %s lives in %v; want exactly one module schema", table, home)
		}
	}

	rows, err := pool.Query(ctx, `
		SELECT c.conname::text, rn.nspname::text, r.relname::text, fn.nspname::text, f.relname::text
		FROM pg_constraint c
		JOIN pg_class r ON r.oid = c.conrelid JOIN pg_namespace rn ON rn.oid = r.relnamespace
		JOIN pg_class f ON f.oid = c.confrelid JOIN pg_namespace fn ON fn.oid = f.relnamespace
		WHERE c.contype = 'f' AND fn.nspname = ANY($1) AND rn.nspname <> fn.nspname`, schemas)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, fromSchema, from, toSchema, to string
		if err := rows.Scan(&name, &fromSchema, &from, &toSchema, &to); err != nil {
			t.Fatal(err)
		}
		t.Errorf("foreign key %s from %s.%s into module schema %s (%s): only a module may point at core",
			name, fromSchema, from, toSchema, to)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	views, err := pool.Query(ctx, `
		SELECT DISTINCT vn.nspname::text, v.relname::text, tn.nspname::text, t.relname::text
		FROM pg_depend d
		JOIN pg_rewrite rw ON rw.oid = d.objid
		JOIN pg_class v ON v.oid = rw.ev_class AND v.relkind IN ('v', 'm')
		JOIN pg_namespace vn ON vn.oid = v.relnamespace
		JOIN pg_class t ON t.oid = d.refobjid AND t.relkind IN ('r', 'p')
		JOIN pg_namespace tn ON tn.oid = t.relnamespace
		WHERE tn.nspname = ANY($1) AND vn.nspname <> tn.nspname`, schemas)
	if err != nil {
		t.Fatal(err)
	}
	defer views.Close()
	for views.Next() {
		var viewSchema, view, schema, table string
		if err := views.Scan(&viewSchema, &view, &schema, &table); err != nil {
			t.Fatal(err)
		}
		t.Errorf("view %s.%s reads module table %s.%s: name the module's table instead", viewSchema, view, schema, table)
	}
	if err := views.Err(); err != nil {
		t.Fatal(err)
	}
}

// A module table already in a schema other than public and the module's own is refused by
// name, and a view drop leaves a table in public alone.
func everyAdoptionRefusesAStrayTable(t *testing.T, tr Tree, pool *pgxpool.Pool, booted []moduleapi.Module) {
	ctx := context.Background()
	refusal := regexp.MustCompile(`'((\w+) exists outside public and (\w+); move it by hand)'`)
	viewNames := regexp.MustCompile(`ARRAY\[[^\]]*\]`)
	adopted, viewDrops := 0, 0
	retired := retiredTables(t, booted)
	inTx := func(t *testing.T) pgx.Tx {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}
	migrationUps(t, tr.Modules, func(man moduleapi.Manifest, up, raw string) {
		refusals := refusal.FindAllStringSubmatch(raw, -1)
		refused := map[string]bool{}
		for _, r := range refusals {
			refused[r[2]] = true
		}
		for _, a := range adoption.FindAllStringSubmatch(raw, -1) {
			adopted++
			if !refused[a[1]] {
				t.Errorf("%s/%s adopts public.%s but never raises '%[3]s exists outside public and %s; move it by hand'",
					man.ID, up, a[1], man.Schema())
			}
		}
		for _, r := range refusals {
			msg, table, schema := r[1], r[2], r[3]
			if schema != man.Schema() {
				t.Errorf("%s/%s refuses %s outside schema %s, not its own %s", man.ID, up, table, schema, man.Schema())
			}
			t.Run(man.ID+"/"+table, func(t *testing.T) {
				tx := inTx(t)
				stray := `CREATE SCHEMA stray; ALTER TABLE ` + schema + `.` + table + ` SET SCHEMA stray`
				if retired[table] {
					stray = `CREATE SCHEMA stray; CREATE TABLE stray.` + table + ` ()`
				}
				if _, err := tx.Exec(ctx, stray); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, raw); err == nil || !strings.Contains(err.Error(), msg) {
					t.Fatalf("%s beside stray.%s = %v, want %q", up, table, err, msg)
				}
			})
		}
		if !strings.HasSuffix(up, "_drop_public_views.up.sql") {
			return
		}
		viewDrops++
		t.Run(man.ID+"/"+up, func(t *testing.T) {
			tx := inTx(t)
			quoted := regexp.MustCompile(`'(\w+)'`).FindAllStringSubmatch(viewNames.FindString(raw), -1)
			names := make([]string, 0, len(quoted))
			for _, q := range quoted {
				names = append(names, q[1])
				if _, err := tx.Exec(ctx, `CREATE TABLE public.`+q[1]+` (id int)`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(ctx, raw); err != nil || len(names) == 0 {
				t.Fatalf("%s over tables in public %v: %v", up, names, err)
			}
			var left int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename = ANY($1)`,
				names).Scan(&left); err != nil || left != len(names) {
				t.Fatalf("%s left %d of %v in public: %v", up, left, names, err)
			}
		})
	})
	hasAdoptions := false
	hasViewDrops := false
	migrationUps(t, tr.Modules, func(_ moduleapi.Manifest, up, raw string) {
		if strings.Contains(raw, "SET SCHEMA") {
			hasAdoptions = true
		}
		if strings.HasSuffix(up, "_drop_public_views.up.sql") {
			hasViewDrops = true
		}
	})
	if (hasAdoptions && adopted == 0) || (hasViewDrops && viewDrops == 0) {
		t.Fatalf("%d adoptions and %d view drops found in %s; the patterns no longer match the files",
			adopted, viewDrops, tr.Dir)
	}
}
