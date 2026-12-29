package app

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/cncws/open-account-uploader/internal/config"
	"github.com/cncws/open-account-uploader/internal/ledger"
	"github.com/cncws/open-account-uploader/internal/upload"
)

func (a *App) initSignals() {
	a.page = ui.NewSignal("rules")
	a.rules = ui.NewSignalFunc([]config.Rule(nil), func(x, y []config.Rule) bool { return false })
	a.selected = ui.NewSignal("")
	a.editDir = ui.NewSignal("")
	a.editExt = ui.NewSignal("xlsx,xls,docx,doc,pdf")
	a.editKeywords = ui.NewSignal("")
	a.editMode = ui.NewSignal("any")
	a.editWorkspace = ui.NewSignal("")
	a.editPrefix = ui.NewSignal("")
	a.showDelete = ui.NewSignal(false)
	a.rev = ui.NewSignal(0)
	a.status = ui.NewSignal("正在监听")
	a.baseURL = ui.NewSignal("")
	a.authSubject = ui.NewSignal("")
	a.authError = ui.NewSignal("")
	a.authBusy = ui.NewSignal(false)
	a.startAtLogin = ui.NewSignal(false)
	a.notifySuccess = ui.NewSignal("summary")
	a.notifyFailure = ui.NewSignal(true)
	a.updateSource = ui.NewSignal(config.UpdateSourceMirror)
	a.availableVersion = ui.NewSignal("")
	a.autoChecks = ui.NewSignal(true)
	a.autoDownloads = ui.NewSignal(true)
	a.histGroup = ui.NewSignal("all")
	a.histQuery = ui.NewSignal("")
	a.histSelected = ui.NewSignal("")
	a.histMemo = ui.NewMemoFunc(func() []ledger.Record {
		a.rev.Get()
		return a.ledger.QueryHistory(a.histGroup.Get(), a.histQuery.Get())
	}, func(x, y []ledger.Record) bool { return false })
	a.activeMemo = ui.NewMemoFunc(func() []ledger.Record {
		a.rev.Get()
		return a.ledger.Active()
	}, func(x, y []ledger.Record) bool { return false })
	a.summaryMemo = ui.NewMemo(func() ledger.Summary {
		a.rev.Get()
		return a.ledger.Summary()
	})
	a.projects = ui.NewSignalFunc([]string(nil), func(x, y []string) bool { return false })
	a.detailMemo = ui.NewMemoFunc(func() []ledger.Record {
		a.rev.Get()
		id := a.histSelected.Get()
		if id == "" {
			return nil
		}
		rec, ok := a.ledger.ByID(id)
		if !ok {
			return nil
		}
		return []ledger.Record{rec}
	}, func(x, y []ledger.Record) bool { return false })
}

func (a *App) syncConfigSignals() {
	a.mu.Lock()
	cfg := cloneConfig(a.cfg)
	a.mu.Unlock()
	a.rules.Set(cfg.Rules)
	a.baseURL.Set(cfg.BaseURL)
	a.startAtLogin.Set(cfg.StartAtLogin)
	a.notifySuccess.Set(cfg.Notify.Success)
	a.notifyFailure.Set(cfg.Notify.Failure)
	a.updateSource.Set(cfg.UpdateSource)
	if len(cfg.Rules) == 0 {
		a.selected.Set("")
	} else if idx := cfg.FindRule(a.selected.Peek()); idx < 0 && a.selected.Peek() != ruleNewID {
		a.selected.Set(cfg.Rules[0].ID)
		a.fillEditor(cfg.Rules[0])
	}
	a.updateStatus()
}

func cloneConfig(c config.Config) config.Config {
	out := c
	out.Rules = make([]config.Rule, len(c.Rules))
	for i, r := range c.Rules {
		out.Rules[i] = cloneRule(r)
	}
	return out
}

func cloneRule(r config.Rule) config.Rule {
	out := r
	out.IncludeExt = append([]string(nil), r.IncludeExt...)
	out.Keywords.Terms = append([]string(nil), r.Keywords.Terms...)
	out.ExcludeGlobs = append([]string(nil), r.ExcludeGlobs...)
	return out
}

