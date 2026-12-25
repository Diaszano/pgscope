// Package plan writes query plans as text and chooses the values that stand in for bind parameters.
package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var errMalformed = errors.New("malformed plan")

type node struct {
	NodeType      *string      `json:"Node Type"`
	StartupCost   *float64     `json:"Startup Cost"`
	TotalCost     *float64     `json:"Total Cost"`
	PlanRows      *json.Number `json:"Plan Rows"`
	PlanWidth     *json.Number `json:"Plan Width"`
	ActualStartup *float64     `json:"Actual Startup Time"`
	ActualTotal   *float64     `json:"Actual Total Time"`
	ActualRows    *json.Number `json:"Actual Rows"`
	ActualLoops   *json.Number `json:"Actual Loops"`
	SharedHit     *json.Number `json:"Shared Hit Blocks"`
	SharedRead    *json.Number `json:"Shared Read Blocks"`
	SharedWritten *json.Number `json:"Shared Written Blocks"`
	Relation      string       `json:"Relation Name"`
	Filter        string       `json:"Filter"`
	Plans         []node       `json:"Plans"`
}

// Text writes the plan the way ExplainPlanArtifact.to_text does. plan is one item of EXPLAIN (FORMAT JSON).
func Text(plan []byte) (string, error) {
	var top struct {
		Plan          *node    `json:"Plan"`
		PlanningTime  *float64 `json:"Planning Time"`
		ExecutionTime *float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(plan, &top); err != nil || top.Plan == nil {
		return "", errMalformed
	}
	var out strings.Builder
	if top.PlanningTime != nil {
		fmt.Fprintf(&out, "Planning Time: %.3f ms\n", *top.PlanningTime)
	}
	if top.ExecutionTime != nil {
		fmt.Fprintf(&out, "Execution Time: %.3f ms\n", *top.ExecutionTime)
	}
	if err := write(&out, top.Plan, ""); err != nil {
		return "", err
	}
	return out.String(), nil
}

func write(out *strings.Builder, n *node, indent string) error {
	// The Python version failed on a missing key, but read an explicit null as absent.
	if n.NodeType == nil || n.StartupCost == nil || n.TotalCost == nil || n.PlanRows == nil || n.PlanWidth == nil ||
		n.ActualTotal != nil && (n.ActualStartup == nil || n.ActualRows == nil || n.ActualLoops == nil) ||
		n.SharedHit != nil && (n.SharedRead == nil || n.SharedWritten == nil) {
		return errMalformed
	}
	fmt.Fprintf(out, "%s→ %s (Cost: %.2f..%.2f)", indent, *n.NodeType, *n.StartupCost, *n.TotalCost)
	if n.Relation != "" {
		out.WriteString(" on " + n.Relation)
	}
	fmt.Fprintf(out, " [Rows: %s]", number(*n.PlanRows))
	if n.ActualTotal != nil {
		fmt.Fprintf(out, " [Actual: %.2f..%.2f ms, Rows: %s, Loops: %s]",
			*n.ActualStartup, *n.ActualTotal, number(*n.ActualRows), number(*n.ActualLoops))
	}
	if n.Filter != "" {
		filter := n.Filter
		if runes := []rune(filter); len(runes) > 100 {
			filter = string(runes[:97]) + "..."
		}
		fmt.Fprintf(out, "\n%s  Filter: %s", indent, filter)
	}
	if n.SharedHit != nil {
		fmt.Fprintf(out, "\n%s  Buffers - hit: %s, read: %s, written: %s",
			indent, number(*n.SharedHit), number(*n.SharedRead), number(*n.SharedWritten))
	}
	for i := range n.Plans {
		out.WriteString("\n")
		if err := write(out, &n.Plans[i], indent+"  "); err != nil {
			return err
		}
	}
	return nil
}

// number writes a JSON number the way Python prints what json.loads made of it: 95 stays 95, 1.00 becomes 1.0.
func number(n json.Number) string {
	if !strings.ContainsAny(string(n), ".eE") {
		return string(n)
	}
	f, _ := n.Float64() // json.Unmarshal already checked the syntax
	return pyFloat(f)
}

// pyFloat writes a finite f as Python's repr does.
func pyFloat(f float64) string {
	if a := math.Abs(f); a >= 1e16 || a != 0 && a < 1e-4 {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}
