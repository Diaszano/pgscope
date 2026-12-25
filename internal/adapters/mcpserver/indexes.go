package mcpserver

import (
	"context"
	"encoding/json"
	"math"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// Indexes recommends indexes in several databases; no name means the default one. An analysis that does not fit in
// the share of its database, measured with cost, is cut or fails that database.
type Indexes interface {
	Indexes(ctx context.Context, r app.IndexRequest, cost func(app.IndexAnalysis) int) ([]app.Outcome[app.IndexAnalysis], error)
}

const (
	maxQueries      = 10    // MAX_NUM_INDEX_TUNING_QUERIES of the Python version
	defaultBudgetMB = 10000 // max_index_size_mb of the Python version
	searchSeconds   = 30    // the total of every progress notification, as the Python version
	longTextWarning = "This index is potentially problematic because it includes a long text column. " +
		"You might not be able to create this index if the index row size becomes too large (i.e., more than 8191 bytes)."
)

type workloadIndexesInput struct {
	target
	MaxIndexSizeMB *int    `json:"max_index_size_mb,omitempty" jsonschema:"Max index size in MB"`
	Method         *string `json:"method,omitempty" jsonschema:"Method to use for analysis"`
}

type queryIndexesInput struct {
	workloadIndexesInput
	Queries []string `json:"queries" jsonschema:"List of Query strings to analyze"`
}

type indexesData struct {
	Summary         *indexSummary         `json:"summary,omitzero"`
	Recommendations []recommendationEntry `json:"recommendations"`
	QueryImpact     []impactEntry         `json:"query_impact,omitzero"`
	SkippedQueries  []skippedEntry        `json:"skipped_queries"`
	Trace           []string              `json:"_trace,omitzero"`
}

type indexSummary struct {
	TotalRecommendations int     `json:"total_recommendations"`
	BaseCost             float64 `json:"base_cost"`
	NewCost              float64 `json:"new_cost"`
	TotalSizeBytes       int64   `json:"total_size_bytes"`
	ImprovementMultiple  float64 `json:"improvement_multiple"`
}

type recommendationEntry struct {
	IndexApplyOrder             int          `json:"index_apply_order"`
	IndexTargetTable            string       `json:"index_target_table"`
	IndexTargetColumns          []string     `json:"index_target_columns"`
	BenefitOfThisIndexOnly      benefitEntry `json:"benefit_of_this_index_only"`
	BenefitAfterPreviousIndexes benefitEntry `json:"benefit_after_previous_indexes"`
	IndexEstimatedSizeBytes     int64        `json:"index_estimated_size_bytes"`
	IndexDefinition             string       `json:"index_definition"`
	Warning                     string       `json:"warning,omitempty"`
}

type benefitEntry struct {
	ImprovementMultiple float64 `json:"improvement_multiple"`
	BaseCost            float64 `json:"base_cost"`
	NewCost             float64 `json:"new_cost"`
}

type impactEntry struct {
	Query               string  `json:"query"`
	BaseCost            float64 `json:"base_cost"`
	NewCost             float64 `json:"new_cost"`
	ImprovementMultiple float64 `json:"improvement_multiple"`
	BeforeExplainPlan   string  `json:"before_explain_plan"`
	AfterExplainPlan    string  `json:"after_explain_plan"`
	ExplainPlanDiff     string  `json:"explain_plan_diff"`
}

type skippedEntry struct {
	Query  string `json:"query"`
	Reason string `json:"reason"`
}

// tenth rounds a cost or a multiple to one decimal, as the texts of the Python version did.
func tenth(x float64) float64 { return math.Round(x*10) / 10 }

func toBenefit(b indexing.Benefit) benefitEntry {
	return benefitEntry{tenth(b.Multiple), tenth(b.Base), tenth(b.New)}
}

// toIndexes ports _execute_analysis: without recommendations, neither summary nor query_impact.
func toIndexes(a app.IndexAnalysis) indexesData {
	d := indexesData{Recommendations: []recommendationEntry{}, SkippedQueries: []skippedEntry{}, Trace: a.Trace}
	for _, s := range a.Skipped {
		d.SkippedQueries = append(d.SkippedQueries, skippedEntry(s))
	}
	if len(a.Recommendations) == 0 {
		return d
	}
	var size int64
	for i, r := range a.Recommendations {
		e := recommendationEntry{
			IndexApplyOrder: i + 1, IndexTargetTable: r.Table, IndexTargetColumns: r.Columns,
			BenefitOfThisIndexOnly: toBenefit(r.Alone), BenefitAfterPreviousIndexes: toBenefit(r.AfterPrevious),
			IndexEstimatedSizeBytes: r.Size, IndexDefinition: r.Definition,
		}
		if r.LongText {
			e.Warning = longTextWarning
		}
		d.Recommendations = append(d.Recommendations, e)
		size += r.Size
	}
	base, improved := a.Recommendations[0].AfterPrevious.Base, a.Recommendations[len(a.Recommendations)-1].AfterPrevious.New
	d.Summary = &indexSummary{len(a.Recommendations), tenth(base), tenth(improved), size, tenth(indexing.Multiple(base, improved))}
	d.QueryImpact = []impactEntry{}
	for _, x := range a.Impact {
		d.QueryImpact = append(d.QueryImpact, impactEntry{x.SQL, tenth(x.Base), tenth(x.New), tenth(x.Multiple), x.Before, x.After, x.Diff})
	}
	return d
}

var indexesCost = costOf(toIndexes)

// indexesSchema is the input schema of T with the enum and the defaults of the Python version.
func indexesSchema[T any]() *jsonschema.Schema {
	s := must(jsonschema.For[T](nil))
	s.Properties["method"].Enum = []any{"dta"}
	s.Properties["method"].Default = json.RawMessage(`"dta"`)
	s.Properties["max_index_size_mb"].Default = json.RawMessage(`10000`)
	return s
}

// request checks the arguments shared by both tools, before any database is used.
func (in workloadIndexesInput) request(ctx context.Context, t toolSet, includeTrace bool) (app.IndexRequest, error) {
	databases, err := in.names()
	if err != nil {
		return app.IndexRequest{}, err
	}
	if in.Method != nil && *in.Method != "dta" {
		return app.IndexRequest{}, fault.New(codeInvalidArgument, "method must be 'dta'.", false)
	}
	r := app.IndexRequest{Databases: databases, BudgetMB: defaultBudgetMB, Trace: includeTrace, Progress: progress(ctx, t.logger)}
	if in.MaxIndexSizeMB != nil {
		r.BudgetMB = *in.MaxIndexSizeMB
	}
	return r, nil
}

// analyzeIndexes runs r and then tells the client the analysis is over, as the Python version.
func analyzeIndexes(ctx context.Context, x Indexes, r app.IndexRequest) ([]app.Outcome[app.IndexAnalysis], error) {
	outcomes, err := x.Indexes(ctx, r, indexesCost)
	if err == nil && r.Progress != nil {
		r.Progress(searchSeconds, searchSeconds, "Analysis complete")
	}
	return outcomes, err
}

func toIndexesResult(a app.IndexAnalysis) (indexesData, bool) { return toIndexes(a), a.Truncated }

func addIndexTools(t toolSet, x Indexes, includeTrace bool) {
	addDatabaseTool(t, &mcp.Tool{
		Name:        "analyze_workload_indexes",
		Description: "Analyze frequently executed queries in the database and recommend optimal indexes",
		Annotations: &mcp.ToolAnnotations{Title: "Analyze Workload Indexes", ReadOnlyHint: true},
		InputSchema: indexesSchema[workloadIndexesInput](),
	}, func(ctx context.Context, in workloadIndexesInput) ([]app.Outcome[app.IndexAnalysis], error) {
		r, err := in.request(ctx, t, includeTrace)
		if err != nil {
			return nil, err
		}
		return analyzeIndexes(ctx, x, r)
	}, toIndexesResult)

	addDatabaseTool(t, &mcp.Tool{
		Name:        "analyze_query_indexes",
		Description: "Analyze a list of (up to 10) SQL queries and recommend optimal indexes",
		Annotations: &mcp.ToolAnnotations{Title: "Analyze Query Indexes", ReadOnlyHint: true},
		InputSchema: indexesSchema[queryIndexesInput](),
	}, func(ctx context.Context, in queryIndexesInput) ([]app.Outcome[app.IndexAnalysis], error) {
		switch {
		case len(in.Queries) == 0:
			return nil, fault.New(codeInvalidArgument, "Please provide a non-empty list of queries to analyze.", false)
		case len(in.Queries) > maxQueries:
			return nil, fault.New(codeInvalidArgument, "Please provide a list of up to 10 queries to analyze.", false)
		}
		for _, q := range in.Queries {
			if len(q) > maxSQLBytes {
				return nil, fault.New(codeInvalidArgument, "Each query must have at most 1 MiB.", false)
			}
		}
		r, err := in.request(ctx, t, includeTrace)
		if err != nil {
			return nil, err
		}
		r.Queries = in.Queries
		return analyzeIndexes(ctx, x, r)
	}, toIndexesResult)
}