func (a *App) fillEditor(r config.Rule) {
	a.editDir.Set(r.WatchDir)
	a.editExt.Set(strings.Join(r.IncludeExt, ","))
	a.editKeywords.Set(strings.Join(r.Keywords.Terms, ","))
	mode := r.Keywords.Mode
	if mode == "" {
		mode = "any"
	}
	a.editMode.Set(mode)
	a.editWorkspace.Set(r.Workspace)
	a.editPrefix.Set(r.TargetPrefix)
}

func (a *App) selectRule(r config.Rule) {
	a.selected.Set(r.ID)
	a.fillEditor(r)
	a.showDelete.Set(false)
}

func (a *App) newRuleDraft() {
	a.selected.Set(ruleNewID)
	a.editDir.Set("")
	a.editExt.Set("xlsx,xls,docx,doc,pdf")
	a.editKeywords.Set("")
	a.editMode.Set("any")
	a.editWorkspace.Set("")
	a.editPrefix.Set("")
	a.showDelete.Set(false)
}

func (a *App) selectRuleByID(id string) {
	a.mu.Lock()
	idx := a.cfg.FindRule(id)
	var r config.Rule
	if idx >= 0 {
		r = cloneRule(a.cfg.Rules[idx])
	}
	a.mu.Unlock()
	if idx >= 0 {
		a.selectRule(r)
	}
}

// settingsView 是设置主窗口的根视图。
func (a *App) settingsView() {
	c := ui.Current()
	a.postMu.Lock()
	a.post = func(fn func()) { c.Post(fn) }
	a.postMu.Unlock()
	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background)).Children(func() {
		a.sidebarView()
		ui.Box().Style(s.Width(1), s.Height(s.Fill), s.Background(s.Palette.Border))
		ui.Box().Style(s.Grow(1), s.Height(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Show(func() bool { return a.page.Get() == "rules" }, a.rulesPage)
			ui.Show(func() bool { return a.page.Get() == "account" }, a.accountPage)
			ui.Show(func() bool { return a.page.Get() == "history" }, a.historyPage)
			ui.Show(func() bool { return a.page.Get() == "about" }, a.aboutPage)
		})
	})
}

func (a *App) sidebarView() {
	ui.Sidebar(a.page, func() {
		ui.SidebarSection("配置", nil, func() {
			ui.SidebarItem("rules", nil, "监听规则")
			ui.SidebarItem("account", nil, "服务器与账号")
			ui.SidebarItem("history", nil, "上传历史")
			ui.SidebarItem("about", nil, "关于与更新")
		})
	}).Style(s.Width(178), s.Height(s.Fill), s.NoShrink(true))
}

func pageTitle(title string) ui.Element {
	return ui.Text(title).Style(s.FontSize(20), s.FontWeight(s.Bold))
}

func card() ui.Element {
	return ui.Column().Style(
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Radius(10), s.Padding(14), s.Gap(10),
	)
}

// buttonPadding 校正不同平台字体墨迹在行框中的偏移；macOS 字形略偏下，需上移 1 DIP。
func buttonPadding() s.Attr {
	if runtime.GOOS == "darwin" {
		return s.Padding(5, 14, 7, 14)
	}
	return s.Padding(6, 14, 6, 14)
}

// button 与 primaryButton 统一按钮高度（主按钮补 1 DIP 边框）并让文字上下居中。
func button(label string) ui.Element {
	return ui.Button(label).Style(buttonPadding())
}

func primaryButton(label string) ui.Element {
	return ui.PrimaryButton(label).Style(buttonPadding(), s.BorderWidth(1), s.BorderColor(s.Palette.Accent))
}

func muted(text string) ui.Element {
	return ui.Text(text).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
}

// ---- 监听规则 ----

func (a *App) rulesPage() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Padding(22), s.Gap(14)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				pageTitle("监听规则")
				ui.Text(a.status).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.Spacer()
				button("新建规则").OnClick(a.newRuleDraft)
			})
			ui.Text("文件进入监听目录并稳定后，校验文件类型、计算内容摘要，再上传到指定项目。上传成功后保留源文件。").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Width(s.Fill), s.Gap(16), s.Align(s.Start)).Children(func() {
				ui.Column().Style(s.Width(330), s.NoShrink(true)).Children(func() {
					card().Style(s.Width(s.Fill)).Children(func() {
						ui.For(a.rules, func(r config.Rule) string { return r.ID }, func(r config.Rule) { a.ruleRow(r) })
						ui.Show(func() bool { return len(a.rules.Get()) == 0 }, func() {
							muted("还没有监听规则。点击右上角按钮添加第一个文件夹。")
						})
					})
				})
				ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() { a.ruleEditor() })
			})
		})
	})
}

