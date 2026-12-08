package gateway

// fork(2026-12-08): 生图候选的探询规则(fork_draw_probe.go)。
//
// 上游 #1799 的 probeOne 在两个以上候选都休息时只留"最早恢复"的一个。ChatGPT
// 账号的文本额度和生图额度是两套: 文本周窗口用完把整个账号记成 quota 休息
// 之后, 生图照常。两个号都被文本周限坐冷时, probeOne 只留下周重置早的那个,
// 另一个在进 drawLaneOrder 之前就被丢掉; 留下的号生图 lane 一冷却, 候选里就
// 一个不剩(2026-12-06 起线上生图 424:1 落在一号上, 另一号的生图额度还在)。

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// restDrawProbe rests c as a whole (model false) or its drawing model alone
// (model true) until when, for why and by: what a refusal records, written
// straight into the table a failure would have put it in.
func restDrawProbe(c candidate, why, by string, until time.Time, model bool) {
	id := c.restKey()
	if model {
		id = c.restID()
	}
	restingUntil.Lock()
	restingUntil.m[id] = until
	restingUntil.note[id] = Rest{Why: why, Status: http.StatusTooManyRequests, By: by, Key: id}
	restingUntil.Unlock()
}

// forkTextQuotaRest rests c's account as a whole until its weekly window
// resets, for its text quota: the 429 "usage limit has been reached" with
// its reset in it (By "resets"). Its drawing is not touched.
func forkTextQuotaRest(c candidate, until time.Time) {
	restDrawProbe(c, failQuota, "resets", until, false)
}

// forkDrawAccounts is the codex provider's two accounts by the backend's
// chatgpt-account-id, as their drawing candidates stand: the one Codex is
// signed in to (acct-1) and its spare (acct-2).
func forkDrawAccounts(t *testing.T, s *Server) map[string]candidate {
	t.Helper()
	p, err := provider.Find("codex")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]candidate{}
	for _, c := range s.candidates(p.Alone(), "gpt-image-2", provider.Chat) {
		if c.p.Account == nil {
			continue
		}
		switch c.p.Account.User {
		case "me@example.com":
			by["acct-1"] = c
		case "spare@example.com":
			by["acct-2"] = c
		}
	}
	if len(by) != 2 {
		t.Fatalf("%d of the codex provider's two accounts among its drawing candidates", len(by))
	}
	return by
}

// forkCleanLanes lifts both accounts' drawing lanes when the test ends: a
// lane a refusal cooled here would hold the next test's drawing back.
func forkCleanLanes(t *testing.T, accts map[string]candidate) {
	t.Helper()
	t.Cleanup(func() {
		drawRest.Lock()
		for _, c := range accts {
			delete(drawRest.until, drawLaneKeyOf(c.p))
		}
		drawRest.Unlock()
	})
}

// forkTextSpent is the production shape of 2026-12-06 on: both accounts'
// text weekly window is spent, each resting as a whole until its reset,
// acct-1's twenty minutes before acct-2's.
func forkTextSpent(accts map[string]candidate) {
	now := time.Now()
	forkTextQuotaRest(accts["acct-1"], now.Add(30*time.Minute))
	forkTextQuotaRest(accts["acct-2"], now.Add(50*time.Minute))
}

