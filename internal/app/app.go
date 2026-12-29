// Package app 装配 mygo 桌面生命周期、托盘、设置界面与上传流水线。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"

	"github.com/cncws/open-account-uploader/internal/auth"
	"github.com/cncws/open-account-uploader/internal/config"
	"github.com/cncws/open-account-uploader/internal/ledger"
	"github.com/cncws/open-account-uploader/internal/pipeline"
	"github.com/cncws/open-account-uploader/internal/task"
	"github.com/cncws/open-account-uploader/internal/updatefeed"
	"github.com/cncws/open-account-uploader/internal/watch"
)

const (
	updateRepo  = "cncws/open-account-uploader"
	ruleNewID   = "__new__"
	appName     = "开户文件上传助手"
	appVersion  = "0.2.3"
	windowTitle = appName
)

// secretStore 用系统凭据管理器（Windows Credential Manager）保存授权令牌。
type secretStore struct{}

func (secretStore) Get(key string) (string, error) {
	b, err := mygo.Secrets.Get(key)
	if err != nil {
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return "", auth.ErrNotFound
		}
		return "", err
	}
	return string(b), nil
}

func (secretStore) Set(key, value string) error {
	return mygo.Secrets.Set(key, []byte(value))
}

func (secretStore) Delete(key string) error {
	err := mygo.Secrets.Delete(key)
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return auth.ErrNotFound
	}
	return err
}

// App 是应用状态。
type App struct {
	mu   sync.Mutex
	scan sync.Mutex

	dataDir    string
	cfgPath    string
	stagingDir string
	logDir     string
	cfg        config.Config
	ledger     *ledger.Ledger
	engine     *pipeline.Engine
	scanner    *watch.Scanner
	store      auth.Store
	authMgr    *auth.Manager
	feed       *updatefeed.Source
	http       *http.Client
	openURL    func(string) error
	trayIcon   []byte
	version    string

	running              bool
	paused               bool
	notificationsEnabled bool
	tray                 *mygo.Tray
	settingsWin          *mygo.Window
	postMu               sync.Mutex
	post                 func(func())
	ctx                  context.Context
	cancel               context.CancelFunc
	candCh               chan watch.Candidate

	successMu    sync.Mutex
	successCount int
	successLast  ledger.Record
	successTimer *time.Timer

	taskMu      sync.Mutex
	taskBatches map[string]*taskBatch
	taskCreator func(ctx context.Context, workspace, employeeID string) (string, error)

	// 界面状态信号（仅主线程读写，后台事件经 dispatch/Post 送达）
	page             *ui.Signal[string]
	rules            *ui.Signal[[]config.Rule]
	selected         *ui.Signal[string]
	editDir          *ui.Signal[string]
	editExt          *ui.Signal[string]
	editKeywords     *ui.Signal[string]
	editMode         *ui.Signal[string]
	editWorkspace    *ui.Signal[string]
	showDelete       *ui.Signal[bool]
	rev              *ui.Signal[int]
	status           *ui.Signal[string]
	baseURL          *ui.Signal[string]
	authSubject      *ui.Signal[string]
	authError        *ui.Signal[string]
	authBusy         *ui.Signal[bool]
	startAtLogin     *ui.Signal[bool]
	notifySuccess    *ui.Signal[string]
	notifyFailure    *ui.Signal[bool]
	updateSource     *ui.Signal[string]
	availableVersion *ui.Signal[string]
	autoChecks       *ui.Signal[bool]
	autoDownloads    *ui.Signal[bool]
	histGroup        *ui.Signal[string]
	histQuery        *ui.Signal[string]
	histSelected     *ui.Signal[string]
	histMemo         *ui.Memo[[]ledger.Record]
	activeMemo       *ui.Memo[[]ledger.Record]
	summaryMemo      *ui.Memo[ledger.Summary]
	detailMemo       *ui.Memo[[]ledger.Record]
	projects         *ui.Signal[[]task.Project]
	projectPaths     *ui.Memo[[]string]
	dongdongUserID   *ui.Signal[string]
	accountNotice    *ui.Signal[string]
}

type taskBatch struct {
	count int
	gen   int
	timer *time.Timer
	rule  string
}

// taskBatchDelay 是合并同一目标目录上传事件的时间窗口；测试可缩短。
var taskBatchDelay = 3 * time.Second

