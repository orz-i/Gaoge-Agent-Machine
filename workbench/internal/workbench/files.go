package workbench

import (
	"fmt"
	"path"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

// Native dialogs block their calling goroutine. Post only into the still-live
// form, and reject picks made for an obsolete profile/selection.
func localFilePicker(w *workflowUI, local *ui.Signal[string]) func(bool) {
	uictx := ui.Current()
	alive := true
	ui.OnCleanup(func() { alive = false })
	return func(save bool) {
		target := w.state.Peek().Target()
		go func() {
			var chosen string
			var err error
			if save {
				chosen, err = mygo.Dialog.Save(mygo.SaveDialogOptions{Title: "选择下载保存位置"})
			} else {
				var files []string
				files, err = mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择要上传的文件"})
				if len(files) == 1 {
					chosen = files[0]
				}
			}
			uictx.Post(func() {
				if !alive || w.state.Peek().Target() != target {
					return
				}
				if err != nil {
					w.error.Set("文件选择失败；请重试或填写本机绝对路径")
				} else if chosen != "" {
					local.Set(chosen)
				}
			})
		}()
	}
}

func filesView(w *workflowUI) {
	ui.OnCleanup(w.actions.CancelFiles)
	ui.DynamicOn(func() app.Target { return w.state.Get().Target() }, func(_ app.Target) {
		nav := ui.NewSignal(".")
		remote, local := ui.NewSignal(""), ui.NewSignal("")
		selected := ui.NewSignal("")
		tab := ui.NewSignal(0)
		pick := localFilePicker(w, local)
		ui.Watch(func() string { return w.state.Get().Files.Path }, func(next, _ string) {
			if next != "" {
				nav.Set(next)
			}
			selected.Set("")
		})
		ui.Watch(selected.Get, func(name, _ string) {
			if name != "" {
				joined, err := app.JoinRemotePath(w.state.Peek().Files.Path, name)
				w.result(err)
				if err == nil {
					remote.Set(joined)
				}
			}
		})
		eligible := func() bool {
			snapshot := w.state.Get()
			m, found := selectedMachine(snapshot)
			return snapshot.Configured && found && app.MachineEligible(m)
		}
		disabled := func() bool { return !eligible() || w.state.Get().Files.Action.Busy }
		ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Column().Style(panel).Children(func() {
				ui.Text("文件管理").Style(heading)
				ui.Text(func() string {
					if !eligible() {
						return "请在环境页面选择支持工作区操作的运行中机器（local 或服务端报告 guest 能力的容器）。"
					}
					return "当前机器：" + w.state.Get().SelectedMachine + "；所有远端路径均相对其绑定工作区。"
				}).Style(muted)
				ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					ui.TextInput(nav).MaxLength(app.MaxPathBytes).Placeholder("相对目录，如 src").Label("目录路径").Style(s.Grow(1))
					ui.Button("浏览目录").Disabled(disabled).OnClick(func() { w.result(w.actions.BrowseFiles(w.state.Peek().Target(), nav.Peek())) })
					ui.Button("上一级").Disabled(disabled).OnClick(func() {
						current := w.state.Peek().Files.Path
						if current == "" {
							current = "."
						}
						w.result(w.actions.BrowseFiles(w.state.Peek().Target(), path.Dir(current)))
					})
					ui.Button("停止文件请求").Disabled(func() bool { return !w.state.Get().Files.Action.Busy }).OnClick(w.actions.CancelFiles)
				})
				actionStatus(func() app.ActionState { return w.state.Get().Files.Action })
				directoryListing(w, selected, disabled)
				ui.Text("目标路径（相对工作区，可手动编辑）")
				ui.TextInput(remote).MaxLength(app.MaxPathBytes).Label("文件目标路径").Style(s.Width(s.Fill))
				ui.Tabs(tab, "文件与传输", "搜索文本", "精确补丁")
				ui.TabPanels(tab,
					func() { transferForm(w, disabled, remote, local, pick) },
					func() { searchForm(w, disabled, nav) },
					func() { patchForm(w, disabled, remote) },
				).Style(s.Width(s.Fill), s.MinHeight(310))
			})
		})
	})
}

