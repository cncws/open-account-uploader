package app

import (
	"errors"
	"image"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/cncws/open-account-uploader/internal/auth"
	"github.com/cncws/open-account-uploader/internal/config"
	"github.com/cncws/open-account-uploader/internal/ledger"
	"github.com/cncws/open-account-uploader/internal/task"
)

type memStore map[string]string

func (m memStore) Get(k string) (string, error) {
	v, ok := m[k]
	if !ok {
		return "", auth.ErrNotFound
	}
	return v, nil
}
func (m memStore) Set(k, v string) error { m[k] = v; return nil }
func (m memStore) Delete(k string) error { delete(m, k); return nil }

func newTestApp(t *testing.T) *App {
	t.Helper()
	a, err := newApp(Options{DataDir: t.TempDir(), Store: memStore{}, OpenBrowser: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func hasText(tt *ui.Tester, want string) bool {
	for _, s := range tt.Texts() {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}

func prepareProjectContext(t *testing.T, a *App) {
	t.Helper()
	if !a.updateConfig(func(c *config.Config) { c.DongdongUserID = "012345" }) {
		t.Fatal("save employee id failed")
	}
	a.projects.Set([]task.Project{{Path: "丙项目/材料收件箱", Model: "p/m", Thinking: "high"}})
}

func TestUIRuleCreateEditDelete(t *testing.T) {
	a := newTestApp(t)
	prepareProjectContext(t, a)
	tt := ui.NewTester(a.settingsView, 1000, 720)
	defer tt.Close()

	if !hasText(tt, "监听规则") || !hasText(tt, "还没有监听规则") {
		t.Fatalf("empty rules page: %v", tt.Texts())
	}
	if err := tt.Click("新建规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "新建规则") || !hasText(tt, "目标项目") {
		t.Fatal("new rule editor not shown")
	}
	a.editDir.Set(filepath.Join(t.TempDir(), "收件箱"))
	a.editExt.Set("pdf, .PDF, xlsx")
	a.editKeywords.Set("开户，回单")
	a.editMode.Set("all")
	a.editWorkspace.Set("丙项目/材料收件箱")
	tt.Frame()
	if !hasText(tt, "丙项目/材料收件箱/文件名-内容摘要.pdf") {
		t.Fatalf("target preview spacing: %v", tt.Texts())
	}
	if err := tt.Click("保存规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	// 保存后用磁盘配置校验规范化与持久化
	cfg, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules) != 1 {
		t.Fatalf("rules = %+v", cfg.Rules)
	}
	r := cfg.Rules[0]
	if r.ID == "" || !r.Enabled || r.Workspace != "丙项目/材料收件箱" {
		t.Fatalf("rule = %+v", r)
	}
	if cfg.DongdongUserID != "012345" {
		t.Fatalf("employee id = %q", cfg.DongdongUserID)
	}
	if strings.Join(r.IncludeExt, ",") != "pdf,xlsx" || strings.Join(r.Keywords.Terms, ",") != "开户,回单" || r.Keywords.Mode != "all" {
		t.Fatalf("normalize = %+v", r)
	}
	if !hasText(tt, "规则已保存") {
		t.Fatalf("status not shown: %v", tt.Texts())
	}
	// 删除需要二次确认
	if err := tt.Click("删除规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "确认删除") {
		t.Fatal("delete confirm not shown")
	}
	if err := tt.Click("确认删除"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cfg, err = config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules) != 0 {
		t.Fatalf("rules after delete = %+v", cfg.Rules)
	}
	if !hasText(tt, "还没有监听规则") {
		t.Fatal("empty state not restored")
	}
}

func TestRuleRequiresRegisteredProjectAndEmployeeID(t *testing.T) {
	a := newTestApp(t)
	tt := ui.NewTester(a.settingsView, 1000, 720)
	defer tt.Close()
	if err := tt.Click("新建规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	a.editDir.Set(filepath.Join(t.TempDir(), "收件箱"))
	a.editExt.Set("pdf")
	tt.Frame()
	if !hasText(tt, "尚未读取到已登记项目") {
		t.Fatalf("empty project hint missing: %v", tt.Texts())
	}
	// 未选项目
	if err := tt.Click("保存规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "请选择目标项目") {
		t.Fatalf("missing project not rejected: %v", tt.Texts())
	}
	// 项目未登记
	a.editWorkspace.Set("丙项目")
	tt.Frame()
	if err := tt.Click("保存规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "目标项目未登记") {
		t.Fatalf("unregistered project not rejected: %v", tt.Texts())
	}
	// 已登记但未填工号
	a.projects.Set([]task.Project{{Path: "丙项目"}})
	tt.Frame()
	if err := tt.Click("保存规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "6 位咚咚工号") {
		t.Fatalf("missing employee id not rejected: %v", tt.Texts())
	}
	// 填好工号后可保存
	if !a.updateConfig(func(c *config.Config) { c.DongdongUserID = "012345" }) {
		t.Fatal("save employee id failed")
	}
	tt.Frame()
	if err := tt.Click("保存规则"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cfg, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules) != 1 || cfg.Rules[0].Workspace != "丙项目" {
		t.Fatalf("rule = %+v", cfg.Rules)
	}
	if hasText(tt, "保存失败") {
		t.Fatalf("rule save failed: %v", tt.Texts())
	}
}

func TestUIAccountAndUpdateSettingsPersist(t *testing.T) {
	a := newTestApp(t)
	tt := ui.NewTester(a.settingsView, 1000, 720)
	defer tt.Close()

	if err := tt.Click("服务器与账号"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "当前未登录") {
		t.Fatalf("account page: %v", tt.Texts())
	}
	a.authSubject.Set("张三")
	tt.Frame()
	if !hasText(tt, "当前账号：张三") {
		t.Fatalf("display name not shown: %v", tt.Texts())
	}
	a.authSubject.Set("")
	a.baseURL.Set("https://cordis.example.test")
	tt.Frame()
	if err := tt.Click("保存地址"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cfg, _ := config.Load(a.cfgPath)
	if cfg.BaseURL != "https://cordis.example.test" {
		t.Fatalf("base url = %q", cfg.BaseURL)
	}
	// 保存后授权管理器必须使用新地址（而不是初始化时的空地址），并允许 http。
	a2, err := newApp(Options{
		DataDir: t.TempDir(), Store: memStore{},
		OpenBrowser: func(string) error { return errors.New("浏览器打开测试失败") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !a2.updateConfig(func(c *config.Config) { c.BaseURL = "http://pycordis.localserver.test/open-account" }) {
		t.Fatal("save base failed")
	}
	a2.doLogin()
	if got := a2.authError.Peek(); !strings.Contains(got, "浏览器") || strings.Contains(got, "请先填写服务器地址") || strings.Contains(got, "HTTPS") {
		t.Fatalf("auth uses stale base url or rejects http: %q", got)
	}
	// 保存咚咚工号
	a.dongdongUserID.Set("12")
	tt.Frame()
	if err := tt.Click("保存工号"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "6 位数字") {
		t.Fatalf("bad employee id accepted: %v", tt.Texts())
	}
	a.dongdongUserID.Set("012345")
	tt.Frame()
	if err := tt.Click("保存工号"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "咚咚工号已保存") {
		t.Fatalf("employee id not saved: %v", tt.Texts())
	}
	cfg, _ = config.Load(a.cfgPath)
	if cfg.DongdongUserID != "012345" {
		t.Fatalf("employee id = %q", cfg.DongdongUserID)
	}
	// 修改通知与开机启动
	a.notifySuccess.Set("each")
	tt.Frame()
	if err := tt.Click("开机自动启动"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cfg, _ = config.Load(a.cfgPath)
	if !cfg.StartAtLogin || cfg.Notify.Success != "each" {
		t.Fatalf("account settings not saved: %+v", cfg)
	}
	// 关于页切换更新来源
	if err := tt.Click("关于与更新"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "版本 0.2.3") || !hasText(tt, "镜像源") {
		t.Fatalf("about page: %v", tt.Texts())
	}
	a.updateSource.Set(config.UpdateSourceGitHub)
	tt.Frame()
	// SelectNamed 变更不会自动触发 OnChange when set programmatically; call handler directly
	a.saveUpdateSource()
	tt.Frame()
	cfg, _ = config.Load(a.cfgPath)
	if cfg.UpdateSource != config.UpdateSourceGitHub {
		t.Fatalf("update source = %q", cfg.UpdateSource)
	}
	if a.feed.Mode() != config.UpdateSourceGitHub {
		t.Fatalf("feed mode = %q", a.feed.Mode())
	}
}

func TestUIHistoryPagePermanent(t *testing.T) {
	a := newTestApp(t)
	for i, st := range []ledger.State{ledger.Uploaded, ledger.FailedAuth, ledger.Invalid} {
		if _, err := a.ledger.Record(ledger.Record{
			RuleName: "收件箱", SourcePath: "C:\\收件箱\\开户证明" + string(rune('A'+i)) + ".pdf",
			Workspace: "丙项目/材料收件箱", TargetPath: "开户证明-abc.pdf",
			Size:  4934816,
			State: st, Error: map[ledger.State]string{ledger.FailedAuth: "未授权"}[st],
		}); err != nil {
			t.Fatal(err)
		}
	}
	tt := ui.NewTester(a.settingsView, 1000, 720)
	defer tt.Close()
	if err := tt.Click("上传历史"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "历史 3 条") || !hasText(tt, "开户证明A.pdf") || !hasText(tt, "已上传") {
		t.Fatalf("history page: %v", tt.Texts())
	}
	// 历史页不提供清理入口
	for _, s := range tt.Texts() {
		if strings.Contains(s, "清空") || strings.Contains(s, "清理历史") {
			t.Fatalf("history page has clear action: %q", s)
		}
	}
	if err := tt.Click("只看失败"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "校验未通过") || hasText(tt, "已上传") {
		t.Fatalf("filter fail: %v", tt.Texts())
	}
	// 打开详情
	if err := tt.Click("详情"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "记录详情") || !hasText(tt, "关闭") || !hasText(tt, "4.71 MB") || hasText(tt, "字节") {
		t.Fatalf("detail formatting: %v", tt.Texts())
	}
}

func TestFormatSizeAndRecordTime(t *testing.T) {
	cases := map[int64]string{
		0:           "0 B",
		512:         "512 B",
		1024:        "1 KB",
		1536:        "1.5 KB",
		12345:       "12.1 KB",
		4934816:     "4.71 MB",
		104857600:   "100 MB",
		5 << 30:     "5 GB",
		3 * 1 << 40: "3 TB",
	}
	for in, want := range cases {
		if got := formatSize(in); got != want {
			t.Fatalf("formatSize(%d) = %q, want %q", in, got, want)
		}
	}
	if got := formatRecordTime(time.Time{}); got != "-" {
		t.Fatalf("zero time = %q", got)
	}
	stamp := time.Date(2026, 12, 29, 8, 23, 57, 0, time.UTC)
	if got, want := formatRecordTime(stamp), stamp.Local().Format("2006-01-02 15:04:05"); got != want {
		t.Fatalf("time = %q, want %q", got, want)
	}
}

func TestButtonsAlignedAndTextCentered(t *testing.T) {
	a := newTestApp(t)
	a.page.Set("account")
	tt := ui.NewTester(a.settingsView, 1000, 720)
	defer tt.Close()
	primary, ok1 := tt.Find("保存地址")
	secondary, ok2 := tt.Find("授权登录")
	if !ok1 || !ok2 {
		t.Fatal("buttons not found")
	}
	if math.Abs(float64(primary.H-secondary.H)) > 0.1 {
		t.Fatalf("button heights differ: %v vs %v", primary.H, secondary.H)
	}
	if math.Abs(float64((primary.Y+primary.H/2)-(secondary.Y+secondary.H/2))) > 0.1 {
		t.Fatalf("button centers differ: %+v vs %+v", primary, secondary)
	}
	img := tt.Image()
	for _, b := range []struct {
		name string
		r    ui.Rect
	}{{"保存地址", primary}, {"授权登录", secondary}} {
		top, bottom := inkGaps(img, b.r)
		if top < 0 || absInt(top-bottom) > 1 {
			t.Fatalf("%s text not vertically centered: top=%d bottom=%d", b.name, top, bottom)
		}
	}
}

func inkGaps(img *image.RGBA, r ui.Rect) (int, int) {
	x0, y0 := int(r.X+0.5), int(r.Y+0.5)
	w, h := int(r.W+0.5), int(r.H+0.5)
	lum := func(x, y int) int {
		cr, cg, cb, _ := img.At(x, y).RGBA()
		return int(cr+cg+cb) / 257
	}
	bg := lum(x0+w/2, y0+4)
	minRow, maxRow := -1, -1
	for y := y0 + 3; y < y0+h-3; y++ {
		for x := x0 + 8; x < x0+w-8; x++ {
			d := lum(x, y) - bg
			if d < 0 {
				d = -d
			}
			if d > 80 {
				if minRow < 0 {
					minRow = y
				}
				maxRow = y
			}
		}
	}
	if minRow < 0 {
		return -1, -1
	}
	return minRow - y0, y0 + h - 1 - maxRow
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func TestAccountLabelFallsBackToSubject(t *testing.T) {
	if got := accountLabel("张三", "user:4"); got != "张三" {
		t.Fatalf("label = %q", got)
	}
	if got := accountLabel("", "user:4"); got != "user:4" {
		t.Fatalf("fallback label = %q", got)
	}
}

func TestPersistenceAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	store := memStore{}
	a, err := newApp(Options{DataDir: dir, Store: store, OpenBrowser: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if ok := a.updateConfig(func(c *config.Config) {
		c.BaseURL = "https://cordis.example.test/"
		c.Rules = []config.Rule{{ID: "r1", Enabled: true, WatchDir: filepath.Join(dir, "in"), IncludeExt: []string{"pdf"}, Keywords: config.Keywords{Mode: "any", Terms: []string{}}, Workspace: "丙项目/收件箱"}}
	}); !ok {
		t.Fatal("update config failed")
	}
	b, err := newApp(Options{DataDir: dir, Store: store, OpenBrowser: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if b.cfg.BaseURL != "https://cordis.example.test" || len(b.cfg.Rules) != 1 || b.cfg.Rules[0].Workspace != "丙项目/收件箱" {
		t.Fatalf("reloaded = %+v", b.cfg)
	}
}