func (a *App) ruleRow(r config.Rule) {
	ui.Column().Style(
		s.Width(s.Fill), s.Padding(10), s.Radius(8), s.Gap(4),
		s.Dynamic(func() s.Attr {
			if a.selected.Get() == r.ID {
				return s.Of(s.Background(s.Palette.SurfacePressed))
			}
			return s.Of(s.Hover(s.Background(s.Palette.SurfaceHover)))
		}),
	).OnClick(func() { a.selectRuleByID(r.ID) }).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			name := r.WatchDir
			if name == "" {
				name = "未设置文件夹"
			} else {
				name = filepath.Base(name)
			}
			ui.Text(name).Style(s.Grow(1), s.FontWeight(s.Medium))
			on := ui.NewSignal(r.Enabled)
			ui.Switch(on, "").OnChange(func() { a.setRuleEnabled(r.ID, on.Get()) })
		})
		ui.Text(r.WatchDir).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Text(r.Workspace+" · "+strings.TrimPrefix(r.TargetPrefix, "/")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	})
}

func (a *App) ruleEditor() {
	ui.Show(func() bool { return a.selected.Get() == "" }, func() {
		card().Style(s.Width(s.Fill)).Children(func() {
			muted("从左侧选择一条规则，或点击右上角按钮新建。")
		})
	})
	ui.Show(func() bool { return a.selected.Get() != "" }, func() {
		card().Style(s.Width(s.Fill)).Children(func() {
			ui.Text(func() string {
				if a.selected.Get() == ruleNewID {
					return "新建规则"
				}
				return "编辑规则"
			}).Style(s.FontSize(16), s.FontWeight(s.Semibold))
			a.field("监听文件夹", func() {
				ui.Row().Style(s.Gap(8), s.Width(s.Fill)).Children(func() {
					ui.TextInput(a.editDir).Placeholder("例如 D:\\开户材料\\收件箱").Style(s.Grow(1))
					button("选择…").OnClick(a.pickFolder)
				})
			})
			ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Start)).Children(func() {
				a.field("文件类型（逗号分隔）", func() {
					ui.TextInput(a.editExt).Placeholder("xlsx,xls,docx,pdf").Style(s.Width(s.Fill))
				})
				a.field("文件名关键字（逗号分隔，可留空）", func() {
					ui.TextInput(a.editKeywords).Placeholder("开户,回单").Style(s.Width(s.Fill))
				})
			})
			a.field("关键字匹配方式", func() {
				ui.SelectNamed(a.editMode, []string{"any", "all"}, func(v string) string {
					if v == "all" {
						return "同时包含全部关键字"
					}
					return "包含任一关键字"
				}).Style(s.Width(220))
			})
			ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Start)).Children(func() {
				a.field("目标项目", func() {
					ui.Row().Style(s.Gap(8), s.Width(s.Fill)).Children(func() {
						ui.TextInput(a.editWorkspace).Placeholder("项目名称").Style(s.Grow(1))
						button("读取项目列表").OnClick(func() { go a.fetchProjects() })
					})
				})
				a.field("目标子目录（可留空）", func() {
					ui.TextInput(a.editPrefix).Placeholder("例如 材料收件箱/").Style(s.Width(s.Fill))
				})
			})
			ui.Show(func() bool { return len(a.projects.Get()) > 0 }, func() {
				a.field("从服务器项目列表选择", func() {
					ui.Select(a.editWorkspace, a.projects).Style(s.Width(320))
				})
			})
			ui.Column().Style(s.Padding(10), s.Radius(8), s.Background(s.Palette.Background), s.Gap(4), s.Width(s.Fill)).Children(func() {
				ui.Text("目标路径预览").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.Text(func() string { return a.targetPreview() }).Style(s.FontSize(13))
				muted("正式上传时用文件内容的 SHA-256 前 12 位替换「内容摘要」，同内容不会重复创建。")
			})
			ui.Show(func() bool { return a.status.Get() != "" }, func() {
				ui.Text(a.status).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
				primaryButton("保存规则").OnClick(a.saveRule)
				ui.Show(func() bool { return a.selected.Get() != ruleNewID }, func() {
					button("删除规则").OnClick(func() { a.showDelete.Set(true) })
				})
			})
		})
	})
	ui.Dialog(a.showDelete, func(panel ui.Element) {
		panel.Children(func() {
			ui.Text("删除规则").Style(s.FontSize(16), s.FontWeight(s.Semibold))
			muted("删除后不再监听该文件夹；已经上传的目标文件和上传历史保持不变。")
			ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Width(s.Fill)).Children(func() {
				button("取消").OnClick(func() { a.showDelete.Set(false) })
				primaryButton("确认删除").OnClick(func() {
					a.showDelete.Set(false)
					a.deleteSelectedRule()
				})
			})
		})
	})
}