func transferForm(w *workflowUI, disabled func() bool, remote, local *ui.Signal[string], pick func(bool)) {
	ui.Column().Style(panel).Children(func() {
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Button("创建目录").Disabled(disabled).OnClick(func() {
				w.result(w.actions.OperateFile(app.FileCommand{Target: w.state.Peek().Target(), Kind: "mkdir", Path: remote.Peek()}))
			})
			ui.Button("删除文件/空目录…").Disabled(disabled).OnClick(func() {
				cmd := app.FileCommand{Target: w.state.Peek().Target(), Kind: "remove", Path: remote.Peek()}
				w.confirm("删除文件或空目录", "机器："+cmd.Target.MachineID+"\n工作区相对路径："+cmd.Path+"\n删除无回收站；目录须为空。", func() error { return w.actions.OperateFile(cmd) })
			})
		})
		ui.TextInput(local).MaxLength(app.MaxPathBytes).Placeholder("本机文件绝对路径（可通过选择器填写）").Label("本机文件路径").Style(s.Width(s.Fill))
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Button("选择上传文件…").OnClick(func() { pick(false) })
			ui.Button("选择保存位置…").OnClick(func() { pick(true) })
			for _, op := range []struct{ kind, label string }{{"upload", "上传…"}, {"download", "下载…"}} {
				ui.Button(op.label).Disabled(disabled).OnClick(func() {
					cmd := app.FileCommand{Target: w.state.Peek().Target(), Kind: op.kind, Path: remote.Peek(), LocalPath: local.Peek()}
					detail := "机器：" + cmd.Target.MachineID + "\n远端工作区路径：" + cmd.Path + "\n本机路径：" + cmd.LocalPath
					if cmd.Kind == "upload" {
						detail += "\n上传可能替换远端同名文件；父目录必须已存在。"
					} else {
						detail += "\n成功后将替换本机同名文件；失败保留原文件。"
					}
					w.confirm(op.label, detail, func() error { return w.actions.OperateFile(cmd) })
				})
			}
		})
		ui.Text("流式传输，不整文件载入内存；上传上限由服务端配置。无模拟百分比，仅成功后显示 API 返回的字节数。单次请求最长 10 分钟；停止后的写入结果需刷新确认。Beta.9 系统选择器尚未人工验证，可直接填写本机绝对路径。 ").Style(muted)
	})
}

func searchForm(w *workflowUI, disabled func() bool, nav *ui.Signal[string]) {
	query, glob := ui.NewSignal(""), ui.NewSignal("")
	ignoreCase := ui.NewSignal(false)
	ui.Column().Style(panel).Children(func() {
		ui.TextInput(query).MaxLength(256).Placeholder("字面文本（1–256 字符）").Label("搜索内容").Style(s.Width(s.Fill))
		ui.TextInput(glob).MaxLength(512).Placeholder("可选 glob，如 *.go").Label("搜索 glob").Style(s.Width(s.Fill))
		ui.Checkbox(ignoreCase, "忽略大小写")
		ui.Button("搜索").Disabled(disabled).OnClick(func() {
			w.result(w.actions.OperateFile(app.FileCommand{
				Target: w.state.Peek().Target(), Kind: "search", Path: nav.Peek(),
				Search: v1.SearchFilesRequest{Query: query.Peek(), Glob: glob.Peek(), IgnoreCase: ignoreCase.Peek()},
			}))
		})
		ui.Text("搜索范围为上方目录路径；最多显示 100 条。服务端跳过大于 1 MiB / 二进制文件及 .git、node_modules。 ").Style(muted)
		ui.Text(func() string {
			f := w.state.Get().Files
			if !f.SearchLoaded {
				return "尚未搜索"
			}
			if f.Search.Truncated {
				return "结果已截断；请缩小范围"
			}
			return fmt.Sprintf("返回 %d 条匹配", len(f.Search.Matches))
		}).Style(muted)
		ui.Table(func() []v1.SearchFileMatch { return w.state.Get().Files.Search.Matches }, func(m v1.SearchFileMatch) string { return fmt.Sprintf("%s:%d", m.Path, m.Line) },
			[]ui.TableColumn{{Title: "路径 / 行", MinWidth: 230}, {Title: "匹配行", MinWidth: 240}}, func(m v1.SearchFileMatch, col int) {
				if col == 0 {
					ui.Text(fmt.Sprintf("%s:%d", m.Path, m.Line))
				} else {
					ui.Text(strings.ToValidUTF8(m.Text, "�"))
				}
			}).Label("搜索结果").Style(s.Width(s.Fill), s.Height(150))
	})
}

