//go:build integration && compare

package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/sqlcorpus"
)

// The comparison of section 11.3 of the design: the same requests to this server and to the last Python release,
// against the same database. It leaves the project at the switch (task 8 of the stage 7 plan).

const pythonCallLimit = 2 * time.Minute

func pythonImage() string {
	if image := os.Getenv("PGSCOPE_PYTHON_IMAGE"); image != "" {
		return image
	}
	return "ghcr.io/diaszano/pgscope:0.12.3"
}

// pythonServer is the Python image in the network of the shared PostgreSQL container, spoken to in raw JSON-RPC
// over stdio, with the protocol version it knows.
type pythonServer struct {
	stdin  io.WriteCloser
	lines  chan string
	stderr *syncBuffer
	nextID int
}

type pythonResult struct {
	Content []struct{ Text string }
	IsError bool
	// StructuredContent is what the tools with an output schema answer; the others answer only text.
	StructuredContent json.RawMessage
}

// startPython runs the image with env, in which DATABASE_URI reaches the shared server as localhost:5432.
func startPython(t *testing.T, mode string, env ...string) *pythonServer {
	t.Helper()
	name := "pgscope-compare-" + randomHex()[:12]
	args := []string{"run", "-i", "--rm", "--name", name, "--network", "container:" + shared.containerID}
	for _, kv := range env {
		// Only the name goes in the arguments: the value, with the password, comes from the environment.
		args = append(args, "-e", strings.SplitN(kv, "=", 2)[0])
	}
	args = append(args, pythonImage(), "--access-mode="+mode)
	cmd := exec.CommandContext(context.Background(), "docker", args...) //nolint:gosec // arguments are built by this file
	cmd.Env = append(os.Environ(), env...)
	p := &pythonServer{lines: make(chan string, 16), stderr: &syncBuffer{}}
	cmd.Stderr = p.stderr
	var err error
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.lines)
		r := bufio.NewReader(stdout)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				p.lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = p.stdin.Close()
		if _, err := docker("rm", "-f", name); err != nil {
			t.Logf("removing %s: %v", name, err)
		}
		_ = cmd.Wait()
	})
	p.request(t, "initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "compare", "version": "0"},
	})
	p.write(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	return p
}

func (p *pythonServer) write(t *testing.T, message map[string]any) {
	t.Helper()
	b, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.stdin.Write(append(b, '\n')); err != nil {
		t.Fatalf("writing to python: %v; stderr:\n%s", err, p.stderr.String())
	}
}

// request sends one request and returns its result, skipping notifications.
func (p *pythonServer) request(t *testing.T, method string, params map[string]any) json.RawMessage {
	t.Helper()
	p.nextID++
	id := p.nextID
	p.write(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	deadline := time.After(pythonCallLimit)
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				t.Fatalf("python ended; stderr:\n%s", p.stderr.String())
			}
			var reply struct {
				ID     *int
				Result json.RawMessage
				Error  json.RawMessage
			}
			if err := json.Unmarshal([]byte(line), &reply); err != nil {
				t.Fatalf("python wrote %q: %v", line, err)
			}
			if reply.ID == nil || *reply.ID != id {
				continue
			}
			if reply.Error != nil {
				t.Fatalf("python %s: %s", method, reply.Error)
			}
			return reply.Result
		case <-deadline:
			t.Fatalf("python did not answer %s in %v; stderr:\n%s", method, pythonCallLimit, p.stderr.String())
		}
	}
}

func (p *pythonServer) call(t *testing.T, tool string, args map[string]any) pythonResult {
	t.Helper()
	var r pythonResult
	if err := json.Unmarshal(p.request(t, "tools/call", map[string]any{"name": tool, "arguments": args}), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r pythonResult) text() string {
	var parts []string
	for _, c := range r.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "")
}

// errorCode is the code of a refused call, or "".
func (r pythonResult) errorCode() string {
	var e struct{ Error struct{ Code string } }
	_ = json.Unmarshal(r.StructuredContent, &e)
	if r.IsError && e.Error.Code == "" {
		return "ERROR"
	}
	return e.Error.Code
}

// goResult is the answer of the Go server: the envelope of one database, or an error of the whole call.
type goResult struct {
	Code string
	Data json.RawMessage
}