func (a *App) field(label string, input func()) {
	ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
		ui.Text(label).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		input()
	})
}

func (a *App) targetPreview() string {
	workspace := strings.TrimSpace(a.editWorkspace.Get())
	if workspace == "" {
		workspace = "（目标项目）"
	}
	prefix := strings.Trim(a.editPrefix.Get(), "/")
	if prefix != "" {
		prefix += "/"
	}
	ext := firstExt(a.editExt.Get())
	return workspace + " / " + prefix + "文件名-内容摘要" + ext
}

func firstExt(raw string) string {
	parts := splitList(raw)
	if len(parts) == 0 {
		return ""
	}
	e := strings.TrimPrefix(parts[0], ".")
	if e == "" {
		return ""
	}
	return "." + e
}

func normalizeExtList(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		v = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(v), "."))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func splitList(raw string) []string {
	raw = strings.ReplaceAll(raw, "，", ",")
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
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
	client, err := upload.New(base, tok, a.http)
	if err != nil {
		a.dispatch(func() { a.status.Set("读取项目列表失败: " + err.Error()) })
		return
	}
	projects, err := client.Projects(ctx)
	if err != nil {
		a.dispatch(func() { a.status.Set("读取项目列表失败: " + err.Error()) })
		return
	}
	a.dispatch(func() {
		a.projects.Set(projects)
		if len(projects) == 0 {
			a.status.Set("服务器上没有可上传的项目")
		} else {
			a.status.Set(fmt.Sprintf("已读取 %d 个项目", len(projects)))
		}
	})
}

func (a *App) pickFolder() {
	if !a.running {
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Directory: true, Multiple: true, Title: "选择监听文件夹"})
		if err != nil || len(paths) == 0 {
			return
		}
		a.dispatch(func() { a.editDir.Set(paths[0]) })
	}()
}

func (a *App) setRuleEnabled(id string, on bool) {
	a.updateConfig(func(c *config.Config) {
		if idx := c.FindRule(id); idx >= 0 {
			c.Rules[idx].Enabled = on
		}
	})
}

func (a *App) saveRule() {
	selected := a.selected.Get()
	r := config.Rule{
		ID:           selected,
		Enabled:      true,
		WatchDir:     strings.TrimSpace(a.editDir.Get()),
		IncludeExt:   splitList(a.editExt.Get()),
		Keywords:     config.Keywords{Mode: a.editMode.Get(), Terms: splitList(a.editKeywords.Get())},
		Workspace:    strings.TrimSpace(a.editWorkspace.Get()),
		TargetPrefix: strings.TrimSpace(a.editPrefix.Get()),
	}
	if r.ID == ruleNewID || r.ID == "" {
		r.ID = config.NewRuleID()
	} else {
		a.mu.Lock()
		if idx := a.cfg.FindRule(selected); idx >= 0 {
			r.Enabled = a.cfg.Rules[idx].Enabled
			r.ExcludeGlobs = append([]string(nil), a.cfg.Rules[idx].ExcludeGlobs...)
		}
		a.mu.Unlock()
	}
	r.IncludeExt = normalizeExtList(r.IncludeExt)
	r.Keywords.Mode = strings.ToLower(strings.TrimSpace(r.Keywords.Mode))
	if r.Keywords.Mode == "" {
		r.Keywords.Mode = "any"
	}
	r.TargetPrefix = strings.Trim(r.TargetPrefix, "/")
	if r.TargetPrefix != "" {
		r.TargetPrefix += "/"
	}
	if err := r.Validate(); err != nil {
		a.status.Set("保存失败: " + err.Error())
		return
	}
	ok := a.updateConfig(func(c *config.Config) {
		if idx := c.FindRule(r.ID); idx >= 0 {
			c.Rules[idx] = r
		} else {
			c.Rules = append(c.Rules, r)
		}
	})
	if ok {
		a.selected.Set(r.ID)
		a.fillEditor(r)
		a.syncConfigSignals()
		a.status.Set("规则已保存")
	}
}