// Options 构造 App 的依赖；测试可替换存储、浏览器打开与 HTTP 客户端。
type Options struct {
	DataDir     string
	Store       auth.Store
	HTTPClient  *http.Client
	OpenBrowser func(string) error
	Version     string
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func newApp(opts Options) (*App, error) {
	if opts.DataDir == "" {
		return nil, errors.New("缺少数据目录")
	}
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(opts.DataDir, "config.json")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	l, err := ledger.Open(filepath.Join(opts.DataDir, "state"))
	if err != nil {
		return nil, err
	}
	store := opts.Store
	if store == nil {
		store = secretStore{}
	}
	client := opts.HTTPClient
	if client == nil {
		client = defaultHTTPClient()
	}
	openBrowser := opts.OpenBrowser
	if openBrowser == nil {
		openBrowser = func(u string) error { return mygo.Shell.OpenExternal(u) }
	}
	version := opts.Version
	if version == "" {
		version = appVersion
	}
	a := &App{
		dataDir:    opts.DataDir,
		cfgPath:    cfgPath,
		stagingDir: filepath.Join(opts.DataDir, "staging"),
		logDir:     filepath.Join(opts.DataDir, "logs"),
		cfg:        cfg,
		ledger:     l,
		store:      store,
		http:       client,
		openURL:    openBrowser,
		version:    version,
	}
	_ = os.MkdirAll(a.stagingDir, 0o700)
	_ = os.MkdirAll(a.logDir, 0o700)
	a.authMgr = auth.New(cfg.BaseURL, store, client, openBrowser)
	a.feed = updatefeed.New(updatefeed.Options{Repo: updateRepo, Mode: cfg.UpdateSource, Client: client})
	a.scanner = watch.New(cfg.Rules)
	a.initSignals()
	if cred, cerr := a.authMgr.Credential(); cerr == nil {
		a.authSubject.Set(accountLabel(cred.DisplayName, cred.Subject))
	}
	a.syncConfigSignals()
	a.engine = pipeline.New(pipeline.Options{
		Config:     cfg,
		Ledger:     l,
		StagingDir: a.stagingDir,
		Token:      a.token,
		HTTPClient: client,
		Notify:     a.onPipelineEvent,
		OnChange:   a.onLedgerChange,
	})
	a.taskBatches = map[string]*taskBatch{}
	a.taskCreator = a.createProcessingTask
	a.candCh = make(chan watch.Candidate, 32)
	return a, nil
}

// Run 启动 mygo 桌面应用。
func Run(trayIcon []byte) error {
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	dataDir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return err
	}
	a, err := newApp(Options{DataDir: dataDir})
	if err != nil {
		return err
	}
	mygo.App.SetName(appName)
	a.trayIcon = trayIcon
	a.version = mygo.App.Version()
	if a.version == "" {
		a.version = appVersion
	}
	mygo.App.OnWindowAllClosed(func() {}) // 常驻托盘：关闭窗口不退出
	mygo.App.OnSecondInstance(func([]string, string) { a.showSettings("") })
	mygo.App.OnNotificationClick(func(id string) { a.showSettings(notificationPage(id)) })
	mygo.Updater.SetSource(a.feed)
	mygo.Use(updater.New(updater.Options{Language: languageTag(), OfferRelaunch: true}))
	updater.OnChange(func() { a.setAvailableVersion(updater.AvailableVersion()) })
	mygo.App.WhenReady(func() { a.ready() })
	return mygo.App.Run()
}

func languageTag() string {
	loc := strings.ToLower(mygo.App.Locale())
	if strings.HasPrefix(loc, "zh") {
		return "zh-Hans"
	}
	return "en"
}

func notificationPage(id string) string {
	if strings.Contains(id, "upload") || strings.Contains(id, "fail") || strings.Contains(id, "unknown") {
		return "history"
	}
	return "rules"
}

func (a *App) ready() {
	a.running = true
	a.notificationsEnabled = true
	a.ctx, a.cancel = context.WithCancel(context.Background())
	if a.cfg.StartAtLogin {
		_ = mygo.App.SetOpenAtLogin(true)
	}
	a.setupTray()
	if _, err := a.authMgr.Credential(); err == nil {
		go a.fetchProjects()
	}
	_ = a.scanner.Baseline()
	go a.worker()
	go a.watchLoop()
	if len(a.cfg.Rules) == 0 {
		a.showSettings("rules")
	}
	mygo.Updater.ConfirmStart()
	log.Printf("%s %s ready", appName, a.version)
}