func callGo(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) goResult {
	t.Helper()
	raw := structured(t, callTool(t, session, pythonCallLimit, tool, args))
	var answer struct {
		Error   struct{ Code string }
		Results []struct {
			OK    bool
			Data  json.RawMessage
			Error struct{ Code string }
		}
	}
	if err := json.Unmarshal([]byte(raw), &answer); err != nil {
		t.Fatal(err)
	}
	switch {
	case answer.Error.Code != "":
		return goResult{Code: answer.Error.Code}
	case len(answer.Results) != 1:
		return goResult{Data: json.RawMessage(raw)} // a tool without envelope
	case !answer.Results[0].OK:
		return goResult{Code: answer.Results[0].Error.Code}
	}
	return goResult{Data: answer.Results[0].Data}
}

// difference is one thing the two servers answer differently. key names it in the list of expected
// differences; detail shows the values, which may vary between runs.
type difference struct{ key, detail string }

type differences []difference

func (d *differences) add(key, format string, args ...any) {
	*d = append(*d, difference{key: key, detail: fmt.Sprintf(format, args...)})
}

// compareSetup has the objects of the health tests, which give the checks something to find, and the tables of
// the index analysis tests.
const compareSetup = healthSetup + ";\n" + coverageSetup

func TestCompareWithPython(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, compareSetup)
	// The health checks read statistics that reach the server a moment after the setup.
	waitDeadTuples(t, s, db)
	inContainer := fmt.Sprintf("postgresql://%s:%s@localhost:5432/%s?sslmode=disable", mcpRole, s.mcpPassword, db)
	// Python breaks ties of the index search by the order of a set of strings, which follows the hash seed
	// (item 49): a fixed seed makes its answers the same in every run.
	env := []string{"DATABASE_URI=" + inContainer, "DATABASE_AUTO_DISCOVER=true", "PYTHONHASHSEED=0"}
	goEnv := discoveryEnv(s.mcpURI(db, "sslmode=disable"))

	var found differences
	for _, mode := range []string{"restricted", "unrestricted"} {
		t.Run(mode, func(t *testing.T) {
			python := startPython(t, mode, env...)
			session := startServer(t, goEnv, "--access-mode="+mode).connect(t)
			compareHealth(t, mode, python, session, &found)
			compareDatabases(t, mode, python, session, db, &found)
			if mode == "restricted" {
				compareCorpus(t, python, session, &found)
			}
			compareIndexes(t, mode, python, session, &found)
		})
	}
	for _, d := range found {
		t.Logf("difference %s: %s", d.key, d.detail)
	}
	checkDifferences(t, found)
}

