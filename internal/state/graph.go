package state

import (
	"fmt"
	"strings"
)

const graphTextLimit = 120

// WorkflowGraph is a read-only view of the persisted validated plan, task
// statuses, dependency joins, eligible/parallel-ready tasks, and any pending
// checkpoint. It never exposes operator tokens, subject hashes, or free-text
// fields beyond redacted and truncated titles, errors, and checkpoint summary.
type WorkflowGraph struct {
	Workflow      GraphWorkflow `json:"workflow"`
	Nodes         []GraphNode   `json:"nodes"`
	Edges         []GraphEdge   `json:"edges"`
	ReadyNow      []string      `json:"ready_now"`
	ParallelReady []string      `json:"parallel_ready"`
	Joins         []string      `json:"joins"`
	Pending       *GraphPending `json:"pending_checkpoint,omitempty"`
	Limitations   []string      `json:"limitations"`
}

type GraphWorkflow struct {
	ID             string `json:"id"`
	Name           string `json:"name,omitempty"`
	Status         string `json:"status"`
	PlanRevision   int    `json:"plan_revision"`
	ApprovalPolicy string `json:"approval_policy,omitempty"`
	Origin         string `json:"origin,omitempty"`
	Issue          string `json:"issue,omitempty"`
}

type GraphNode struct {
	Key               string   `json:"key"`
	Title             string   `json:"title,omitempty"`
	Skill             string   `json:"skill"`
	Status            string   `json:"status"`
	Revision          int      `json:"plan_revision"`
	Attempts          int      `json:"attempts,omitempty"`
	ResultStatus      string   `json:"result_status,omitempty"`
	Mutating          bool     `json:"mutating"`
	HighImpact        bool     `json:"high_impact,omitempty"`
	DependsOn         []string `json:"depends_on"`
	Seed              bool     `json:"seed,omitempty"`
	Candidate         bool     `json:"candidate,omitempty"`
	DependencyReady   bool     `json:"dependency_ready,omitempty"`
	Ready             bool     `json:"ready_now"`
	ParallelReady     bool     `json:"parallel_ready,omitempty"`
	Join              bool     `json:"join,omitempty"`
	JoinSize          int      `json:"join_size,omitempty"`
	PendingCheckpoint string   `json:"pending_checkpoint,omitempty"`
	Error             string   `json:"error,omitempty"`
}

// GraphEdge points from a prerequisite task to the dependent task.
type GraphEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type GraphPending struct {
	Kind         string `json:"kind"`
	ApprovalKind string `json:"approval_kind,omitempty"`
	Task         string `json:"task,omitempty"`
	Revision     int    `json:"revision,omitempty"`
	Round        int    `json:"round,omitempty"`
	Summary      string `json:"summary,omitempty"`
}

