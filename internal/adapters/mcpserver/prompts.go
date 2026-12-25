package mcpserver

import (
	"context"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// databaseArgument is the optional database of every prompt.
var databaseArgument = &mcp.PromptArgument{Name: "database"}

// addPrompts registers the investigation prompts of mcp_catalog.py. The SDK refuses a call without a required argument
// before the handler runs.
func addPrompts(s *mcp.Server) {
	add := func(p *mcp.Prompt, text func(args map[string]string) string) {
		s.AddPrompt(p, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			body := text(req.Params.Arguments)
			if database := req.Params.Arguments["database"]; database != "" { // empty counts as omitted, as in the Python version
				body += "\n\nPass database=" + strconv.Quote(database) + " to every tool call."
			}
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: body}}}}, nil
		})
	}
	add(&mcp.Prompt{
		Name: "health_review", Title: "Database Health Review",
		Description: "Review the health of a database and prioritise what to fix.", Arguments: []*mcp.PromptArgument{databaseArgument},
	}, func(map[string]string) string {
		return "Review the health of this PostgreSQL database.\n\n" +
			"1. Call `analyze_db_health` with health_type `all`.\n" +
			"2. Go through the findings from most to least severe. For each problem, say what it means, " +
			"what happens if it is left alone, and the exact statement or setting that fixes it.\n" +
			"3. List what could not be checked and why (for example, missing privileges), so it is not read as healthy.\n" +
			"4. End with a short ordered action list. Do not run anything that changes the database."
	})
	add(&mcp.Prompt{
		Name: "diagnose_slow_database", Title: "Diagnose a Slow Database",
		Description: "Find out why a database is slow, starting from its most expensive queries.", Arguments: []*mcp.PromptArgument{databaseArgument},
	}, func(map[string]string) string {
		return "Find out why this PostgreSQL database is slow.\n\n" +
			"1. Call `get_top_queries` to find the most expensive queries. If pg_stat_statements is not installed, " +
			"say so and carry on with the next steps.\n" +
			"2. Call `explain_query` on the worst ones and point out sequential scans, bad row estimates and sorts or hashes that spill to disk.\n" +
			"3. Call `analyze_db_health` once, with the health types `connection`, `buffer`, `vacuum` and `locks` " +
			"joined by commas, to check for pressure outside the queries.\n" +
			"4. Call `analyze_workload_indexes` for index recommendations. " +
			"If pg_stat_statements or hypopg is not installed, say so and skip this step.\n" +
			"5. Report the most likely cause first, with the evidence for it, then the changes you recommend. " +
			"Do not run anything that changes the database."
	})
	add(&mcp.Prompt{
		Name: "tune_query", Title: "Tune a Query", Description: "Explain one query and propose indexes or a rewrite for it.",
		Arguments: []*mcp.PromptArgument{{Name: "sql", Required: true}, databaseArgument},
	}, func(args map[string]string) string {
		return "Tune this PostgreSQL query:\n\n" + args["sql"] + "\n\n" +
			"1. Call `explain_query` on it and describe where the time goes.\n" +
			"2. Call `get_object_details` for each table it reads, to see the existing columns and indexes.\n" +
			"3. Call `analyze_query_indexes` for index recommendations. If hypopg is not installed, say so and reason from the plan instead.\n" +
			"4. Propose the smallest change that helps (an index or a rewrite), then call `explain_query` again " +
			"with the proposal to show the difference; testing an index this way needs hypopg, so without it " +
			"explain the expected effect instead. Do not create anything in the database."
	})
}