func (a *App) deleteSelectedRule() {
	id := a.selected.Get()
	if id == "" || id == ruleNewID {
		return
	}
	ok := a.updateConfig(func(c *config.Config) {
		out := make([]config.Rule, 0, len(c.Rules))
		for _, r := range c.Rules {
			if r.ID != id {
				out = append(out, r)
			}
		}
		c.Rules = out
	})
	if ok {
		a.selected.Set("")
		a.fillEditor(config.Rule{Keywords: config.Keywords{Mode: "any"}})
		a.syncConfigSignals()
		a.status.Set("规则已删除")
	}
}

// ---- 服务器与账号 ----

func (a *App) accountPage() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Padding(22), s.Gap(14)).Children(func() {
			pageTitle("服务器与账号")
			muted("上传使用浏览器授权获取的个人密钥；密钥保存在系统凭据管理器，不写入配置文件。")
			card().Style(s.Width(s.Fill), s.MaxWidth(720)).Children(func() {
				a.field("服务器地址", func() {
					ui.TextInput(a.baseURL).Placeholder("https://你的服务地址/").Style(s.Width(s.Fill))
				})
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					primaryButton("保存地址").OnClick(a.saveAccount)
					button("授权登录").Disabled(a.authBusy).OnClick(func() { go a.doLogin() })
					button("校验身份").OnClick(func() { go a.checkLogin() })
					button("退出登录").OnClick(func() { go a.logout() })
				})
				ui.Text(func() string {
					if subj := a.authSubject.Get(); subj != "" {
						return "当前账号：" + subj
					}
					return "当前未登录"
				}).Style(s.FontSize(13))
				ui.Show(func() bool { return a.authError.Get() != "" }, func() {
					ui.Text(a.authError).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
			})
			card().Style(s.Width(s.Fill), s.MaxWidth(720)).Children(func() {
				ui.Text("启动与通知").Style(s.FontSize(15), s.FontWeight(s.Semibold))
				ui.Switch(a.startAtLogin, "开机自动启动").OnChange(func() { a.saveGeneral() })
				ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
					ui.Text("上传成功通知").Style(s.FontSize(13))
					ui.SelectNamed(a.notifySuccess, []string{"summary", "each", "off"}, func(v string) string {
						switch v {
						case "each":
							return "每个文件单独提示"
						case "off":
							return "关闭"
						default:
							return "批量汇总提示"
						}
					}).Style(s.Width(190)).OnChange(func() { a.saveGeneral() })
				})
				ui.Switch(a.notifyFailure, "上传失败时提醒").OnChange(func() { a.saveGeneral() })
			})
		})
	})
}

func (a *App) saveAccount() {
	url := strings.TrimSpace(a.baseURL.Get())
	ok := a.updateConfig(func(c *config.Config) { c.BaseURL = url })
	if !ok {
		return
	}
	a.status.Set("服务器地址已保存")
}

func (a *App) saveGeneral() {
	ok := a.updateConfig(func(c *config.Config) {
		c.StartAtLogin = a.startAtLogin.Get()
		c.Notify.Success = a.notifySuccess.Get()
		c.Notify.Failure = a.notifyFailure.Get()
	})
	if !ok {
		a.syncConfigSignals()
	}
}

// ---- 上传历史 ----

func stateLabel(st ledger.State) string {
	switch st {
	case ledger.Uploaded:
		return "已上传"
	case ledger.Exists:
		return "已存在"
	case ledger.Invalid:
		return "校验未通过"
	case ledger.Unsupported:
		return "不支持"
	case ledger.FailedLimit:
		return "超过上限"
	case ledger.FailedAuth:
		return "未授权"
	case ledger.FailedUpload:
		return "上传失败"
	case ledger.Unknown:
		return "结果未知"
	case ledger.Uploading:
		return "上传中"
	case ledger.Staged:
		return "已暂存"
	default:
		return string(st)
	}
}