// BuildGraph derives the graph from persisted state. redact is applied before
// truncation to every free-text field copied from state.
func BuildGraph(st *State, redact func(string) string) WorkflowGraph {
	if redact == nil {
		redact = func(s string) string { return s }
	}
	text := func(s string) string {
		r := []rune(escapeControl(redact(s)))
		if len(r) > graphTextLimit {
			r = append(r[:graphTextLimit], '…')
		}
		return string(r)
	}
	g := WorkflowGraph{
		Workflow: GraphWorkflow{
			ID:             st.ID,
			Name:           text(st.Name),
			Status:         string(st.Status),
			PlanRevision:   st.PlanRevision,
			ApprovalPolicy: st.ApprovalPolicy,
			Origin:         st.Origin,
		},
		Nodes: []GraphNode{}, Edges: []GraphEdge{},
		ReadyNow: []string{}, ParallelReady: []string{}, Joins: []string{},
		Limitations: []string{},
	}
	if st.Issue != nil {
		g.Workflow.Issue = st.Issue.RefString()
	}

	var candidate []TaskSpec
	if st.Pending != nil && st.Pending.Kind == "approval" && st.Pending.ApprovalKind == ApprovalPlan &&
		len(st.CandidatePlan) > 0 && (st.Pending.Revision == 0 || st.Pending.Revision == st.PlanRevision) {
		candidate = st.CandidatePlan
	}

	type plannedNode struct {
		task      TaskState
		candidate bool
	}
	var ordered []plannedNode
	seen := map[string]bool{}
	for _, t := range st.SeedTasks() {
		if seen[t.Spec.Key] {
			continue
		}
		seen[t.Spec.Key] = true
		ordered = append(ordered, plannedNode{task: t})
	}
	for _, t := range st.CurrentPlanTasks() {
		if seen[t.Spec.Key] {
			continue
		}
		seen[t.Spec.Key] = true
		ordered = append(ordered, plannedNode{task: t})
	}
	for _, spec := range candidate {
		if seen[spec.Key] {
			continue
		}
		seen[spec.Key] = true
		ordered = append(ordered, plannedNode{task: TaskState{Spec: spec, Status: TaskPending, Revision: st.PlanRevision}, candidate: true})
	}

	actualByKey := map[string]*TaskState{}
	for i := range st.Tasks {
		actualByKey[st.Tasks[i].Spec.Key] = &st.Tasks[i]
	}
	seedIncomplete := false
	for _, t := range st.SeedTasks() {
		if t.Status != TaskDone {
			seedIncomplete = true
			break
		}
	}
	dispatchable := st.Status == StatusRunning && st.Pending == nil

	pendingLabel := ""
	if st.Pending != nil {
		pendingLabel = text(pendingCheckpointLabel(st.Pending))
		g.Pending = &GraphPending{
			Kind:         st.Pending.Kind,
			ApprovalKind: st.Pending.ApprovalKind,
			Task:         st.Pending.Task,
			Revision:     st.Pending.Revision,
			Round:        st.Pending.Round,
			Summary:      text(st.Pending.Summary),
		}
	}

	for _, pn := range ordered {
		t := pn.task
		dependsOn := append([]string{}, t.Spec.DependsOn...)
		node := GraphNode{
			Key: t.Spec.Key, Title: text(t.Spec.Title), Skill: t.Spec.Skill,
			Status: string(t.Status), Revision: t.Revision, Attempts: t.Attempts,
			ResultStatus: t.ResultStatus, Mutating: t.Spec.Mutating, HighImpact: t.Spec.HighImpact,
			DependsOn: dependsOn, Seed: isSeedKey(t.Spec.Key), Candidate: pn.candidate,
			Error: text(t.LastError),
		}
		if len(dependsOn) > 1 {
			node.Join = true
			node.JoinSize = len(dependsOn)
			g.Joins = append(g.Joins, node.Key)
		}
		if !pn.candidate {
			depsOK := true
			for _, dep := range dependsOn {
				d := actualByKey[dep]
				if d == nil || d.Status != TaskDone {
					depsOK = false
					break
				}
			}
			if seedIncomplete && !isSeedKey(t.Spec.Key) {
				depsOK = false
			}
			node.DependencyReady = depsOK
			node.Ready = dispatchable && t.Status == TaskPending && depsOK
			node.ParallelReady = node.Ready && !t.Spec.Mutating && !t.Spec.HighImpact && !taskApprovalRequired(st.ApprovalPolicy, t)
			if node.Ready {
				g.ReadyNow = append(g.ReadyNow, node.Key)
			}
			if node.ParallelReady {
				g.ParallelReady = append(g.ParallelReady, node.Key)
			}
		}
		if st.Pending != nil && st.Pending.Task == node.Key && pendingLabel != "" {
			node.PendingCheckpoint = pendingLabel
		}
		for _, dep := range dependsOn {
			g.Edges = append(g.Edges, GraphEdge{From: dep, To: node.Key})
		}
		g.Nodes = append(g.Nodes, node)
	}

	g.Limitations = append(g.Limitations,
		"Derived from the persisted validated plan and task state; dependency edges show required ordering, not observed execution.",
		"ready_now and parallel_ready are computed from persisted statuses, completed dependencies, seed completion, pending checkpoints, and the persisted approval policy; they show eligibility, not dispatched or observed execution.",
		"parallel_ready tasks are read-only, non-high-impact tasks and eligible for a read-only batch of at most two; mutating, high-impact, or approval-requiring tasks run exclusively.",
	)
	if st.Status != StatusRunning {
		g.Limitations = append(g.Limitations, fmt.Sprintf("Workflow status is %s: ready_now lists only tasks dispatchable while running; dependency-ready tasks remain pending until resumed.", st.Status))
	}
	if st.Pending != nil {
		g.Limitations = append(g.Limitations, "A pending approval or clarification checkpoint blocks task dispatch until it is resolved.")
	}
	if len(candidate) > 0 {
		g.Limitations = append(g.Limitations, "Candidate plan tasks are validated but awaiting plan approval; they are shown as pending and have not executed.")
	}
	if st.PlanRevision > 1 {
		g.Limitations = append(g.Limitations, fmt.Sprintf("Plan revision %d is shown; tasks removed by earlier replans are not part of this graph.", st.PlanRevision))
	}
	if st.Origin != OriginRealProvider {
		g.Limitations = append(g.Limitations, fmt.Sprintf("Origin is %s: this workflow is not real agent execution.", st.Origin))
	}
	return g
}

