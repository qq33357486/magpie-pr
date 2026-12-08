package gateway

// fork(2026-12-08): gw1 读点回归——sealedCompactions 的原地快路径(上游
// f65cb853e,#8033)曾用裸 magpieCompaction 判断"自己封的",fork 写的 gw1: 被
// 当成别家封的(开着原生压缩的账号会把带 gw1 压缩的请求原样转发)。两种标记
// 都算自己封的,只有别家封的才报出来。

import (
	"slices"
	"testing"

	"github.com/yetone/magpie/internal/codexsummary"
)

func TestForkSealedCompactionsAreTheVendors(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","input":[
		{"type":"compaction","encrypted_content":"` + codexsummary.ForkEncrypted("the fork's summary") + `"},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
		{"type":"compaction_summary","encrypted_content":"` + magpieCompaction + `bWFnaWU="},
		{"type":"compaction","encrypted_content":"gAAA-vendor"}]}`)
	if got, want := sealedCompactions(body), []string{"gAAA-vendor"}; !slices.Equal(got, want) {
		t.Fatalf("sealedCompactions: %q, want %q", got, want)
	}
	alone := []byte(`{"input":[{"type":"compaction","encrypted_content":"` + codexsummary.ForkEncrypted("only ours") + `"}]}`)
	if got := sealedCompactions(alone); len(got) != 0 {
		t.Fatalf("a gw1 compaction alone: %q, want none", got)
	}
}