func (a *App) setupTray() {
	if len(a.trayIcon) == 0 {
		return
	}
	t, err := mygo.NewTray(mygo.TrayOptions{
		ID:      "open-account-uploader",
		Icon:    a.trayIcon,
		ToolTip: appName,
		Menu:    a.trayMenu(),
	})
	if err != nil {
		log.Printf("tray: %v", err)
		return
	}
	t.OnClick(func() { a.showSettings("") })
	a.tray = t
}

func (a *App) trayMenu() *mygo.Menu {
	paused := a.isPaused()
	pauseLabel := "暂停监听"
	if paused {
		pauseLabel = "恢复监听"
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Label: "打开设置", Click: func(*mygo.MenuItem, *mygo.Window) { a.showSettings("") }},
		{Label: pauseLabel, Click: func(*mygo.MenuItem, *mygo.Window) { a.togglePause() }},
		mygo.Separator(),
		{Label: "检查更新…", Click: func(*mygo.MenuItem, *mygo.Window) { updater.CheckForUpdates() }},
		mygo.Separator(),
		{Label: "退出", Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	})
}

func (a *App) refreshTray() {
	if a.tray != nil {
		a.tray.SetMenu(a.trayMenu())
		a.tray.SetToolTip(a.trayTooltip())
	}
}

func (a *App) trayTooltip() string {
	a.mu.Lock()
	paused := a.paused
	cfg := a.cfg
	a.mu.Unlock()
	if paused {
		return appName + " · 已暂停"
	}
	return fmt.Sprintf("%s · 监听 %d 个目录", appName, len(cfg.Rules))
}

func (a *App) isPaused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.paused
}

func (a *App) togglePause() {
	a.mu.Lock()
	a.paused = !a.paused
	paused := a.paused
	a.mu.Unlock()
	a.dispatch(func() {
		if paused {
			a.status.Set("已暂停监听；已开始的队列继续完成")
		} else {
			a.status.Set("正在监听")
		}
		a.refreshTray()
	})
}

func (a *App) showSettings(page string) {
	if page != "" {
		a.dispatch(func() { a.page.Set(page) })
	}
	if a.settingsWin != nil {
		a.settingsWin.Show()
		a.settingsWin.Focus()
		return
	}
	win := mygo.NewWindow(mygo.WindowOptions{
		Title:     windowTitle,
		Width:     980,
		Height:    680,
		MinWidth:  860,
		MinHeight: 600,
		Content:   ui.View(a.settingsView),
	})
	win.OnClose(func(e *mygo.CloseEvent) {
		if e.Quitting {
			return
		}
		e.PreventDefault()
		win.Hide()
	})
	win.OnClosed(func() { a.settingsWin = nil })
	a.settingsWin = win
}

func (a *App) token() (string, error) {
	a.mu.Lock()
	mgr := a.authMgr
	a.mu.Unlock()
	return mgr.Token()
}

// dispatch 把界面信号更新送到主线程。
func (a *App) dispatch(fn func()) {
	a.postMu.Lock()
	post := a.post
	a.postMu.Unlock()
	if post != nil {
		post(fn)
		return
	}
	if a.running {
		mygo.RunOnMain(fn)
		return
	}
	fn()
}

func (a *App) onLedgerChange() {
	a.dispatch(func() {
		a.rev.Set(a.rev.Peek() + 1)
		a.updateStatus()
	})
}

func (a *App) updateStatus() {
	if a.isPaused() {
		return
	}
	active := len(a.ledger.Active())
	a.mu.Lock()
	rules := len(a.cfg.Rules)
	a.mu.Unlock()
	a.status.Set(fmt.Sprintf("正在监听 %d 个目录 · 待处理 %d", rules, active))
}

// watchLoop 周期扫描监听目录（稳定判定在 Scanner 内完成）。
func (a *App) watchLoop() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case now := <-ticker.C:
			if a.isPaused() {
				continue
			}
			a.scan.Lock()
			sc := a.scanner
			a.scan.Unlock()
			if sc == nil {
				continue
			}
			cands, errs := sc.Scan(now)
			if len(errs) > 0 {
				a.dispatch(func() { a.status.Set("扫描目录失败: " + errs[0].Error()) })
			}
			for _, c := range cands {
				select {
				case a.candCh <- c:
				case <-a.ctx.Done():
					return
				}
			}
		}
	}
}