func (a *App) historyPage() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Padding(22), s.Gap(14)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				pageTitle("上传历史")
				ui.Text(func() string { return a.historySummary() }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.Spacer()
				button("打开日志目录").OnClick(a.openLogs)
			})
			muted("上传历史永久保留，不会自动清理。")
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Show(func() bool { return len(a.activeMemo.Get()) > 0 }, func() {
					ui.Text(func() string { return fmt.Sprintf("待处理/结果未知 %d 条", len(a.activeMemo.Get())) }).Style(
						s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Warning),
					)
				})
			})
			ui.Show(func() bool { return len(a.activeMemo.Get()) > 0 }, func() {
				card().Style(s.Width(s.Fill)).Children(func() {
					ui.For(a.activeMemo, func(r ledger.Record) string { return r.ID }, func(r ledger.Record) {
						a.historyRow(r, true)
					})
				})
			})
			card().Style(s.Width(s.Fill)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
					for _, g := range []struct{ v, label string }{{"all", "全部"}, {"ok", "只看成功"}, {"fail", "只看失败"}} {
						g := g
						button(g.label).Style(s.Dynamic(func() s.Attr {
							if a.histGroup.Get() == g.v {
								return s.Of(s.Background(s.Palette.SurfacePressed), s.BorderColor(s.Palette.BorderStrong))
							}
							return s.Of()
						})).OnClick(func() { a.histGroup.Set(g.v) })
					}
					ui.TextInput(a.histQuery).Placeholder("按文件名、目标路径或错误搜索").Style(s.Grow(1))
				})
				ui.Show(func() bool { return len(a.histMemo.Get()) == 0 }, func() { muted("没有符合条件的记录。") })
				ui.For(a.histMemo, func(r ledger.Record) string { return r.ID }, func(r ledger.Record) {
					a.historyRow(r, false)
				})
			})
			ui.For(a.detailMemo, func(r ledger.Record) string { return r.ID }, func(r ledger.Record) {
				a.historyDetail(r)
			})
		})
	})
}

func (a *App) historySummary() string {
	sum := a.summaryMemo.Get()
	return fmt.Sprintf("历史 %d 条 · 成功 %d，已存在 %d，失败 %d", sum.Total, sum.OK, sum.Exists, sum.Failed)
}

func (a *App) historyRow(r ledger.Record, active bool) {
	ui.Row().Style(
		s.Width(s.Fill), s.Padding(8), s.Radius(6), s.Gap(10), s.Align(s.Center),
		s.Dynamic(func() s.Attr {
			if a.histSelected.Get() == r.ID {
				return s.Of(s.Background(s.Palette.SurfacePressed))
			}
			return s.Of(s.Hover(s.Background(s.Palette.SurfaceHover)))
		}),
	).Children(func() {
		ui.Text(r.Time.Local().Format("01-02 15:04:05")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Width(100), s.NoShrink(true))
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			name := filepath.Base(r.SourcePath)
			if name == "" || name == "." {
				name = "(未知文件)"
			}
			ui.Text(name).Style(s.FontSize(13), s.FontWeight(s.Medium))
			line := r.Workspace
			if r.TargetPath != "" {
				line += " / " + r.TargetPath
			}
			if r.Error != "" {
				line += " · " + r.Error
			}
			ui.Text(line).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		})
		ui.Text(stateLabel(r.State)).Style(s.FontSize(12), s.TextColor(stateColor(r.State)), s.NoShrink(true))
		button("详情").OnClick(func() { a.histSelected.Set(r.ID) })
		if active && r.State == ledger.Unknown {
			button("重试").OnClick(func() { go a.retryRecord(r.ID) })
		}
	})
}

func stateColor(st ledger.State) s.Color {
	switch st {
	case ledger.Uploaded:
		return s.Palette.Success
	case ledger.Exists:
		return s.Palette.TextMuted
	case ledger.Unknown:
		return s.Palette.Warning
	case ledger.Uploading, ledger.Staged:
		return s.Palette.TextMuted
	default:
		return s.Palette.Danger
	}
}

