package factory

import "github.com/sowerchurch/sower-ai-factory/internal/model"

func Agents() []model.Agent {
	return []model.Agent{
		{Name: "scout", Purpose: "Investigate the repository", Writes: []string{"handoff"}},
		{Name: "planner", Purpose: "Plan the requested change", Writes: []string{"specs/**", "handoff"}},
		{Name: "builder", Purpose: "Orchestrator implements with native specialists", Writes: []string{"repository", "handoff"}},
		{Name: "reviewer", Purpose: "Review the implementation", Writes: []string{"handoff"}},
		{Name: "documenter", Purpose: "Document the change", Writes: []string{"*.md", "docs/**", "app_docs/**", "handoff"}},
	}
}

func Workflows() []model.Workflow {
	return []model.Workflow{
		{Name: "prompt", Title: "Prompt", Description: "Run one factory stage through OMO Slim Orchestrator; no tests or commits"},
		{Name: "scout", Title: "Scout", Description: "Investigate and report; no tests or commits", Agents: []string{"scout"}},
		{Name: "plan", Title: "Plan", Description: "Write a plan and spec; no tests or commits", Agents: []string{"planner"}},
		{Name: "build", Title: "Build", Description: "Build with change gates; no deterministic tests or commits", Agents: []string{"builder"}},
		{Name: "quality", Title: "Quality", Description: "Run configured test and quality commands; no commits", NeedsTests: true, NeedsQuality: true},
		{Name: "plan_build", Title: "Plan and build", Description: "Plan and build, then commit; no deterministic tests", Agents: []string{"planner", "builder"}, Commits: true},
		{Name: "build_test", Title: "Build and test", Description: "Build, test and repair; no commit", Agents: []string{"builder"}, NeedsTests: true},
		{Name: "build_review", Title: "Build and review", Description: "Build, review and revise; no test command or commit", Agents: []string{"builder", "reviewer"}},
		{Name: "plan_build_test", Title: "Plan, build and test", Description: "Plan, build and test before committing", Agents: []string{"planner", "builder"}, Commits: true, NeedsTests: true},
		{Name: "plan_build_test_quality", Title: "Plan, build, test and quality", Description: "Plan and build; test and run quality before committing", Agents: []string{"planner", "builder"}, Commits: true, NeedsTests: true, NeedsQuality: true},
		{Name: "document", Title: "Document", Description: "Document the pinned diff; no tests or commit", Agents: []string{"documenter"}},
		{Name: "simple_sdlc", Title: "Simple SDLC", Description: "Plan, build, test, review and document in three commits; retest revisions", Agents: []string{"planner", "builder", "reviewer", "documenter"}, Commits: true, NeedsTests: true},
	}
}