func (a *App) worker() {
	for {
		select {
		case <-a.ctx.Done():
			return
		case c := <-a.candCh:
			if a.isPaused() {
				continue
			}
			if _, err := a.engine.Process(a.ctx, c); err != nil {
				log.Printf("处理 %s 失败: %v", c.SourcePath, err)
				a.appendLog("error", "process_failed", map[string]any{"path": c.SourcePath, "error": err.Error()})
			}
		}
	}
}

// onPipelineEvent 负责通知与日志。
func (a *App) onPipelineEvent(kind string, rec ledger.Record) {
	a.appendLog("info", "upload_"+kind, map[string]any{
		"rule": rec.RuleName, "source": rec.SourcePath, "target": targetLocation(rec.Workspace, rec.TargetPath), "state": rec.State, "error": rec.Error,
	})
	if kind == "uploaded" || kind == "exists" {
		a.queueTaskBatch(rec)
	}
	if !a.notificationsEnabled {
		return
	}
	switch kind {
	case "uploaded", "exists":
		a.queueSuccess(rec)
	case "failed", "unknown":
		a.mu.Lock()
		cfg := a.cfg
		a.mu.Unlock()
		if kind == "failed" && !cfg.Notify.Failure {
			return
		}
		showNotification(mygo.NotificationOptions{
			ID:    "upload-failure",
			Title: "上传失败 · 1 个文件",
			Body:  failureBody(rec, kind),
			Level: mygo.NotificationActive,
		})
	}
}

func failureBody(rec ledger.Record, kind string) string {
	name := filepath.Base(rec.SourcePath)
	reason := rec.Error
	if reason == "" {
		reason = string(rec.State)
	}
	if kind == "unknown" && !strings.Contains(reason, "未知") {
		reason = "结果未知"
	}
	body := name + "：" + reason
	runes := []rune(body)
	if len(runes) > 140 {
		body = string(runes[:140]) + "…"
	}
	return body
}

func showNotification(opts mygo.NotificationOptions) {
	if !mygo.NotificationsSupported() {
		return
	}
	if err := mygo.NewNotification(opts).Show(); err != nil && !errors.Is(err, mygo.ErrNotificationsDenied) {
		log.Printf("notification: %v", err)
	}
}

func (a *App) queueSuccess(rec ledger.Record) {
	a.mu.Lock()
	mode := a.cfg.Notify.Success
	a.mu.Unlock()
	if mode == "off" {
		return
	}
	if mode == "each" {
		showNotification(mygo.NotificationOptions{
			ID:    "upload-success",
			Title: "上传完成",
			Body:  filepath.Base(rec.SourcePath) + " → " + targetLocation(rec.Workspace, rec.TargetPath),
			Level: mygo.NotificationPassive,
		})
		return
	}
	a.mu.Lock()
	a.successCount++
	a.successLast = rec
	startTimer := a.successTimer == nil
	if startTimer {
		a.successTimer = time.AfterFunc(800*time.Millisecond, a.flushSuccess)
	}
	a.mu.Unlock()
}

func (a *App) flushSuccess() {
	a.mu.Lock()
	count := a.successCount
	last := a.successLast
	a.successCount = 0
	a.successTimer = nil
	a.mu.Unlock()
	if count == 0 {
		return
	}
	title := "上传完成 · 1 个文件"
	if count > 1 {
		title = fmt.Sprintf("上传完成 · %d 个文件", count)
	}
	showNotification(mygo.NotificationOptions{
		ID:    "upload-success",
		Title: title,
		Body:  last.RuleName + " → " + targetLocation(last.Workspace, last.TargetPath),
		Level: mygo.NotificationPassive,
	})
}

