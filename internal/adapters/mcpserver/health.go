package mcpserver

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/health"
)

// Health checks the health of several databases; no name means the default one. A report that does not fit in
// the share of its database, measured with cost, fails that database.
type Health interface {
	Analyze(ctx context.Context, databases []string, spec string, cost func(health.Report) int) ([]app.Outcome[health.Report], error)
}

type analyzeDBHealthInput struct {
	target
	HealthType *string `json:"health_type,omitempty" jsonschema:"Optional. Valid values are: all, bloat, buffer, checkpoint, connection, constraint, database, index, locks, replication, sequence, transactions, vacuum."`
}

// reportEntry and findingEntry are the types of the health package with the wire names of the Python version.
type reportEntry struct {
	Database string         `json:"database"`
	Status   health.Status  `json:"status"`
	Findings []findingEntry `json:"findings"`
}

type findingEntry struct {
	Check      string           `json:"check"`
	HealthType string           `json:"health_type"`
	Scope      string           `json:"scope"`
	Status     health.Status    `json:"status"`
	Summary    string           `json:"summary"`
	Metrics    map[string]any   `json:"metrics"`
	Items      []map[string]any `json:"items"`
	Truncated  bool             `json:"truncated"`
}

func toReport(r health.Report) reportEntry {
	return reportEntry{r.Database, r.Status, entries(r.Findings, func(f health.Finding) findingEntry { return findingEntry(f) })}
}

var reportCost = costOf(toReport)

// healthTypes describes each health type in the tool description, in the order of the Python version.
var healthTypes = []struct{ name, description string }{
	{"index", "checks for invalid, duplicate, and bloated indexes"},
	{"connection", "checks the number of connection and their utilization"},
	{"vacuum", "checks vacuum health for transaction id wraparound"},
	{"sequence", "checks sequences at risk of exceeding their maximum value"},
	{"replication", "checks replication health including lag and slots"},
	{"buffer", "checks for buffer cache hit rates for indexes and tables"},
	{"constraint", "checks for invalid constraints"},
	{"locks", "checks for sessions blocked by other sessions"},
	{"transactions", "checks for long-running transactions and for prepared transactions or slots holding back xmin"},
	{"bloat", "checks for tables with many dead tuples"},
	{"database", "checks database counters: deadlocks, temp files, rollbacks, checksum failures"},
	{"checkpoint", "checks how often checkpoints are forced by WAL volume"},
	{"all", "runs all checks"},
}

func healthDescription() string {
	var b strings.Builder
	b.WriteString("Analyzes database health. Here are the available health checks:\n")
	for _, t := range healthTypes {
		b.WriteString("- " + t.name + " - " + t.description + "\n")
	}
	b.WriteString("You can optionally specify a single health check or a comma-separated list of health checks. The default is 'all' checks.\n" +
		"The structured result carries an overall status (ok, warning, critical or unavailable) and one typed finding per check " +
		"(status, metrics, affected items).")
	return b.String()
}

func addHealthTool(t toolSet, h Health) {
	addDatabaseTool(t, &mcp.Tool{
		Name:        "analyze_db_health",
		Description: healthDescription(),
		Annotations: &mcp.ToolAnnotations{Title: "Analyze Database Health", ReadOnlyHint: true},
	}, func(ctx context.Context, in analyzeDBHealthInput) ([]app.Outcome[health.Report], error) {
		databases, err := in.names()
		if err != nil {
			return nil, err
		}
		spec := "all" // only when omitted: an empty health_type is invalid
		if in.HealthType != nil {
			spec = *in.HealthType
		}
		return h.Analyze(ctx, databases, spec, reportCost)
	}, whole(toReport))
}