func waitDeadTuples(t *testing.T, s *testServer, db string) {
	t.Helper()
	deadline := time.Now().Add(readyLimit)
	for countRows(t, s, db, "SELECT count(*) FROM pg_stat_user_tables WHERE relname = 'churned' AND n_dead_tup > 0") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the dead tuples of churned never reached the statistics")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// compareDatabases compares the names and the default of list_databases.
func compareDatabases(t *testing.T, mode string, python *pythonServer, session *mcp.ClientSession, db string, found *differences) {
	t.Helper()
	type entry struct {
		Name      string
		IsDefault bool `json:"is_default"`
	}
	summary := func(list []entry) string {
		var out []string
		for _, e := range list {
			if strings.HasPrefix(e.Name, "it_") && e.Name != db {
				continue // databases of other tests that ran on the same server
			}
			out = append(out, e.Name+map[bool]string{true: "*"}[e.IsDefault])
		}
		slices.Sort(out)
		return strings.Join(out, ",")
	}
	var py []entry
	if err := json.Unmarshal([]byte(python.call(t, "list_databases", nil).text()), &py); err != nil {
		t.Fatal(err)
	}
	var gl struct{ Databases []entry }
	if err := json.Unmarshal([]byte(structured(t, callListDatabases(t, session))), &gl); err != nil {
		t.Fatal(err)
	}
	if g, p := summary(gl.Databases), summary(py); g != p {
		found.add("list_databases "+mode, "go %s, python %s", g, p)
	}
}

// compareHealth compares the checks, their status and the number of items of analyze_db_health with all.
func compareHealth(t *testing.T, mode string, python *pythonServer, session *mcp.ClientSession, found *differences) {
	t.Helper()
	type report struct {
		Status   string
		Findings []struct {
			Check, Status string
			Items         []json.RawMessage
		}
	}
	args := map[string]any{"health_type": "all"}
	py := python.call(t, "analyze_db_health", args)
	gr := callGo(t, session, "analyze_db_health", args)
	if py.IsError || gr.Code != "" {
		found.add("analyze_db_health "+mode+": error", "go %q, python %s", gr.Code, py.text())
		return
	}
	var g, p report
	if err := json.Unmarshal(gr.Data, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(py.StructuredContent, &p); err != nil {
		t.Fatal(err)
	}
	prefix := "analyze_db_health " + mode + ": "
	if g.Status != p.Status {
		found.add(prefix+"status", "go %s, python %s", g.Status, p.Status)
	}
	checks := func(r report) map[string]string {
		out := map[string]string{}
		for _, f := range r.Findings {
			out[f.Check] = fmt.Sprintf("%s, %d items", f.Status, len(f.Items))
		}
		return out
	}
	gc, pc := checks(g), checks(p)
	if len(pc) < 10 {
		t.Fatalf("python ran only %d checks: %s", len(pc), py.StructuredContent)
	}
	t.Logf("health: %d checks in go, %d in python", len(gc), len(pc))
	for check, pv := range pc {
		if gv, ok := gc[check]; !ok {
			found.add(prefix+check+": missing in go", "python %s", pv)
		} else if gv != pv {
			found.add(prefix+check, "go %s, python %s", gv, pv)
		}
	}
	for check, gv := range gc {
		if _, ok := pc[check]; !ok {
			found.add(prefix+check+": missing in python", "go %s", gv)
		}
	}
}

// compareCorpus compares, for each SQL of the corpus, whether execute_sql refuses it in restricted mode.
func compareCorpus(t *testing.T, python *pythonServer, session *mcp.ClientSession, found *differences) {
	t.Helper()
	refused := map[bool]string{true: "refused", false: "not refused"}
	for _, sql := range slices.Concat(sqlcorpus.Accepted, sqlcorpus.Rejected) {
		args := map[string]any{"sql": sql}
		p := python.call(t, "execute_sql", args).errorCode() == "SQL_VALIDATION_FAILED"
		g := callGo(t, session, "execute_sql", args).Code == "SQL_VALIDATION_FAILED"
		if g != p {
			found.add("execute_sql restricted: "+strconv.Quote(sql), "go %s, python %s", refused[g], refused[p])
		}
	}
}

// indexAnswer is what both servers say of one analysis: an error code, or the recommendations and the costs.
type indexAnswer struct {
	code            string
	recommendations []string
	base, new       float64
}

func (a indexAnswer) String() string {
	if a.code != "" {
		return a.code
	}
	return fmt.Sprintf("%v, cost %.1f -> %.1f", a.recommendations, a.base, a.new)
}

type indexData struct {
	Summary struct {
		Base any `json:"base_cost"`
		New  any `json:"new_cost"`
	}
	// Recommendations is a list, or Python's text when there is none.
	Recommendations json.RawMessage
	Error           string
}

func (d indexData) answer(t *testing.T) indexAnswer {
	t.Helper()
	if d.Error != "" {
		return indexAnswer{code: "ERROR: " + d.Error}
	}
	a := indexAnswer{base: number(t, d.Summary.Base), new: number(t, d.Summary.New)}
	var list []struct {
		Table   string   `json:"index_target_table"`
		Columns []string `json:"index_target_columns"`
	}
	if strings.HasPrefix(string(d.Recommendations), "[") {
		if err := json.Unmarshal(d.Recommendations, &list); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range list {
		a.recommendations = append(a.recommendations, r.Table+"("+strings.Join(r.Columns, ",")+")")
	}
	slices.Sort(a.recommendations)
	return a
}

// number reads a cost that Go answers as a number and Python as text.
func number(t *testing.T, v any) float64 {
	t.Helper()
	switch v := v.(type) {
	case nil:
		return 0
	case float64:
		return v
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			t.Fatalf("cost %q: %v", v, err)
		}
		return f
	}
	t.Fatalf("cost %v", v)
	return 0
}

// pythonLiteral turns the Python repr the index tools answer into JSON, with ast.literal_eval of the image.
func pythonLiteral(t *testing.T, text string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "run", "-i", "--rm", "--network", "none", "--entrypoint", "python", pythonImage(), //nolint:gosec // fixed arguments
		"-I", "-c", "import ast, json, sys; print(json.dumps(ast.literal_eval(sys.stdin.read())))")
	cmd.Stdin = strings.NewReader(text)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("reading %q: %v", text, err)
	}
	return out
}