func taskApprovalRequired(policy string, task TaskState) bool {
	switch strings.TrimSpace(policy) {
	case "", "standard", "bounded_autonomous":
		return task.Spec.HighImpact
	case "strict":
		return true
	default:
		return true
	}
}

func pendingCheckpointLabel(p *Pending) string {
	if p == nil {
		return ""
	}
	return checkpointLabel(p.Kind, p.ApprovalKind, p.Round, p.Revision)
}

func graphPendingLabel(p *GraphPending) string {
	if p == nil {
		return ""
	}
	return checkpointLabel(p.Kind, p.ApprovalKind, p.Round, p.Revision)
}

func checkpointLabel(kind, approvalKind string, round, revision int) string {
	label := kind
	if kind == "approval" && approvalKind != "" {
		label += "/" + approvalKind
	}
	if round > 0 {
		label += fmt.Sprintf("/round-%d", round)
	}
	if revision > 0 {
		label += fmt.Sprintf("@r%d", revision)
	}
	return label
}

var mermaidEscaper = strings.NewReplacer(
	"&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;",
	"\n", " ", "\r", " ", "\t", " ",
)

func mermaidLabel(s string) string {
	return mermaidEscaper.Replace(escapeControl(s))
}

func graphNodeLabel(n GraphNode) string {
	head := n.Key
	if n.Title != "" {
		head += ": " + n.Title
	}
	parts := []string{head, n.Skill}
	if n.Mutating {
		parts = append(parts, "mutating")
	} else {
		parts = append(parts, "read-only")
	}
	parts = append(parts, "status="+n.Status, fmt.Sprintf("rev=%d", n.Revision))
	if n.Candidate {
		parts = append(parts, "candidate")
	}
	if n.Join {
		parts = append(parts, fmt.Sprintf("join x%d", n.JoinSize))
	}
	switch {
	case n.ParallelReady:
		parts = append(parts, "parallel-ready")
	case n.Ready:
		parts = append(parts, "ready")
	case n.DependencyReady && n.Status == string(TaskPending):
		parts = append(parts, "dependency-ready")
	}
	if n.PendingCheckpoint != "" {
		parts = append(parts, "checkpoint="+n.PendingCheckpoint)
	}
	if n.Error != "" {
		parts = append(parts, "error="+n.Error)
	}
	return strings.Join(parts, " | ")
}

// RenderGraphMermaid formats the graph as portable Mermaid flowchart text with
// escaped labels and explicit readiness/join annotations.
func RenderGraphMermaid(g WorkflowGraph) string {
	var b strings.Builder
	b.WriteString("flowchart TD\n")
	fmt.Fprintf(&b, "  %%%% workflow %s status=%s plan_revision=%d\n", mermaidLabel(g.Workflow.ID), mermaidLabel(g.Workflow.Status), g.Workflow.PlanRevision)
	if g.Pending != nil {
		fmt.Fprintf(&b, "  %%%% pending checkpoint %s task=%s revision=%d\n", mermaidLabel(graphPendingLabel(g.Pending)), mermaidLabel(g.Pending.Task), g.Pending.Revision)
	}
	if len(g.ReadyNow) > 0 {
		fmt.Fprintf(&b, "  %%%% ready_now (eligibility from persisted statuses; not observed execution): %s\n", mermaidLabel(strings.Join(g.ReadyNow, ", ")))
	} else {
		b.WriteString("  %% ready_now (eligibility from persisted statuses; not observed execution): none\n")
	}
	if len(g.ParallelReady) > 0 {
		fmt.Fprintf(&b, "  %%%% parallel_ready (read-only batch candidates; not observed concurrency): %s\n", mermaidLabel(strings.Join(g.ParallelReady, ", ")))
	} else {
		b.WriteString("  %% parallel_ready (read-only batch candidates; not observed concurrency): none\n")
	}
	if len(g.Joins) > 0 {
		fmt.Fprintf(&b, "  %%%% joins: %s\n", mermaidLabel(strings.Join(g.Joins, ", ")))
	} else {
		b.WriteString("  %% joins: none\n")
	}
	ids := map[string]string{}
	for i, n := range g.Nodes {
		id := fmt.Sprintf("n%d", i)
		ids[n.Key] = id
		fmt.Fprintf(&b, "  %s[\"%s\"]\n", id, mermaidLabel(graphNodeLabel(n)))
	}
	for _, e := range g.Edges {
		from, okFrom := ids[e.From]
		to, okTo := ids[e.To]
		if okFrom && okTo {
			fmt.Fprintf(&b, "  %s --> %s\n", from, to)
		}
	}
	return b.String()
}
