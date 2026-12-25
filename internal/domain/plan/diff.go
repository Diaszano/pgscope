package plan

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// Diff ports ExplainPlanArtifact.create_plan_diff. before and after are items of EXPLAIN (FORMAT JSON).
func Diff(before, after []byte) (string, error) {
	b, bLines, err := tree(before)
	if err != nil {
		return "", err
	}
	a, aLines, err := tree(after)
	if err != nil {
		return "", err
	}
	out := []string{
		"PLAN CHANGES:",
		"------------",
		fmt.Sprintf("Cost: %.2f → %.2f (%.1fx improvement)", *b.TotalCost, *a.TotalCost, indexing.Multiple(*b.TotalCost, *a.TotalCost)),
		"",
		"Operation Changes:",
	}
	if changes := unifiedDiff(structure(b, "", nil), structure(a, "", nil)); changes != nil {
		out = append(out, changes...)
	} else {
		out = append(out, "No structural changes detected")
	}
	out = append(out, "", "Major Changes:")
	if *b.NodeType != *a.NodeType {
		out = append(out, fmt.Sprintf("- Root operation changed: %s → %s", *b.NodeType, *a.NodeType))
	}
	if n := containing(bLines, "Seq Scan") - containing(aLines, "Seq Scan"); n > 0 {
		out = append(out, fmt.Sprintf("- %d sequential scans replaced with more efficient access methods", n))
	}
	if n := containing(aLines, "Index Scan") - containing(bLines, "Index Scan"); n > 0 {
		out = append(out, fmt.Sprintf("- %d new index scans used", n))
	}
	return strings.Join(out, "\n"), nil
}

// tree reads a plan and its lines as Text writes them.
func tree(plan []byte) (*node, []string, error) {
	var top struct {
		Plan *node `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &top); err != nil || top.Plan == nil {
		return nil, nil, errMalformed
	}
	var out strings.Builder
	if err := write(&out, top.Plan, ""); err != nil {
		return nil, nil, err
	}
	return top.Plan, strings.Split(out.String(), "\n"), nil
}

// structure lists the nodes as "→ Type on relation", indented by depth.
func structure(n *node, indent string, lines []string) []string {
	line := indent + "→ " + *n.NodeType
	if n.Relation != "" {
		line += " on " + n.Relation
	}
	lines = append(lines, line)
	for i := range n.Plans {
		lines = structure(&n.Plans[i], indent+"  ", lines)
	}
	return lines
}

func containing(lines []string, s string) int {
	n := 0
	for _, line := range lines {
		if strings.Contains(line, s) {
			n++
		}
	}
	return n
}

type opcode struct {
	tag            byte // '=', '-', '+' or 'r' (replace)
	i1, i2, j1, j2 int
}

// maxCells bounds the table of the longest common subsequence.
const maxCells = 1 << 22

// unifiedDiff ports difflib.unified_diff(a, b, n=1, lineterm=""), pairing the lines by their longest common
// subsequence. It returns nil when a and b are equal.
func unifiedDiff(a, b []string) []string {
	var out []string
	for _, group := range grouped(opcodes(a, b), 1) {
		if out == nil {
			out = append(out, "--- ", "+++ ")
		}
		first, last := group[0], group[len(group)-1]
		out = append(out, fmt.Sprintf("@@ -%s +%s @@", lineRange(first.i1, last.i2), lineRange(first.j1, last.j2)))
		for _, op := range group {
			if op.tag == '=' {
				for _, line := range a[op.i1:op.i2] {
					out = append(out, " "+line)
				}
				continue
			}
			for _, line := range a[op.i1:op.i2] {
				out = append(out, "-"+line)
			}
			for _, line := range b[op.j1:op.j2] {
				out = append(out, "+"+line)
			}
		}
	}
	return out
}

// opcodes ports SequenceMatcher.get_opcodes over the pairs of a longest common subsequence.
func opcodes(a, b []string) []opcode {
	type pair struct{ i, j int }
	var pairs []pair
	// shortcut: plans of more than about 2,000 nodes on each side are shown as replaced whole; Hirschberg's
	// algorithm would pair them in linear space if such plans need a finer diff.
	if (len(a)+1)*(len(b)+1) <= maxCells {
		// lcs[i][j] is the length of the longest common subsequence of a[i:] and b[j:].
		lcs := make([][]int32, len(a)+1)
		for i := range lcs {
			lcs[i] = make([]int32, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		for i, j := 0, 0; i < len(a) && j < len(b); {
			switch {
			case a[i] == b[j]:
				pairs = append(pairs, pair{i, j})
				i, j = i+1, j+1
			case lcs[i+1][j] >= lcs[i][j+1]:
				i++
			default:
				j++
			}
		}
	}
	pairs = append(pairs, pair{len(a), len(b)}) // the sentinel, as in get_matching_blocks

	var codes []opcode
	i, j := 0, 0
	for k := 0; k < len(pairs); {
		start := k
		for k+1 < len(pairs)-1 && pairs[k+1].i == pairs[k].i+1 && pairs[k+1].j == pairs[k].j+1 {
			k++
		}
		ai, bj, size := pairs[start].i, pairs[start].j, k-start+1
		if k == len(pairs)-1 {
			size = 0
		}
		switch {
		case i < ai && j < bj:
			codes = append(codes, opcode{'r', i, ai, j, bj})
		case i < ai:
			codes = append(codes, opcode{'-', i, ai, j, bj})
		case j < bj:
			codes = append(codes, opcode{'+', i, ai, j, bj})
		}
		i, j = ai+size, bj+size
		if size > 0 {
			codes = append(codes, opcode{'=', ai, i, bj, j})
		}
		k++
	}
	return codes
}

// grouped ports SequenceMatcher.get_grouped_opcodes: the changes with n lines of context around them.
func grouped(codes []opcode, n int) [][]opcode {
	if len(codes) == 0 {
		codes = []opcode{{'=', 0, 1, 0, 1}}
	}
	if c := &codes[0]; c.tag == '=' {
		c.i1, c.j1 = max(c.i1, c.i2-n), max(c.j1, c.j2-n)
	}
	if c := &codes[len(codes)-1]; c.tag == '=' {
		c.i2, c.j2 = min(c.i2, c.i1+n), min(c.j2, c.j1+n)
	}
	var groups [][]opcode
	var group []opcode
	for _, c := range codes {
		if c.tag == '=' && c.i2-c.i1 > 2*n {
			group = append(group, opcode{'=', c.i1, min(c.i2, c.i1+n), c.j1, min(c.j2, c.j1+n)})
			groups = append(groups, group)
			group = nil
			c.i1, c.j1 = max(c.i1, c.i2-n), max(c.j1, c.j2-n)
		}
		group = append(group, c)
	}
	if len(group) > 0 && (len(group) != 1 || group[0].tag != '=') {
		groups = append(groups, group)
	}
	return groups
}

// lineRange ports difflib._format_range_unified.
func lineRange(start, stop int) string {
	beginning, length := start+1, stop-start
	switch length {
	case 1:
		return fmt.Sprint(beginning)
	case 0:
		beginning--
	}
	return fmt.Sprintf("%d,%d", beginning, length)
}