// forkDrawBackend stands in for the ChatGPT backend's images API: it notes
// the accounts asked, and answers a picture, or the usage-limit refusal to
// each account refused names.
func forkDrawBackend(t *testing.T, refused map[string]bool) func() []string {
	t.Helper()
	var mu sync.Mutex
	var tried []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		id := r.Header.Get("chatgpt-account-id")
		mu.Lock()
		tried = append(tried, id)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if refused[id] {
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"plus","resets_in_seconds":7200}}`)
			return
		}
		io.WriteString(w, `{"created":1,"data":[{"b64_json":"`+base64.StdEncoding.EncodeToString(pngBytes)+`"}],"usage":{"input_tokens":5,"output_tokens":196}}`)
	}))
	t.Cleanup(up.Close)
	was := provider.CodexBase
	provider.CodexBase = up.URL + "/backend-api/codex"
	t.Cleanup(func() { provider.CodexBase = was })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), tried...)
	}
}

// Both accounts rest for their text quota and acct-1's lane is cooling: the
// drawing goes to acct-2, whose lane is back. Before, probeOne kept acct-1
// alone of the two — its rest ends first — and the drawing was refused 429,
// "cooling down on every account", with nobody asked, while acct-2 could
// draw.
func TestCodexDrawAsksTheAccountBenchedByTextQuotaAlone(t *testing.T) {
	codexSignedIn(t, "spare@example.com")
	asked := forkDrawBackend(t, nil)
	s := New()
	accts := forkDrawAccounts(t, s)
	forkCleanLanes(t, accts)
	forkTextSpent(accts)
	coolDrawLane(drawLaneKeyOf(accts["acct-1"].p), time.Now().Add(time.Hour))

	code, a, raw := postImages(t, s, "/v1/images/generations", "application/json", `{"prompt":"a magpie"}`)
	if code != http.StatusOK || len(a.Data) != 1 {
		t.Fatalf("%d %s", code, raw)
	}
	if got := strings.Join(asked(), ","); got != "acct-2" {
		t.Fatalf("asked %q, want acct-2 alone: acct-1's lane is cooling, and a text quota rest benches no drawing", got)
	}
}

// Both lanes cooling — acct-2's images were refused too: the drawing is
// refused 429 once it has asked acct-2 and then acct-1 behind it, and the
// next drawing asks no upstream at all.
func TestCodexDrawBothLanesCoolingAsksNoUpstream(t *testing.T) {
	codexSignedIn(t, "spare@example.com")
	asked := forkDrawBackend(t, map[string]bool{"acct-1": true, "acct-2": true})
	s := New()
	accts := forkDrawAccounts(t, s)
	forkCleanLanes(t, accts)
	forkTextSpent(accts)
	coolDrawLane(drawLaneKeyOf(accts["acct-1"].p), time.Now().Add(time.Hour))

	code, _, raw := postImages(t, s, "/v1/images/generations", "application/json", `{"prompt":"a magpie"}`)
	if code != http.StatusTooManyRequests {
		t.Fatalf("every lane refused: %d %s", code, raw)
	}
	if got := strings.Join(asked(), ","); got != "acct-2,acct-1" {
		t.Fatalf("asked %q, want acct-2, whose lane is back, then acct-1 behind it", got)
	}

	code, _, raw = postImages(t, s, "/v1/images/generations", "application/json", `{"prompt":"a magpie"}`)
	if code != http.StatusTooManyRequests || !strings.Contains(raw, "cooling down on every account") {
		t.Fatalf("both lanes cooling: %d %s", code, raw)
	}
	if got := strings.Join(asked(), ","); got != "acct-2,acct-1" {
		t.Fatalf("asked %q again: two cooling lanes are asked by no one", got)
	}
}

// drawProbeCand is a drawing candidate of an account — a ChatGPT one (pool
// "codex"), or one of another agent's — by its user; drawProbeKey is a key
// provider's, by the name its key rests by. Each is named for the tests by
// the first part of the user, or by the key's name.
func drawProbeCand(pool, user string) candidate {
	c := candidate{p: provider.Provider{ID: pool}, model: "gpt-image-2", rest: pool}
	if user == "" {
		return c
	}
	c.p.Responses = "https://example.invalid"
	c.p.Account = &provider.Account{Agent: pool, User: user}
	c.rest, _, _ = strings.Cut(user, "@")
	return c
}

func drawProbeKey(name string) candidate {
	return candidate{p: provider.Provider{ID: "relay"}, model: "gpt-image-2", rest: name}
}

// probeNames is the candidates by the names the two above gave them.
func probeNames(cs []candidate) string {
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i] = c.rest
	}
	return strings.Join(names, " ")
}

// The production shape of 2026-12-06 on: both ChatGPT accounts rest as a
// whole, their text weekly window spent, one reset twenty minutes after the
// other's. Each stays where it stood, alone or beside an account that is
// ready: probeOne cut them to the one back soonest.
func TestForkDrawProbeKeepsAnAccountBenchedByTextQuotaAlone(t *testing.T) {
	fresh(t)
	now := time.Now()
	late, soon, ready := drawProbeCand("codex", "late@example.com"), drawProbeCand("codex", "soon@example.com"), drawProbeCand("codex", "ready@example.com")
	forkTextQuotaRest(late, now.Add(50*time.Minute))
	forkTextQuotaRest(soon, now.Add(30*time.Minute))
	for _, cs := range [][]candidate{
		{late, soon},
		{soon, late},
		{late, soon, ready},
		{ready, late, soon},
		{late, ready, soon},
	} {
		if got, want := probeNames(forkDrawProbe(cs)), probeNames(cs); got != want {
			t.Errorf("%s: kept %q, want every account where it stood", probeNames(cs), got)
		}
	}
}

// Any other rest is probeOne's to cut as before (#1799): of two resting,
// only the one back soonest stays, beside those ready — a rest for another
// reason, the drawing model's own, a key's, another agent's account's; and
// an account kept beside them takes no turn away from that choice.
func TestForkDrawProbeLeavesEveryOtherRestToProbeOne(t *testing.T) {
	three := func(pool string) []candidate {
		return []candidate{drawProbeCand(pool, "late@example.com"), drawProbeCand(pool, "soon@example.com"), drawProbeCand(pool, "ready@example.com")}
	}
	type aRest struct {
		i       int
		why, by string
		in      time.Duration
		model   bool
	}
	for _, c := range []struct {
		name  string
		cs    []candidate
		rests []aRest
		want  string
	}{
		{
			name: "a rest for another reason",
			cs:   three("codex"),
			rests: []aRest{
				{0, failOther, "cooldown", 50 * time.Minute, false},
				{1, failOther, "cooldown", 30 * time.Minute, false},
			},
			want: "soon ready",
		},
		{
			name: "the drawing model's own rest",
			cs:   three("codex"),
			rests: []aRest{
				{0, failQuota, "resets", 50 * time.Minute, false},
				{1, failQuota, "resets", 30 * time.Minute, false},
				{0, failQuota, "resets", time.Hour, true},
				{1, failQuota, "resets", time.Hour, true},
			},
			want: "soon ready",
		},
		{
			name: "beside one kept",
			cs:   []candidate{drawProbeCand("codex", "kept@example.com"), drawProbeCand("codex", "late@example.com"), drawProbeCand("codex", "soon@example.com")},
			rests: []aRest{
				{0, failQuota, "resets", 10 * time.Minute, false},
				{1, failQuota, "resets", 50 * time.Minute, false},
				{2, failQuota, "resets", 30 * time.Minute, false},
				{1, failQuota, "resets", time.Hour, true},
				{2, failQuota, "resets", time.Hour, true},
			},
			want: "kept soon",
		},
		{
			name: "a key provider",
			cs:   []candidate{drawProbeKey("late"), drawProbeKey("soon"), drawProbeKey("ready")},
			rests: []aRest{
				{0, failQuota, "resets", 50 * time.Minute, false},
				{1, failQuota, "resets", 30 * time.Minute, false},
			},
			want: "soon ready",
		},
		{
			name: "an account of another agent",
			cs:   three("copilot"),
			rests: []aRest{
				{0, failQuota, "resets", 50 * time.Minute, false},
				{1, failQuota, "resets", 30 * time.Minute, false},
			},
			want: "soon ready",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			fresh(t)
			now := time.Now()
			for _, r := range c.rests {
				restDrawProbe(c.cs[r.i], r.why, r.by, now.Add(r.in), r.model)
			}
			if got := probeNames(forkDrawProbe(c.cs)); got != c.want {
				t.Fatalf("kept %q, want %q", got, c.want)
			}
		})
	}
}

// With no account sitting out for its text quota alone among them, it is
// probeOne itself: none resting, one, three with two tying, the drawing
// models alone, two accounts resting for something else, a lone one, none.
func TestForkDrawProbeIsProbeOneWhenNoneIsKept(t *testing.T) {
	fresh(t)
	cs := []candidate{drawProbeKey("a"), drawProbeKey("b"), drawProbeKey("c"), drawProbeKey("d"), drawProbeKey("e")}
	now := time.Now()
	for _, step := range []func(){
		func() {},
		func() { restDrawProbe(cs[1], failOther, "cooldown", now.Add(4*time.Minute), false) },
		func() {
			restDrawProbe(cs[3], failOther, "cooldown", now.Add(2*time.Minute), false)
			restDrawProbe(cs[4], failQuota, "resets", now.Add(2*time.Minute), false)
		},
	} {
		step()
		if got, want := probeNames(forkDrawProbe(cs)), probeNames(probeOne(cs)); got != want {
			t.Errorf("keys: kept %q, probeOne keeps %q", got, want)
		}
	}
	models := []candidate{drawProbeCand("codex", "late@example.com"), drawProbeCand("codex", "soon@example.com")}
	restDrawProbe(models[0], failQuota, "resets", now.Add(50*time.Minute), true)
	restDrawProbe(models[1], failQuota, "resets", now.Add(30*time.Minute), true)
	if got, want := probeNames(forkDrawProbe(models)), probeNames(probeOne(models)); got != want || got != "soon" {
		t.Errorf("the models alone resting: kept %q, probeOne keeps %q", got, want)
	}
	accounts := []candidate{drawProbeCand("codex", "late@example.com"), drawProbeCand("codex", "soon@example.com")}
	restDrawProbe(accounts[0], failOther, "cooldown", now.Add(50*time.Minute), false)
	restDrawProbe(accounts[1], failRate, "retry-after", now.Add(30*time.Minute), false)
	if got, want := probeNames(forkDrawProbe(accounts)), probeNames(probeOne(accounts)); got != want || got != "soon" {
		t.Errorf("accounts resting for something else: kept %q, probeOne keeps %q", got, want)
	}
	if got := probeNames(forkDrawProbe(cs[1:2])); got != "b" {
		t.Errorf("a lone candidate: kept %q, want b", got)
	}
	if got := forkDrawProbe(nil); got != nil {
		t.Errorf("no candidate: kept %v", got)
	}
}

// An account kept changes nothing for the others: what stays of them is
// what probeOne keeps of them alone, each where it stood — the soonest of
// two resting, the first of them on a tie — whether the kept account's own
// rest ends before theirs or after.
func TestForkDrawProbeHasTheOthersAsProbeOneAloneDoes(t *testing.T) {
	fresh(t)
	now := time.Now()
	a, b := drawProbeCand("codex", "a@example.com"), drawProbeCand("codex", "b@example.com")
	k1, k2, k3 := drawProbeKey("k1"), drawProbeKey("k2"), drawProbeKey("k3")
	forkTextQuotaRest(a, now.Add(10*time.Minute))
	forkTextQuotaRest(b, now.Add(40*time.Minute))
	cs := []candidate{k1, a, k2, b, k3}
	for _, step := range []struct {
		rest func()
		want string
	}{
		{func() {}, "k1 a k2 b k3"},
		{func() { restDrawProbe(k2, failOther, "cooldown", now.Add(20*time.Minute), false) }, "k1 a k2 b k3"},
		{func() { restDrawProbe(k3, failOther, "cooldown", now.Add(10*time.Minute), false) }, "k1 a b k3"},
		{func() { restDrawProbe(k3, failOther, "cooldown", now.Add(20*time.Minute), false) }, "k1 a k2 b"},
	} {
		step.rest()
		got := forkDrawProbe(cs)
		if have := probeNames(got); have != step.want {
			t.Errorf("kept %q, want %q", have, step.want)
		}
		var ofGot, alone []string
		for _, c := range got {
			if !forkTextQuotaAlone(c) {
				ofGot = append(ofGot, c.rest)
			}
		}
		for _, c := range probeOne([]candidate{k1, k2, k3}) {
			alone = append(alone, c.rest)
		}
		if strings.Join(ofGot, " ") != strings.Join(alone, " ") {
			t.Errorf("of the others kept %q, probeOne alone keeps %q", ofGot, alone)
		}
	}
}
