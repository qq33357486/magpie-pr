package agent

// fork(2026-12-08): 上游 TestFolderVarsAreListed 扫源码找读到的环境变量,
// 不属于 agent 目录的记在 notAnAgent 表。fork 身份链的两个开关记在这里的
// init 里, 上游的 agentenv_test.go 保持原样——上游每往表里加一行, gofmt 会
// 重排整块, 此前因此冲突 3 次。

func init() {
	notAnAgent["FORK_CHAIN"] = "the fork's own switch for the codex identity chain (off turns it off), not an agent's folder"
	notAnAgent["FORK_SUMMARY_BUDGET"] = "the fork's own budget for glm-pressed compaction summaries, not an agent's folder"
}
