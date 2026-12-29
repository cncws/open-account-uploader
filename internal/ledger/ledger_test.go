package ledger

import (
	"os"
	"testing"
	"time"
)

func TestLedgerAppendReplayAndPermanentHistory(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return base }

	rec, err := l.Record(Record{RuleID: "r1", RuleName: "扫描件", SourcePath: `D:\a.pdf`, TargetPath: "p/a-1.pdf", State: Queued})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID == "" {
		t.Fatal("missing record id")
	}
	if _, err := l.Record(Record{ID: rec.ID, State: Uploading}); err != nil {
		t.Fatal(err)
	}
	if len(l.Active()) != 1 {
		t.Fatalf("active = %+v", l.Active())
	}
	if _, err := l.Record(Record{ID: rec.ID, State: Uploaded, SHA256: "abc"}); err != nil {
		t.Fatal(err)
	}
	if len(l.Active()) != 0 {
		t.Fatalf("active after terminal = %+v", l.Active())
	}
	hist := l.History()
	if len(hist) != 1 || hist[0].State != Uploaded || hist[0].SourcePath != `D:\a.pdf` {
		t.Fatalf("history = %+v", hist)
	}

	// 重新打开后历史仍在，且只保留最新一条。
	l2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := l2.History(); len(got) != 1 || got[0].State != Uploaded {
		t.Fatalf("replayed history = %+v", got)
	}
	if len(l2.Active()) != 0 {
		t.Fatalf("replayed active = %+v", l2.Active())
	}
}

func TestLedgerKeepsAllHistoryAndNeverClears(t *testing.T) {
	dir := t.TempDir()
	l, _ := Open(dir)
	for i := 0; i < 3; i++ {
		if _, err := l.Record(Record{RuleID: "r", SourcePath: "a.pdf", State: Uploaded}); err != nil {
			t.Fatal(err)
		}
	}
	hist := l.History()
	if len(hist) != 3 {
		t.Fatalf("history len = %d", len(hist))
	}
	raw, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("empty ledger file")
	}
	if s := l.Summary(); s.Total != 3 || s.OK != 3 {
		t.Fatalf("summary = %+v", s)
	}
}

func TestUnknownStaysActiveAndRetryMovesToHistory(t *testing.T) {
	l, _ := Open(t.TempDir())
	rec, err := l.Record(Record{RuleID: "r", SourcePath: "a.pdf", State: Unknown, Attempts: 1, Error: "timeout"})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Active()) != 1 {
		t.Fatalf("unknown should stay active")
	}
	if len(l.History()) != 0 {
		t.Fatalf("unknown in history")
	}
	if _, err := l.Record(Record{ID: rec.ID, State: Exists, Attempts: 2}); err != nil {
		t.Fatal(err)
	}
	if len(l.Active()) != 0 || len(l.History()) != 1 {
		t.Fatalf("retry not resolved: active=%v hist=%v", l.Active(), l.History())
	}
}

func TestQueryHistory(t *testing.T) {
	l, _ := Open(t.TempDir())
	_, _ = l.Record(Record{RuleID: "r", RuleName: "扫描件", SourcePath: `D:\扫描件\开户证明.pdf`, TargetPath: "p/开户证明-1.pdf", State: Uploaded})
	_, _ = l.Record(Record{RuleID: "r", RuleName: "公邮附件", SourcePath: `D:\公邮\补充材料.pdf`, TargetPath: "p/补充材料-2.pdf", State: Invalid, Error: "缺少 %%EOF"})
	if got := l.QueryHistory("all", ""); len(got) != 2 {
		t.Fatalf("all = %d", len(got))
	}
	if got := l.QueryHistory("ok", ""); len(got) != 1 || got[0].State != Uploaded {
		t.Fatalf("ok = %+v", got)
	}
	if got := l.QueryHistory("fail", "补充"); len(got) != 1 || got[0].RuleName != "公邮附件" {
		t.Fatalf("fail search = %+v", got)
	}
}