func (a *App) appendLog(level, event string, fields map[string]any) {
	if a.logDir == "" {
		return
	}
	entry := map[string]any{
		"time":  time.Now().UTC().Format(time.RFC3339Nano),
		"level": level,
		"event": event,
	}
	for k, v := range fields {
		entry[k] = v
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	path := filepath.Join(a.logDir, "app-"+time.Now().Format("20060102")+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

// updateConfig 修改配置并保存，失败时回滚内存副本。
func (a *App) updateConfig(fn func(*config.Config)) bool {
	a.mu.Lock()
	old := cloneConfig(a.cfg)
	next := cloneConfig(a.cfg)
	a.mu.Unlock()
	fn(&next)
	next.Normalize()
	a.mu.Lock()
	a.cfg = next
	a.mu.Unlock()
	if err := a.persist(old); err != nil {
		a.mu.Lock()
		a.cfg = old
		a.mu.Unlock()
		a.syncConfigSignals()
		a.status.Set("保存失败: " + err.Error())
		return false
	}
	return true
}

// persist 保存配置并应用：更新引擎规则、重建扫描基线、授权地址与更新源。
func (a *App) persist(prev config.Config) error {
	a.mu.Lock()
	cfg := cloneConfig(a.cfg)
	a.mu.Unlock()
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := config.Save(a.cfgPath, cfg); err != nil {
		return err
	}
	a.mu.Lock()
	prevBase := prev.BaseURL
	prevLogin := prev.StartAtLogin
	a.cfg = cfg
	a.mu.Unlock()
	a.engine.SetConfig(cfg)
	a.feed.SetMode(cfg.UpdateSource)
	newScanner := watch.New(cfg.Rules)
	_ = newScanner.Baseline()
	a.scan.Lock()
	a.scanner = newScanner
	a.scan.Unlock()
	if prevBase != cfg.BaseURL {
		a.mu.Lock()
		a.authMgr = auth.New(cfg.BaseURL, a.store, a.http, a.openURL)
		a.mu.Unlock()
		a.authSubject.Set("")
		a.authError.Set("")
	}
	if prevLogin != cfg.StartAtLogin && a.running {
		_ = mygo.App.SetOpenAtLogin(cfg.StartAtLogin)
	}
	a.syncConfigSignals()
	a.refreshTray()
	return nil
}

// setAvailableVersion 供 updater 回调更新界面。
func (a *App) setAvailableVersion(v string) {
	a.dispatch(func() { a.availableVersion.Set(v) })
}

// OpenLogs 打开日志目录。
func (a *App) openLogs() {
	if a.running {
		_ = mygo.Shell.OpenPath(a.logDir)
	}
}

// ---- 登录/授权 ----

func (a *App) doLogin() {
	a.dispatch(func() {
		a.authBusy.Set(true)
		a.authError.Set("")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	a.mu.Lock()
	mgr := a.authMgr
	a.mu.Unlock()
	cred, err := mgr.Login(ctx)
	a.dispatch(func() {
		a.authBusy.Set(false)
		if err != nil {
			a.authError.Set(err.Error())
			return
		}
		label := accountLabel(cred.DisplayName, cred.Subject)
		a.authSubject.Set(label)
		a.status.Set("已登录：" + label)
	})
	if err == nil {
		go a.fetchProjects()
	}
}

func (a *App) checkLogin() {
	a.mu.Lock()
	mgr := a.authMgr
	base := a.authMgr != nil
	a.mu.Unlock()
	_ = base
	go func() {
		id, err := mgr.Refresh(context.Background())
		a.dispatch(func() {
			if err != nil {
				if errors.Is(err, auth.ErrNotFound) {
					a.authSubject.Set("")
				}
				if !errors.Is(err, auth.ErrNotFound) {
					a.authError.Set(err.Error())
				}
				return
			}
			a.authError.Set("")
			a.authSubject.Set(accountLabel(id.DisplayName, id.Subject))
		})
	}()
}

func (a *App) logout() {
	a.mu.Lock()
	mgr := a.authMgr
	a.mu.Unlock()
	if err := mgr.Logout(); err != nil {
		a.dispatch(func() { a.authError.Set(err.Error()) })
		return
	}
	a.dispatch(func() {
		a.authSubject.Set("")
		a.authError.Set("")
		a.projects.Set(nil)
		a.status.Set("已退出登录")
	})
}

func (a *App) queueTaskBatch(rec ledger.Record) {
	ws := strings.TrimSpace(rec.Workspace)
	if ws == "" {
		return
	}
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if a.taskBatches == nil {
		a.taskBatches = map[string]*taskBatch{}
	}
	b := a.taskBatches[ws]
	if b == nil {
		b = &taskBatch{}
		a.taskBatches[ws] = b
	}
	b.count++
	b.gen++
	b.rule = rec.RuleName
	if b.timer != nil {
		b.timer.Stop()
	}
	gen := b.gen
	b.timer = time.AfterFunc(taskBatchDelay, func() { a.flushTaskBatch(ws, b, gen) })
}

func (a *App) flushTaskBatch(workspace string, batch *taskBatch, gen int) {
	a.taskMu.Lock()
	current, ok := a.taskBatches[workspace]
	if !ok || current != batch || batch.gen != gen {
		a.taskMu.Unlock()
		return
	}
	delete(a.taskBatches, workspace)
	count := batch.count
	a.taskMu.Unlock()

	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	employeeID := strings.TrimSpace(cfg.DongdongUserID)
	if !config.ValidDongdongUserID(employeeID) {
		msg := "请先在「服务器与账号」填写 6 位咚咚工号"
		a.appendLog("error", "task_create_failed", map[string]any{"workspace": workspace, "error": msg, "files": count})
		a.notifyTaskFailure("未能创建处理任务", msg)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	creator := a.taskCreator
	if creator == nil {
		creator = a.createProcessingTask
	}
	id, err := creator(ctx, workspace, employeeID)
	if err != nil {
		a.appendLog("error", "task_create_failed", map[string]any{"workspace": workspace, "error": err.Error(), "files": count})
		a.notifyTaskFailure("创建处理任务失败", err.Error())
		return
	}
	a.appendLog("info", "task_created", map[string]any{"workspace": workspace, "task_id": id, "files": count})
	if a.notificationsEnabled && mygo.NotificationsSupported() {
		showNotification(mygo.NotificationOptions{
			ID: "task-created", Title: "已创建处理任务",
			Body: "文件夹 " + workspace + " · 任务 #" + id, Level: mygo.NotificationPassive,
		})
	}
}

func (a *App) notifyTaskFailure(title, detail string) {
	if !a.notificationsEnabled || !mygo.NotificationsSupported() {
		return
	}
	runes := []rune(detail)
	if len(runes) > 140 {
		detail = string(runes[:140]) + "…"
	}
	showNotification(mygo.NotificationOptions{ID: "task-failure", Title: title, Body: detail, Level: mygo.NotificationActive})
}

func (a *App) fetchProjects() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a.mu.Lock()
	base := a.cfg.BaseURL
	a.mu.Unlock()
	tok, err := a.token()
	if err != nil {
		a.dispatch(func() { a.status.Set("读取项目列表失败: 尚未登录") })
		return
	}
	client, err := task.New(base, tok, a.http)
	if err != nil {
		a.dispatch(func() { a.status.Set("读取项目列表失败: " + err.Error()) })
		return
	}
	projects, err := client.Projects(ctx)
	if err != nil {
		a.dispatch(func() { a.status.Set("读取项目列表失败: " + err.Error()) })
		return
	}
	a.dispatch(func() { a.projects.Set(projects) })
}

func (a *App) createProcessingTask(ctx context.Context, workspace, employeeID string) (string, error) {
	a.mu.Lock()
	base := a.cfg.BaseURL
	a.mu.Unlock()
	tok, err := a.token()
	if err != nil {
		return "", errors.New("尚未登录或登录凭证失效")
	}
	client, err := task.New(base, tok, a.http)
	if err != nil {
		return "", err
	}
	projects, err := client.Projects(ctx)
	if err != nil {
		return "", err
	}
	var meta *task.Project
	for i := range projects {
		if projects[i].Path == workspace {
			meta = &projects[i]
			break
		}
	}
	if meta == nil {
		return "", fmt.Errorf("项目未登记或目录不在盘: %s", workspace)
	}
	model := strings.TrimSpace(meta.Model)
	thinking := ""
	if model != "" {
		thinking = strings.TrimSpace(meta.Thinking)
	} else {
		models, err := client.Models(ctx)
		if err != nil {
			return "", err
		}
		if len(models) == 0 {
			return "", errors.New("服务器没有可用模型")
		}
		model = models[0]
	}
	return client.CreateOnce(ctx, workspace, task.Title(workspace), task.BuildPrompt(workspace, employeeID), model, thinking, time.Now())
}

func targetLocation(dir, name string) string {
	dir = strings.Trim(dir, "/")
	switch {
	case dir == "":
		return name
	case name == "":
		return dir
	default:
		return dir + "/" + name
	}
}

func accountLabel(displayName, subject string) string {
	if strings.TrimSpace(displayName) != "" {
		return strings.TrimSpace(displayName)
	}
	return subject
}

func (a *App) retryRecord(id string) {
	go func() {
		if _, err := a.engine.Retry(context.Background(), id); err != nil {
			a.appendLog("error", "retry_failed", map[string]any{"id": id, "error": err.Error()})
		}
	}()
}
