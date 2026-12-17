// Package graphviz turns a pipeline's dependency graph into a structured Graph
// and renders it as Graphviz DOT — `cgp -r graphviz pipeline.cgp` writes the DOT
// to stdout, ready for `dot -Tsvg`. The same Graph backs the HTML status report.
// Nodes are files (a target's outputs and inputs), edges point input → output;
// temp outputs (^) are dashed, source files (produced by no target) are notes.
package graphviz

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/plan"
)

// Node is a file in the dependency graph.
type Node struct {
	Name   string
	Temp   bool // a ^ temp output
	Source bool // produced by no target in the pipeline (a pipeline input)
}

// Edge points from an input file to an output file that depends on it.
type Edge struct{ From, To string }

// Graph is the concrete file dependency graph (loops/@{} already expanded).
type Graph struct {
	Nodes []Node
	Edges []Edge
}

// Build extracts the concrete dependency graph reachable from goals (empty ⇒ the
// program's @default, or its first target). The jobs, and the rule chosen to
// produce each output (wildcard instances included), come from plan.Graph — the
// same choices a build makes. Reserved targets (@pre/@post/…) and opportunistic
// (no-output) targets are not file nodes; a file produced by no reached job is
// a source.
func Build(p *eval.Program, goals []string) Graph {
	jobs := plan.Graph(p, plan.Options{Goals: goals})

	produced := map[string]bool{}
	temp := map[string]bool{}
	seen := map[string]bool{}
	var names []string
	note := func(f string) {
		if !seen[f] {
			seen[f] = true
			names = append(names, f)
		}
	}
	for _, g := range plan.Goals(p, goals) {
		note(g) // a goal with no producer is still drawn, as a source
	}
	var edges []Edge
	edgeSeen := map[string]bool{}
	for _, t := range jobs {
		for _, o := range t.Outputs {
			produced[o] = true
			if t.Temp[o] {
				temp[o] = true
			}
			note(o)
		}
		for _, in := range t.Inputs {
			note(in)
			for _, o := range t.Outputs {
				key := in + "\x00" + o
				if !edgeSeen[key] {
					edgeSeen[key] = true
					edges = append(edges, Edge{in, o})
				}
			}
		}
	}

	sort.Strings(names)
	g := Graph{Edges: edges}
	for _, n := range names {
		g.Nodes = append(g.Nodes, Node{Name: n, Temp: temp[n], Source: !produced[n]})
	}
	return g
}

// Run writes the DOT representation of the goal-reachable dependency graph to out.
func Run(p *eval.Program, goals []string, out io.Writer) error {
	_, err := io.WriteString(out, DOT(Build(p, goals)))
	return err
}

// DOT renders a Graph as Graphviz DOT text.
func DOT(g Graph) string {
	var b strings.Builder
	b.WriteString("digraph cgpipe {\n")
	b.WriteString("  rankdir=LR;\n")
	b.WriteString("  node [shape=box, style=rounded];\n")
	writeNodes(&b, "  ", g.Nodes)
	writeEdges(&b, "  ", g.Edges)
	b.WriteString("}\n")
	return b.String()
}

// writeNodes emits a graph's node declarations at the given indent: temp outputs
// are dashed, source files (no producer) are notes, others are plain boxes.
func writeNodes(b *strings.Builder, indent string, nodes []Node) {
	for _, n := range nodes {
		switch {
		case n.Temp:
			fmt.Fprintf(b, "%s%s [style=\"rounded,dashed\"];\n", indent, quote(n.Name))
		case n.Source:
			fmt.Fprintf(b, "%s%s [shape=note];\n", indent, quote(n.Name))
		default:
			fmt.Fprintf(b, "%s%s;\n", indent, quote(n.Name))
		}
	}
}

// writeEdges emits a graph's input → output edges at the given indent.
func writeEdges(b *strings.Builder, indent string, edges []Edge) {
	for _, e := range edges {
		fmt.Fprintf(b, "%s%s -> %s;\n", indent, quote(e.From), quote(e.To))
	}
}

// quote renders a DOT-safe quoted node id.
func quote(s string) string {
	return "\"" + strings.ReplaceAll(s, "\"", "\\\"") + "\""
}