func pythonIndexes(t *testing.T, python *pythonServer, args map[string]any) indexAnswer {
	t.Helper()
	r := python.call(t, "analyze_query_indexes", args)
	if code := r.errorCode(); code != "" {
		return indexAnswer{code: code}
	}
	text := r.text()
	if text == "No index recommendations found." {
		return indexAnswer{}
	}
	var d indexData
	if err := json.Unmarshal(pythonLiteral(t, text), &d); err != nil {
		t.Fatal(err)
	}
	return d.answer(t)
}

func goIndexes(t *testing.T, session *mcp.ClientSession, args map[string]any) indexAnswer {
	t.Helper()
	r := callGo(t, session, "analyze_query_indexes", args)
	if r.Code != "" {
		return indexAnswer{code: r.Code}
	}
	var d indexData
	if err := json.Unmarshal(r.Data, &d); err != nil {
		t.Fatal(err)
	}
	return d.answer(t)
}

// closeCosts reports whether two costs differ by at most 1%.
func closeCosts(a, b float64) bool {
	return math.Abs(a-b) <= 0.01*math.Max(math.Abs(a), math.Abs(b))
}

// indexWorkloads are the queries of the index analysis tests, one call each.
var indexWorkloads = [][]string{
	{"SELECT * FROM sales.orders WHERE cust = 5"},
	{`SELECT * FROM "Users" WHERE "userId" = 5`},
	{`SELECT * FROM items WHERE "order" = 5`},
	{"SELECT * FROM cities c JOIN people p ON p.city_id = c.id WHERE zip = 5"},
	{"WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x WHERE city_id = 1"},
	{"SELECT * FROM items WHERE email_id = 5"},
	{"SELECT zip AS zip FROM people WHERE zip = 5"},
	{"SELECT id + 1 AS id FROM people WHERE zip = 5 ORDER BY id"},
	{`SELECT * FROM "Odd""; Schema"."it's; a\ ""table" WHERE "x'); DROP TABLE items; --" = 5`},
	{"SELECT * FROM mv WHERE s = 5"},
	{"SELECT * FROM narrow WHERE a = 5", "SELECT * FROM narrow WHERE b = 5", "SELECT * FROM narrow WHERE c = 5", "SELECT * FROM narrow WHERE d = 5"},
	{"SELECT * FROM items WHERE payload->>'a' = '5'", "SELECT * FROM people WHERE zip = 1", "SELECT * FROM people WHERE zip = 2"},
	{"SELECT * FROM items WHERE txid = '5' AND email_id = 5"},
	{"SELECT * FROM tokens WHERE id = $1"},
	{"SELECT * FROM tokens WHERE created_at BETWEEN $1 AND $2 AND id = $3"},
	{"SELECT * FROM people WHERE zip IN ($1, $2)"},
	{"SELECT * FROM people WHERE zip = ANY($1::int[])"},
	{"SELECT * FROM missing_table WHERE a = 1", "SELECT * FROM items WHERE email_id = 5"},
	{"SELECT * FROM missing_table WHERE a = 1"},
	{"SELECT * FROM items WHERE email_id = 5 FOR UPDATE", "SELECT * FROM people WHERE zip = 5"},
	{"SELECT * FROM review_items WHERE b = 5"},
}

// compareIndexes compares the recommendations, in any order, and the costs of the summary of analyze_query_indexes.
func compareIndexes(t *testing.T, mode string, python *pythonServer, session *mcp.ClientSession, found *differences) {
	t.Helper()
	for _, queries := range indexWorkloads {
		args := map[string]any{"queries": queries}
		p, g := pythonIndexes(t, python, args), goIndexes(t, session, args)
		key := fmt.Sprintf("analyze_query_indexes %s: %q", mode, queries)
		switch {
		case g.code != p.code:
			found.add(key+": error", "go %v, python %v", g, p)
		case !slices.Equal(g.recommendations, p.recommendations):
			found.add(key+": recommendations", "go %v, python %v", g, p)
		case !closeCosts(g.base, p.base) || !closeCosts(g.new, p.new):
			found.add(key+": cost", "go %v, python %v", g, p)
		}
	}
}