func (a *App) historyDetail(rec ledger.Record) {
	card().Style(s.Width(s.Fill), s.MaxWidth(820)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
			ui.Text("记录详情").Style(s.FontSize(15), s.FontWeight(s.Semibold))
			ui.Text(stateLabel(rec.State)).Style(s.FontSize(12), s.TextColor(stateColor(rec.State)))
			ui.Spacer()
			button("关闭").OnClick(func() { a.histSelected.Set("") })
		})
		a.kv("源文件", rec.SourcePath)
		if rec.Workspace != "" {
			a.kv("目标项目", rec.Workspace)
		}
		if rec.TargetPath != "" {
			a.kv("目标路径", rec.TargetPath)
		}
		if rec.SHA256 != "" {
			a.kv("内容摘要", rec.SHA256)
		}
		if rec.Size > 0 {
			a.kv("文件大小", fmt.Sprintf("%d 字节", rec.Size))
		}
		a.kv("时间", rec.Time.Local().Format(time.RFC3339))
		if rec.Attempts > 0 {
			a.kv("尝试次数", fmt.Sprintf("%d", rec.Attempts))
		}
		if rec.Note != "" {
			a.kv("校验说明", rec.Note)
		}
		if rec.Error != "" {
			ui.Text(rec.Error).Style(s.FontSize(13), s.TextColor(s.Palette.Danger))
		}
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Show(func() bool { return rec.TargetPath != "" }, func() {
				button("复制目标路径").OnClick(func() { ui.Current().Clipboard().SetText(rec.TargetPath) })
			})
			ui.Show(func() bool { return rec.State != ledger.Uploaded && rec.State != ledger.Exists }, func() {
				button("重试处理").OnClick(func() { go a.retryRecord(rec.ID) })
			})
		})
	})
}

func (a *App) kv(k, v string) {
	ui.Row().Style(s.Gap(10), s.Width(s.Fill), s.Align(s.Start)).Children(func() {
		ui.Text(k).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Width(80), s.NoShrink(true))
		ui.Text(v).Style(s.FontSize(12), s.NoShrink(false))
	})
}

// ---- 关于与更新 ----

func (a *App) aboutPage() {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Padding(22), s.Gap(14)).Children(func() {
			pageTitle("关于与更新")
			card().Style(s.Width(s.Fill), s.MaxWidth(720)).Children(func() {
				ui.Text("开户文件上传助手").Style(s.FontSize(16), s.FontWeight(s.Semibold))
				ui.Text("版本 "+a.version).Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
				muted("监听指定文件夹，把开户材料按内容寻址上传到指定的 Cordis 项目。")
			})
			card().Style(s.Width(s.Fill), s.MaxWidth(720)).Children(func() {
				ui.Text("更新").Style(s.FontSize(15), s.FontWeight(s.Semibold))
				a.field("更新来源", func() {
					ui.SelectNamed(a.updateSource, []string{config.UpdateSourceMirror, config.UpdateSourceGitHub}, func(v string) string {
						if v == config.UpdateSourceGitHub {
							return "GitHub 官方源（github.com）"
						}
						return "镜像源（gh-proxy.org，失败时回退官方）"
					}).Style(s.Width(360)).OnChange(func() { a.saveUpdateSource() })
				})
				ui.Switch(a.autoChecks, "自动检查更新").OnChange(a.applyUpdaterPrefs)
				ui.Switch(a.autoDownloads, "发现更新后自动下载，由我确认安装").OnChange(a.applyUpdaterPrefs)
				ui.Show(func() bool { return a.availableVersion.Get() != "" }, func() {
					ui.Text(func() string { return "发现新版本：" + a.availableVersion.Get() }).Style(s.FontSize(13), s.TextColor(s.Palette.Accent))
				})
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					primaryButton("检查更新").OnClick(a.checkUpdates)
					muted("更新包使用签名清单校验；整包替换失败会自动回滚到上一版本。")
				})
			})
		})
	})
}

func (a *App) saveUpdateSource() {
	if !a.updateConfig(func(c *config.Config) { c.UpdateSource = a.updateSource.Get() }) {
		a.syncConfigSignals()
	}
}

func (a *App) applyUpdaterPrefs() {
	if !a.running {
		return
	}
	updater.SetAutomaticChecks(a.autoChecks.Get())
	updater.SetAutomaticDownloads(a.autoDownloads.Get())
}

func (a *App) checkUpdates() {
	if !a.running {
		a.availableVersion.Set("当前为测试模式，未连接更新服务")
		return
	}
	if !mygo.Updater.Enabled() {
		a.availableVersion.Set("当前构建未启用自动更新")
		return
	}
	updater.CheckForUpdates()
}