func patchForm(w *workflowUI, disabled func() bool, remote *ui.Signal[string]) {
	oldText, newText := ui.NewSignal(""), ui.NewSignal("")
	replaceAll := ui.NewSignal(false)
	ui.Column().Style(panel).Children(func() {
		ui.Text("精确原文替换；默认要求原文只匹配一次。支持的文件上限为服务端 4 MiB。 ").Style(muted)
		ui.TextArea(oldText).MaxLength(app.MaxTextBytes).Placeholder("要替换的原文（不能为空；最多 64 KiB）").Label("补丁原文").Style(s.Width(s.Fill), s.Height(70))
		ui.TextArea(newText).MaxLength(app.MaxTextBytes).Placeholder("替换为（可为空；最多 64 KiB）").Label("补丁新文").Style(s.Width(s.Fill), s.Height(70))
		ui.Checkbox(replaceAll, "替换所有匹配")
		ui.Button("应用补丁…").Disabled(disabled).OnClick(func() {
			cmd := app.FileCommand{Target: w.state.Peek().Target(), Kind: "patch", Path: remote.Peek(), Patch: v1.PatchFileRequest{
				OldText: oldText.Peek(), NewText: newText.Peek(), ReplaceAll: replaceAll.Peek(),
			}}
			scope := "仅替换唯一匹配"
			if cmd.Patch.ReplaceAll {
				scope = "替换所有匹配"
			}
			w.confirm("应用精确补丁", fmt.Sprintf("机器：%s\n工作区相对路径：%s\n%s；原文 %d 字节 → 新文 %d 字节。确认前请核对表单，应用后无法通过桌面撤销。", cmd.Target.MachineID, cmd.Path, scope, len(cmd.Patch.OldText), len(cmd.Patch.NewText)),
				func() error { return w.actions.OperateFile(cmd) })
		})
	})
}

func directoryListing(w *workflowUI, selected *ui.Signal[string], disabled func() bool) {
	ui.Text(func() string {
		f := w.state.Get().Files
		if !f.Loaded {
			return "尚未读取目录；不会自动读取文件内容"
		}
		text := fmt.Sprintf("目录 %s · 显示 %d 项", f.Path, len(f.Entries))
		if f.ListLimited {
			text += "（仅显示前 1000 项；API 无分页，请缩小目录）"
		}
		return text
	}).Style(muted)
	ui.Table(func() []v1.Entry { return w.state.Get().Files.Entries }, func(e v1.Entry) string { return e.Name },
		[]ui.TableColumn{{Title: "名称", MinWidth: 220}, {Title: "类型", Width: 90}, {Title: "字节", Width: 110}}, func(e v1.Entry, col int) {
			switch col {
			case 0:
				ui.Text(e.Name)
			case 1:
				if e.Directory {
					ui.Text("目录")
				} else {
					ui.Text(e.Mode)
				}
			case 2:
				ui.Text(fmt.Sprint(e.Size))
			}
		}).Select(selected).RowLabel(func(e v1.Entry) string { return e.Name }).Label("文件列表").Style(s.Width(s.Fill), s.Height(180))
	ui.Button("进入选中目录").Disabled(func() bool {
		if disabled() {
			return true
		}
		for _, e := range w.state.Get().Files.Entries {
			if e.Name == selected.Get() && e.Directory {
				return false
			}
		}
		return true
	}).OnClick(func() {
		joined, err := app.JoinRemotePath(w.state.Peek().Files.Path, selected.Peek())
		if err == nil {
			err = w.actions.BrowseFiles(w.state.Peek().Target(), joined)
		}
		w.result(err)
	})
}
