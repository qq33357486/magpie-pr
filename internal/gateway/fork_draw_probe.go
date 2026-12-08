package gateway

// fork(2026-12-08): 生图候选的探询规则, drawOnAccounts 里代替上游的 probeOne
// (#1799)。
//
// probeOne 在两个以上候选都休息时只留"最早恢复"的那一个, 其余丢掉。ChatGPT
// 账号的文本额度和生图额度却是两套: 文本周窗口用完(上游 429 "usage limit
// has been reached", 整个账号记成 quota 休息到周重置)之后生图照常。两个号都
// 被文本周限坐冷时, probeOne 只留下周重置早的那个, 另一个在进 drawLaneOrder
// 之前就被丢掉; 留下的号生图 lane 一冷却, 候选里就一个不剩(2026-12-06 起线上
// 生图 424:1 落在一号上; 那号的生图额度耗尽后, 另一号的其实还在, 却一次没被
// 问过, 请求几毫秒内被回 429 cooling down on every account)。
//
// 规则: "仅仅因为文本额度用完而坐冷"的候选留下, 原地不动——画不画由它自己的
// 生图 lane 说了算(drawLaneOrder, 冷却表 drawRest); 其余候选一律照 probeOne
// 对待: 不在休息的全留, 休息的只留最早恢复的一个(并列取先出现的)。文本侧的
// 休息一个都不解除(文本确实用完了), 文本路径的选号也不受影响(decide.go、
// decide_group.go 仍用 probeOne)。

// forkTextQuotaAlone says whether c sits out for its text quota alone: a
// ChatGPT account resting as a whole on a quota refusal, whose drawing
// model itself doesn't rest. Its images refused, the model rests too
// (restDrawer) beside its lane cooling (benchedDrawing): the account is
// then a resting one like any other, not this one to keep.
func forkTextQuotaAlone(c candidate) bool {
	if !drawsCodex(c.p) {
		return false
	}
	r, ok := restOf(c.restKey())
	if !ok || r.Why != failQuota {
		return false
	}
	_, model := restOf(c.restID())
	return !model
}

// forkDrawProbe is probeOne for a drawing's candidates, in their own order:
// every account sitting out for its text quota alone stays where it stood,
// and every other candidate is had as probeOne has it — the ready ones
// all, and of the resting ones the one back soonest. With no such account
// among them it is probeOne(cs) itself.
func forkDrawProbe(cs []candidate) []candidate {
	if len(cs) < 2 {
		return cs
	}
	alone := make([]bool, len(cs))
	kept := 0
	for i, c := range cs {
		if alone[i] = forkTextQuotaAlone(c); alone[i] {
			kept++
		}
	}
	if kept == 0 {
		return probeOne(cs)
	}
	// the others go to probeOne on their own, each carrying the place it
	// holds here in rank, which probeOne reads of nothing
	others := make([]candidate, 0, len(cs)-kept)
	for i, c := range cs {
		if !alone[i] {
			c.rank = i + 1
			others = append(others, c)
		}
	}
	asked, _ := probeLeft(others)
	out := make([]candidate, 0, kept+len(asked))
	a := 0
	for i, c := range cs {
		if alone[i] || a < len(asked) && asked[a].rank == i+1 {
			out = append(out, c)
			if !alone[i] {
				a++
			}
		}
	}
	if a != len(asked) {
		// probeOne no longer hands the others back each at its own place:
		// nothing is cut on a guess of what it kept, and its rule holds
		// for the whole as it did before the fork kept any
		return probeOne(cs)
	}
	return out
}
